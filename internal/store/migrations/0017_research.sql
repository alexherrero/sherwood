-- 0017: stock research data (task 014): each tracked stock's dividends and
-- splits, its company's facts from SEC filings, and how each was last
-- fetched.
--
-- The house rules in 0001 apply: STRICT tables, no REAL columns, amounts as
-- exact decimal text, dates as 2006-01-02.
--
-- dividends and splits hold what the primary price source reported on each
-- ex-date, as reported: a dividend's amount is cash per share on the
-- ex-date's share basis, never split-adjusted, so a later split never
-- rewrites a row. Readers adjust with the splits table.
--
-- sec_facts holds the facts sherwood reads from a company's XBRL filings,
-- one row per fact, period and filing date. A value first filed in one
-- filing and repeated unchanged in later ones is kept once, under its first
-- filing date; a value that changes in a later filing (a restatement) gets a
-- row of its own, so a reader can ask what was known on any past date.
-- period_start is empty for a balance-sheet fact, which is a value at
-- period_end. A refresh replaces a company's rows in one transaction.
--
-- research_status records, per stock and kind of fetch, the outcome of the
-- last attempt and when the data last stored successfully, so a failed
-- fetch keeps the old data and the app can say how old it is.

CREATE TABLE dividends (
    symbol     TEXT NOT NULL
        CHECK (length(symbol) BETWEEN 1 AND 10 AND symbol GLOB '[A-Z]*' AND symbol NOT GLOB '*[^A-Z0-9.-]*'),
    ex_date    TEXT NOT NULL
        CHECK (length(ex_date) = 10 AND ex_date GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]'),
    -- Cash per share, above zero: digits with an optional fraction.
    amount     TEXT NOT NULL
        CHECK (length(amount) BETWEEN 1 AND 32 AND amount GLOB '[0-9]*' AND amount NOT GLOB '*[^0-9.]*'
               AND amount NOT GLOB '*.*.*' AND amount NOT GLOB '*.' AND amount GLOB '*[1-9]*'),
    source     TEXT NOT NULL CHECK (source <> '' AND source NOT GLOB '*[^a-z0-9_]*'),
    fetched_at TEXT NOT NULL
        CHECK (length(fetched_at) = 30 AND fetched_at GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]T[0-9][0-9]:[0-9][0-9]:[0-9][0-9].[0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9]Z'),
    PRIMARY KEY (symbol, ex_date, source)
) STRICT;

CREATE TABLE splits (
    symbol     TEXT NOT NULL
        CHECK (length(symbol) BETWEEN 1 AND 10 AND symbol GLOB '[A-Z]*' AND symbol NOT GLOB '*[^A-Z0-9.-]*'),
    ex_date    TEXT NOT NULL
        CHECK (length(ex_date) = 10 AND ex_date GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]'),
    -- New shares per old share: 4 for a four-for-one split, 0.1 for a
    -- one-for-ten reverse split. Never 1, never 0.
    factor     TEXT NOT NULL
        CHECK (length(factor) BETWEEN 1 AND 32 AND factor GLOB '[0-9]*' AND factor NOT GLOB '*[^0-9.]*'
               AND factor NOT GLOB '*.*.*' AND factor NOT GLOB '*.' AND factor GLOB '*[1-9]*'
               AND factor NOT IN ('1', '1.0', '1.00')),
    source     TEXT NOT NULL CHECK (source <> '' AND source NOT GLOB '*[^a-z0-9_]*'),
    fetched_at TEXT NOT NULL
        CHECK (length(fetched_at) = 30 AND fetched_at GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]T[0-9][0-9]:[0-9][0-9]:[0-9][0-9].[0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9]Z'),
    PRIMARY KEY (symbol, ex_date, source)
) STRICT;

CREATE TABLE sec_companies (
    symbol     TEXT    PRIMARY KEY
        CHECK (length(symbol) BETWEEN 1 AND 10 AND symbol GLOB '[A-Z]*' AND symbol NOT GLOB '*[^A-Z0-9.-]*'),
    -- The SEC's central index key for the company.
    cik        INTEGER NOT NULL CHECK (cik BETWEEN 1 AND 9999999999),
    name       TEXT    NOT NULL CHECK (length(name) <= 200)
) STRICT;

CREATE TABLE sec_facts (
    symbol       TEXT NOT NULL REFERENCES sec_companies (symbol) ON DELETE CASCADE,
    -- taxonomy:concept, such as us-gaap:NetIncomeLoss or
    -- dei:EntityCommonStockSharesOutstanding.
    concept      TEXT NOT NULL
        CHECK (length(concept) BETWEEN 3 AND 200 AND concept GLOB '[a-z]*:[A-Z]*' AND concept NOT GLOB '*[^A-Za-z0-9:-]*'),
    -- USD, USD/shares or shares.
    unit         TEXT NOT NULL CHECK (unit IN ('USD', 'USD/shares', 'shares')),
    period_start TEXT NOT NULL
        CHECK (period_start = '' OR (length(period_start) = 10
               AND period_start GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]')),
    period_end   TEXT NOT NULL
        CHECK (length(period_end) = 10 AND period_end GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]'),
    -- A signed plain decimal: an optional leading minus, digits, an optional
    -- fraction.
    value        TEXT NOT NULL
        CHECK (length(value) BETWEEN 1 AND 40 AND value NOT GLOB '*[^0-9.-]*' AND value NOT GLOB '?*-*'
               AND value NOT GLOB '*.*.*' AND value NOT GLOB '*.' AND value NOT GLOB '-' AND value NOT GLOB '-.*'
               AND value NOT GLOB '.*'),
    -- The form the value was first filed in, such as 10-K or 10-Q/A.
    form         TEXT NOT NULL CHECK (form IN ('10-K', '10-K/A', '10-Q', '10-Q/A', '10-KT', '10-KT/A')),
    filed        TEXT NOT NULL
        CHECK (length(filed) = 10 AND filed GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]'),
    PRIMARY KEY (symbol, concept, unit, period_start, period_end, filed),
    CHECK (period_start = '' OR period_start <= period_end)
) STRICT;

CREATE TABLE research_status (
    symbol     TEXT NOT NULL
        CHECK (length(symbol) BETWEEN 1 AND 10 AND symbol GLOB '[A-Z]*' AND symbol NOT GLOB '*[^A-Z0-9.-]*'),
    -- dividends: the one-time long reach for a stock's dividends and splits.
    -- sec: the company's facts from SEC filings.
    kind       TEXT NOT NULL CHECK (kind IN ('dividends', 'sec')),
    -- stored: fetched and stored. not_covered: the source has nothing for
    -- the stock (for sec, an ETF, a fund or a foreign filer). failed: the
    -- fetch failed; any data stored earlier stands.
    outcome    TEXT NOT NULL CHECK (outcome IN ('stored', 'not_covered', 'failed')),
    detail     TEXT NOT NULL CHECK (length(detail) <= 500),
    checked_at TEXT NOT NULL
        CHECK (length(checked_at) = 30 AND checked_at GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]T[0-9][0-9]:[0-9][0-9]:[0-9][0-9].[0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9]Z'),
    -- When the data last stored, or NULL if it never has.
    stored_at  TEXT
        CHECK (stored_at IS NULL OR (length(stored_at) = 30 AND stored_at GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]T[0-9][0-9]:[0-9][0-9]:[0-9][0-9].[0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9]Z')),
    -- For dividends: the earliest date the stored record reaches back to,
    -- once the long reach has stored. NULL otherwise.
    reach_from TEXT
        CHECK (reach_from IS NULL OR (length(reach_from) = 10
               AND reach_from GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]')),
    PRIMARY KEY (symbol, kind),
    CHECK (outcome <> 'stored' OR (detail = '' AND stored_at = checked_at)),
    CHECK (kind = 'dividends' OR reach_from IS NULL)
) STRICT;
