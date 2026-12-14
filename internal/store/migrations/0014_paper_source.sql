-- A snapshot's source may now be 'paper': cash deposited for paper trading
-- by `sherwood paper-deposit`, with the holdings carried over unchanged. It
-- lets paper mode start without a broker import. The live-mode gate stays
-- shut while a paper deposit is newer than every broker import.
--
-- holding_snapshots and cash_snapshots carry their sources in a CHECK, which
-- SQLite cannot change in place, so both are rebuilt with the same rows and
-- ids, as migration 0010 rebuilt holding_snapshots. Deferring the foreign
-- keys lets snapshot_holdings, book_holdings and book_cash point at no row
-- between the drop and the copy back; they all point at theirs again before
-- the migration commits, or it fails.

PRAGMA defer_foreign_keys = ON;

CREATE TEMP TABLE holding_snapshots_copy AS SELECT id, source, as_of, holding_count, over_limit FROM holding_snapshots;
CREATE TEMP TABLE cash_snapshots_copy AS SELECT id, source, as_of, amount FROM cash_snapshots;

DROP VIEW current_holdings;
DROP VIEW current_cash;
DROP TRIGGER snapshot_holdings_fit;
DROP TRIGGER book_holdings_newest;
DROP TRIGGER book_cash_newest;
DROP TABLE holding_snapshots;
DROP TABLE cash_snapshots;

CREATE TABLE holding_snapshots (
    id            INTEGER PRIMARY KEY,
    -- import: read from the broker by the read-only import.
    -- fills: derived from sherwood's own fills.
    -- reconcile: the broker's figures taken as the record after you reviewed
    --   a reconciliation difference.
    -- paper: the holdings carried over unchanged by a paper deposit.
    source        TEXT    NOT NULL CHECK (source IN ('import', 'fills', 'reconcile', 'paper')),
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

CREATE TABLE cash_snapshots (
    id     INTEGER PRIMARY KEY,
    -- As holding_snapshots; paper is cash deposited for paper trading.
    source TEXT    NOT NULL CHECK (source IN ('import', 'fills', 'reconcile', 'paper')),
    as_of  TEXT    NOT NULL
        CHECK (length(as_of) = 30 AND as_of GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]T[0-9][0-9]:[0-9][0-9]:[0-9][0-9].[0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9]Z'),
    -- Cash in dollars, exactly as read. A sign is allowed so that a negative
    -- balance at the broker is recorded as it is, for reconciliation to flag.
    amount TEXT    NOT NULL
        CHECK (length(amount) BETWEEN 1 AND 64 AND (amount GLOB '[0-9]*' OR amount GLOB '-[0-9]*')
               AND substr(amount, 2) NOT GLOB '*[^0-9.]*' AND amount NOT GLOB '*.*.*' AND amount NOT GLOB '*.')
) STRICT;

INSERT INTO holding_snapshots (id, source, as_of, holding_count, over_limit)
SELECT id, source, as_of, holding_count, over_limit FROM temp.holding_snapshots_copy ORDER BY id;
INSERT INTO cash_snapshots (id, source, as_of, amount)
SELECT id, source, as_of, amount FROM temp.cash_snapshots_copy ORDER BY id;

DROP TABLE temp.holding_snapshots_copy;
DROP TABLE temp.cash_snapshots_copy;

-- The triggers and views, as migrations 0003, 0009 and 0010 made them.
CREATE TRIGGER holding_snapshots_in_order
BEFORE INSERT ON holding_snapshots
WHEN NEW.as_of < (SELECT max(as_of) FROM holding_snapshots)
BEGIN
    SELECT RAISE(ABORT, 'holding_snapshots must be recorded in as_of order');
END;

CREATE TRIGGER cash_snapshots_in_order
BEFORE INSERT ON cash_snapshots
WHEN NEW.as_of < (SELECT max(as_of) FROM cash_snapshots)
BEGIN
    SELECT RAISE(ABORT, 'cash_snapshots must be recorded in as_of order');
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
CREATE TRIGGER cash_snapshots_no_update BEFORE UPDATE ON cash_snapshots
BEGIN SELECT RAISE(ABORT, 'cash_snapshots is append-only'); END;
CREATE TRIGGER cash_snapshots_no_delete BEFORE DELETE ON cash_snapshots
BEGIN SELECT RAISE(ABORT, 'cash_snapshots is append-only'); END;

CREATE TRIGGER book_holdings_newest
BEFORE INSERT ON book_holdings
WHEN NEW.snapshot_id <> (SELECT max(id) FROM holding_snapshots)
  OR NEW.revision < coalesce((SELECT max(revision) FROM book_holdings WHERE snapshot_id = NEW.snapshot_id), 0)
BEGIN
    SELECT RAISE(ABORT, 'book_holdings may be added only to the newest snapshot''s newest revision');
END;

CREATE TRIGGER book_cash_newest
BEFORE INSERT ON book_cash
WHEN NEW.cash_id <> (SELECT max(id) FROM cash_snapshots)
  OR NEW.revision < coalesce((SELECT max(revision) FROM book_cash WHERE cash_id = NEW.cash_id), 0)
BEGIN
    SELECT RAISE(ABORT, 'book_cash may be added only to the newest cash reading''s newest revision');
END;

CREATE VIEW current_holdings AS
SELECT s.id AS snapshot_id, s.source, s.as_of, s.over_limit,
       h.symbol, h.quantity, h.average_cost, h.opened_on
FROM holding_snapshots AS s
JOIN snapshot_holdings AS h ON h.snapshot_id = s.id
WHERE s.id = (SELECT max(id) FROM holding_snapshots);

CREATE VIEW current_cash AS
SELECT id, source, as_of, amount
FROM cash_snapshots
WHERE id = (SELECT max(id) FROM cash_snapshots);
