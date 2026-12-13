-- Task 008: a strategy pauses when its book falls max_loss_from_peak below
-- its highest recorded value. Its buys are refused until you resume it from
-- Settings on an approval device, with a reason.
--
-- book_peaks holds each strategy's highest recorded book value, raised by the
-- after-close run. A resume clears the strategy's row, so its peak starts
-- again from the next run's value; strategy_pauses is the record of every
-- pause and resume, and is append-only.

CREATE TABLE book_peaks (
    strategy     TEXT NOT NULL PRIMARY KEY CHECK (strategy <> '' AND length(strategy) <= 200),
    -- The book's highest value: cash plus its shares at that close. Positive.
    value        TEXT NOT NULL
        CHECK (length(value) BETWEEN 1 AND 64 AND value GLOB '[0-9]*' AND value NOT GLOB '*[^0-9.]*'
               AND value NOT GLOB '*.*.*' AND value NOT GLOB '*.' AND value GLOB '*[1-9]*'),
    -- The trading date of the close it was reached at.
    trading_date TEXT NOT NULL
        CHECK (length(trading_date) = 10 AND trading_date GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]')
) STRICT;

CREATE TABLE strategy_pauses (
    id       INTEGER PRIMARY KEY,
    strategy TEXT NOT NULL CHECK (strategy <> '' AND length(strategy) <= 200),
    action   TEXT NOT NULL CHECK (action IN ('pause', 'resume')),
    at       TEXT NOT NULL
        CHECK (length(at) = 30 AND at GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]T[0-9][0-9]:[0-9][0-9]:[0-9][0-9].[0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9]Z'),
    -- nas: the after-close run paused it. phone: you resumed it.
    source   TEXT NOT NULL CHECK (source IN ('nas', 'phone')),
    -- Why: the figures behind a pause, or your words for a resume.
    reason   TEXT NOT NULL CHECK (length(trim(reason)) BETWEEN 1 AND 500),
    CHECK ((action = 'pause') = (source = 'nas'))
) STRICT;

CREATE INDEX strategy_pauses_by_strategy ON strategy_pauses (strategy, id);

CREATE TRIGGER strategy_pauses_no_update BEFORE UPDATE ON strategy_pauses
BEGIN SELECT RAISE(ABORT, 'strategy_pauses is append-only'); END;
CREATE TRIGGER strategy_pauses_no_delete BEFORE DELETE ON strategy_pauses
BEGIN SELECT RAISE(ABORT, 'strategy_pauses is append-only'); END;
