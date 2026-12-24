-- Prices during the day, for the phone app's charts and figures only. The
-- rules, the risk check, the orders and the paper record never read them:
-- they come from one source and nothing checks them against another.
CREATE TABLE intraday_prices (
    symbol     TEXT NOT NULL CHECK (symbol <> ''),
    -- When the five-minute bar began.
    bar_start  TEXT NOT NULL
        CHECK (length(bar_start) = 30 AND bar_start GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]T[0-9][0-9]:[0-9][0-9]:[0-9][0-9].[0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9]Z'),
    -- The bar's last price in dollars. A bar still forming when it was
    -- fetched is replaced at the next fetch.
    price      TEXT NOT NULL
        CHECK (length(price) BETWEEN 1 AND 64 AND price GLOB '[0-9]*' AND price NOT GLOB '*[^0-9.]*' AND price NOT GLOB '*.*.*' AND price NOT GLOB '*.'),
    source     TEXT NOT NULL CHECK (source <> ''),
    fetched_at TEXT NOT NULL
        CHECK (length(fetched_at) = 30 AND fetched_at GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]T[0-9][0-9]:[0-9][0-9]:[0-9][0-9].[0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9]Z'),
    PRIMARY KEY (symbol, bar_start)
) STRICT, WITHOUT ROWID;

-- How many price requests the charts have made on each UTC day, the day the
-- source counts its free allowance by, so a restart does not forget them.
CREATE TABLE intraday_requests (
    utc_date TEXT    NOT NULL PRIMARY KEY
        CHECK (length(utc_date) = 10 AND utc_date GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]'),
    requests INTEGER NOT NULL CHECK (requests > 0)
) STRICT;
