-- Rebalances you start with "sherwood rebalance": one-time moves of money
-- between the strategies, back to the shares their capital in the strategy
-- file gives them. Free cash moves at once; the rest moves at the evening
-- runs, as the sells it needs fill.

CREATE TABLE rebalances (
    id         INTEGER PRIMARY KEY,
    -- The trading mode it was started in. It ends if the mode changes.
    mode       TEXT NOT NULL CHECK (mode IN ('paper', 'live')),
    started_at TEXT NOT NULL
        CHECK (length(started_at) = 30 AND started_at GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]T[0-9][0-9]:[0-9][0-9]:[0-9][0-9].[0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9]Z'),
    -- When the last of the money had moved between the books, or the time
    -- for it ran out. NULL until then.
    moved_at   TEXT
        CHECK (moved_at IS NULL OR length(moved_at) = 30),
    -- When it ended, and why in plain words. Both NULL while it is under way.
    ended_at   TEXT
        CHECK (ended_at IS NULL OR length(ended_at) = 30),
    outcome    TEXT CHECK (outcome IS NULL OR length(trim(outcome)) BETWEEN 1 AND 500),
    CHECK ((ended_at IS NULL) = (outcome IS NULL))
) STRICT;

-- At most one is under way.
CREATE UNIQUE INDEX rebalances_one_open ON rebalances ((ended_at IS NULL)) WHERE ended_at IS NULL;

CREATE TABLE rebalance_books (
    rebalance_id INTEGER NOT NULL REFERENCES rebalances (id),
    strategy     TEXT NOT NULL CHECK (strategy <> '' AND length(strategy) <= 200),
    -- The dollars to move into the book, below zero for out of it, and how
    -- much of that has moved so far. Across a rebalance each adds up to zero.
    amount       TEXT NOT NULL CHECK (length(amount) BETWEEN 1 AND 64 AND amount GLOB '[0-9-]*' AND amount NOT GLOB '?*[^0-9.]*'),
    moved        TEXT NOT NULL CHECK (length(moved) BETWEEN 1 AND 64 AND moved GLOB '[0-9-]*' AND moved NOT GLOB '?*[^0-9.]*'),
    PRIMARY KEY (rebalance_id, strategy)
) STRICT, WITHOUT ROWID;

-- The shares you agreed to sell.
CREATE TABLE rebalance_sells (
    rebalance_id INTEGER NOT NULL REFERENCES rebalances (id),
    strategy     TEXT NOT NULL CHECK (strategy <> ''),
    symbol       TEXT NOT NULL CHECK (symbol <> ''),
    shares       TEXT NOT NULL CHECK (shares GLOB '[0-9]*' AND shares NOT GLOB '*[^0-9.]*' AND shares GLOB '*[1-9]*'),
    PRIMARY KEY (rebalance_id, strategy, symbol)
) STRICT, WITHOUT ROWID;

-- The orders made for a rebalance: its sells, and the top-ups of strategies
-- that buy and hold.
CREATE TABLE rebalance_orders (
    order_id     INTEGER NOT NULL PRIMARY KEY REFERENCES orders (id),
    rebalance_id INTEGER NOT NULL REFERENCES rebalances (id)
) STRICT;

CREATE INDEX rebalance_orders_by_rebalance ON rebalance_orders (rebalance_id, order_id);
