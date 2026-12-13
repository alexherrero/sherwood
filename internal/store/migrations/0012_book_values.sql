-- 0012: book values, the record each strategy is compared by (task 009).
--
-- The house rules in 0001 apply: STRICT tables, no REAL columns, amounts as
-- exact decimal text.
--
-- After each run that checks the day's closes, every book gets one row: its
-- cash, its shares at those closes, their sum, and the highest value the book
-- has had. A book with a holding that has no checked close is not valued that
-- run: its row has no amounts and says why instead. The unassigned book gets
-- its row like a strategy's.
--
-- run names the job that wrote the row, so a later scheduled run can value
-- the books again on the same date. A job that runs a date again writes
-- nothing new: the first row for a book, date and job stands.

CREATE TABLE book_values (
    id             INTEGER PRIMARY KEY,
    strategy       TEXT NOT NULL CHECK (strategy <> '' AND length(strategy) <= 200),
    trading_date   TEXT NOT NULL
        CHECK (length(trading_date) = 10 AND trading_date GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]'),
    run            TEXT NOT NULL CHECK (run <> '' AND length(run) <= 100),
    at             TEXT NOT NULL
        CHECK (length(at) = 30 AND at GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]T[0-9][0-9]:[0-9][0-9]:[0-9][0-9].[0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9]Z'),
    -- The book's cash, its shares at the closes, their sum, and the highest
    -- value of the book so far, this one included. All four are set when the
    -- book was valued, and none when it was not.
    cash           TEXT
        CHECK (cash IS NULL OR (length(cash) BETWEEN 1 AND 64 AND cash GLOB '[0-9]*' AND cash NOT GLOB '*[^0-9.]*'
               AND cash NOT GLOB '*.*.*' AND cash NOT GLOB '*.')),
    holdings_value TEXT
        CHECK (holdings_value IS NULL OR (length(holdings_value) BETWEEN 1 AND 64 AND holdings_value GLOB '[0-9]*'
               AND holdings_value NOT GLOB '*[^0-9.]*' AND holdings_value NOT GLOB '*.*.*' AND holdings_value NOT GLOB '*.')),
    value          TEXT
        CHECK (value IS NULL OR (length(value) BETWEEN 1 AND 64 AND value GLOB '[0-9]*' AND value NOT GLOB '*[^0-9.]*'
               AND value NOT GLOB '*.*.*' AND value NOT GLOB '*.')),
    peak           TEXT
        CHECK (peak IS NULL OR (length(peak) BETWEEN 1 AND 64 AND peak GLOB '[0-9]*' AND peak NOT GLOB '*[^0-9.]*'
               AND peak NOT GLOB '*.*.*' AND peak NOT GLOB '*.')),
    -- Why the book was not valued; empty when it was.
    skipped        TEXT NOT NULL CHECK (length(skipped) <= 500),
    CHECK ((cash IS NULL) = (skipped <> '') AND (holdings_value IS NULL) = (skipped <> '')
           AND (value IS NULL) = (skipped <> '') AND (peak IS NULL) = (skipped <> '')),
    UNIQUE (strategy, trading_date, run)
) STRICT;

CREATE INDEX book_values_by_date ON book_values (trading_date, strategy);

CREATE TRIGGER book_values_no_update BEFORE UPDATE ON book_values
BEGIN SELECT RAISE(ABORT, 'book_values is append-only'); END;
CREATE TRIGGER book_values_no_delete BEFORE DELETE ON book_values
BEGIN SELECT RAISE(ABORT, 'book_values is append-only'); END;
