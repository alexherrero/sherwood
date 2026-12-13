-- 0009: strategy books.
--
-- The house rules in 0001 apply: STRICT tables, no REAL columns, amounts and
-- share counts as exact decimal text.
--
-- Each strategy keeps its own book inside the one broker account: its shares
-- of each stock with their average cost, and its cash. The account-wide
-- snapshots in 0003 stay the record the broker is reconciled against; a book
-- row belongs to one of those snapshots, and the books of a snapshot add up
-- to it exactly. The package that writes them (holdings) checks the sums on
-- every write and every read, because SQL cannot.
--
-- A book row also has a revision. A fill or an import writes a new snapshot
-- and its books as revision 0. Moving shares or cash between books (setting
-- a strategy's starting cash, assigning imported shares, rebalancing) changes
-- no account total, so it writes no new snapshot: it writes the newest
-- snapshot's books again as the next revision. A snapshot's books are its
-- newest revision.
--
-- The strategy named 'unassigned' is the unassigned book: shares and cash
-- that no strategy owns yet, such as holdings imported from the broker. The
-- strategy file refuses a strategy of that name, so the two can never be
-- confused.

CREATE TABLE book_holdings (
    snapshot_id  INTEGER NOT NULL REFERENCES holding_snapshots (id),
    revision     INTEGER NOT NULL CHECK (revision >= 0),
    strategy     TEXT    NOT NULL CHECK (strategy <> '' AND length(strategy) <= 200),
    symbol       TEXT    NOT NULL
        CHECK (length(symbol) BETWEEN 1 AND 10 AND symbol GLOB '[A-Z]*' AND symbol NOT GLOB '*[^A-Z0-9.-]*'),
    quantity     TEXT    NOT NULL
        CHECK (length(quantity) BETWEEN 1 AND 64 AND quantity GLOB '[0-9]*' AND quantity NOT GLOB '*[^0-9.]*'
               AND quantity NOT GLOB '*.*.*' AND quantity NOT GLOB '*.' AND quantity GLOB '*[1-9]*'
               AND quantity NOT GLOB '*.[0-9][0-9][0-9][0-9][0-9][0-9][0-9]*'),
    average_cost TEXT    NOT NULL
        CHECK (length(average_cost) BETWEEN 1 AND 64 AND average_cost GLOB '[0-9]*' AND average_cost NOT GLOB '*[^0-9.]*'
               AND average_cost NOT GLOB '*.*.*' AND average_cost NOT GLOB '*.'),
    opened_on    TEXT    NOT NULL
        CHECK (length(opened_on) = 10 AND opened_on GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]'),
    PRIMARY KEY (snapshot_id, revision, strategy, symbol)
) STRICT;

CREATE TABLE book_cash (
    cash_id  INTEGER NOT NULL REFERENCES cash_snapshots (id),
    revision INTEGER NOT NULL CHECK (revision >= 0),
    strategy TEXT    NOT NULL CHECK (strategy <> '' AND length(strategy) <= 200),
    -- A sign is allowed, as in cash_snapshots.
    amount   TEXT    NOT NULL
        CHECK (length(amount) BETWEEN 1 AND 64 AND (amount GLOB '[0-9]*' OR amount GLOB '-[0-9]*')
               AND substr(amount, 2) NOT GLOB '*[^0-9.]*' AND amount NOT GLOB '*.*.*' AND amount NOT GLOB '*.'),
    PRIMARY KEY (cash_id, revision, strategy)
) STRICT;

-- Book rows are written only into the newest snapshot or cash reading, and
-- never into a revision older than its newest.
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

CREATE TRIGGER book_holdings_no_update BEFORE UPDATE ON book_holdings
BEGIN SELECT RAISE(ABORT, 'book_holdings is append-only'); END;
CREATE TRIGGER book_holdings_no_delete BEFORE DELETE ON book_holdings
BEGIN SELECT RAISE(ABORT, 'book_holdings is append-only'); END;
CREATE TRIGGER book_cash_no_update BEFORE UPDATE ON book_cash
BEGIN SELECT RAISE(ABORT, 'book_cash is append-only'); END;
CREATE TRIGGER book_cash_no_delete BEFORE DELETE ON book_cash
BEGIN SELECT RAISE(ABORT, 'book_cash is append-only'); END;

-- Everything recorded so far is unassigned: the current holdings and cash
-- become the unassigned book, so the account totals do not change.
INSERT INTO book_holdings (snapshot_id, revision, strategy, symbol, quantity, average_cost, opened_on)
SELECT snapshot_id, 0, 'unassigned', symbol, quantity, average_cost, opened_on FROM current_holdings;

INSERT INTO book_cash (cash_id, revision, strategy, amount)
SELECT id, 0, 'unassigned', amount FROM current_cash;
