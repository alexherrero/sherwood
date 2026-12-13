-- Task 008: each strategy holds at most 50 stocks and a strategy file holds
-- at most 10 strategies, so the account's ceiling on holdings rises from 20
-- to 500, every strategy at its own ceiling with stocks all different.
-- holding_snapshots carries that ceiling in a CHECK, which SQLite cannot
-- change in place, so the table is rebuilt with the same rows and ids.
--
-- The rows are copied aside, the table is dropped and made again, and the
-- rows are copied back. Deferring the foreign keys lets the rows of
-- snapshot_holdings and book_holdings point at no snapshot between the drop
-- and the copy back; they all point at theirs again before the migration
-- commits, or it fails. over_limit is worked out afresh against the new
-- ceiling, so a snapshot of 21 to 500 holdings is no longer flagged.

PRAGMA defer_foreign_keys = ON;

CREATE TEMP TABLE holding_snapshots_copy AS SELECT id, source, as_of, holding_count FROM holding_snapshots;

DROP VIEW current_holdings;
DROP TRIGGER snapshot_holdings_fit;
DROP TRIGGER book_holdings_newest;
DROP TABLE holding_snapshots;

CREATE TABLE holding_snapshots (
    id            INTEGER PRIMARY KEY,
    -- import: read from the broker by the read-only import.
    -- fills: derived from sherwood's own fills.
    -- reconcile: the broker's figures taken as the record after you reviewed
    --   a reconciliation difference.
    source        TEXT    NOT NULL CHECK (source IN ('import', 'fills', 'reconcile')),
    -- When the holdings were as recorded: the broker's reading time for an
    -- import, the fill time for fills.
    as_of         TEXT    NOT NULL
        CHECK (length(as_of) = 30 AND as_of GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]T[0-9][0-9]:[0-9][0-9]:[0-9][0-9].[0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9]Z'),
    -- How many holdings the snapshot has. Its rows can never outnumber it.
    holding_count INTEGER NOT NULL CHECK (holding_count >= 0),
    -- 1 exactly when the snapshot has more than the account's limit of 500
    -- holdings. The import records such a set rather than refusing it, and
    -- the views show the flag.
    over_limit    INTEGER NOT NULL CHECK (over_limit IN (0, 1)),
    CHECK (over_limit = (holding_count > 500))
) STRICT;

INSERT INTO holding_snapshots (id, source, as_of, holding_count, over_limit)
SELECT id, source, as_of, holding_count, holding_count > 500 FROM temp.holding_snapshots_copy ORDER BY id;

DROP TABLE temp.holding_snapshots_copy;

-- The triggers and the view, as migrations 0003 and 0009 made them.
CREATE TRIGGER holding_snapshots_in_order
BEFORE INSERT ON holding_snapshots
WHEN NEW.as_of < (SELECT max(as_of) FROM holding_snapshots)
BEGIN
    SELECT RAISE(ABORT, 'holding_snapshots must be recorded in as_of order');
END;

CREATE TRIGGER snapshot_holdings_fit
BEFORE INSERT ON snapshot_holdings
BEGIN
    SELECT RAISE(ABORT, 'snapshot_holdings may be added only to the newest snapshot')
    WHERE NEW.snapshot_id <> (SELECT max(id) FROM holding_snapshots);
    SELECT RAISE(ABORT, 'snapshot_holdings would exceed the snapshot''s holding_count')
    WHERE (SELECT count(*) FROM snapshot_holdings WHERE snapshot_id = NEW.snapshot_id)
          >= (SELECT holding_count FROM holding_snapshots WHERE id = NEW.snapshot_id);
END;

CREATE TRIGGER holding_snapshots_no_update BEFORE UPDATE ON holding_snapshots
BEGIN SELECT RAISE(ABORT, 'holding_snapshots is append-only'); END;
CREATE TRIGGER holding_snapshots_no_delete BEFORE DELETE ON holding_snapshots
BEGIN SELECT RAISE(ABORT, 'holding_snapshots is append-only'); END;

CREATE TRIGGER book_holdings_newest
BEFORE INSERT ON book_holdings
WHEN NEW.snapshot_id <> (SELECT max(id) FROM holding_snapshots)
  OR NEW.revision < coalesce((SELECT max(revision) FROM book_holdings WHERE snapshot_id = NEW.snapshot_id), 0)
BEGIN
    SELECT RAISE(ABORT, 'book_holdings may be added only to the newest snapshot''s newest revision');
END;

CREATE VIEW current_holdings AS
SELECT s.id AS snapshot_id, s.source, s.as_of, s.over_limit,
       h.symbol, h.quantity, h.average_cost, h.opened_on
FROM holding_snapshots AS s
JOIN snapshot_holdings AS h ON h.snapshot_id = s.id
WHERE s.id = (SELECT max(id) FROM holding_snapshots);
