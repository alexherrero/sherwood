-- 0016: crypto. A strategy may hold coins from the allowed list (task 012),
-- written CRYPTO:<code>, such as CRYPTO:BTC.
--
-- Every table a coin's symbol or quantity lands in is rebuilt with the same
-- rows and ids, as 0014 and 0015 rebuilt theirs: a symbol may now also be
-- CRYPTO: followed by capital letters and digits, and a quantity may carry
-- eight decimal places, a coin's finest increment. The other CHECKs are
-- unchanged. Deferring the foreign keys lets order_history and fills point
-- at no order between the drop and the copy back; they all point at theirs
-- again before the migration commits, or it fails. Each table's indexes and
-- triggers go with it and are made again after its rows are back.
--
-- In orders, a coin's protective sell (stop_sell) is a limit sell, not a
-- stop: a coin has no resting stop at the broker.
--
-- fills gains fee, what a crypto fill was charged under the broker's fee
-- schedule; NULL for every stock fill.
--
-- crypto_checks records the daily cross-check of each coin's bar; a check
-- tried again replaces its row, as a stock day's check does. A coin's
-- day is the UTC calendar day, every day of the week; its bar is stored in
-- price_bars with that UTC date as trading_date. price_days and
-- price_checks stay the stock market's, one row per stock trading date, so
-- nothing that reads them sees a weekend. usable_bars takes a coin's bar
-- when its own check agreed.
--
-- price_checks, holding_suggestions and feed_items keep stock symbols only:
-- the after-close check, the holdings suggestions and the research feed do
-- not take coins.

PRAGMA defer_foreign_keys = ON;

DROP VIEW usable_bars;
DROP VIEW current_holdings;

-- price_bars

CREATE TEMP TABLE price_bars_copy AS SELECT * FROM price_bars;

DROP TABLE price_bars;

CREATE TABLE price_bars (
    id           INTEGER PRIMARY KEY,
    symbol       TEXT    NOT NULL
        CHECK ((length(symbol) BETWEEN 1 AND 10 AND symbol GLOB '[A-Z]*' AND symbol NOT GLOB '*[^A-Z0-9.-]*')
               OR (length(symbol) BETWEEN 8 AND 17 AND symbol GLOB 'CRYPTO:[A-Z]*' AND substr(symbol, 8) NOT GLOB '*[^A-Z0-9]*')),
    trading_date TEXT    NOT NULL
        CHECK (length(trading_date) = 10 AND trading_date GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]'),
    -- The source's short name, such as tiingo or stooq.
    source       TEXT    NOT NULL
        CHECK (source <> '' AND source NOT GLOB '*[^a-z0-9_]*'),
    -- Prices are whole cents: digits, a point, two digits.
    open         TEXT    NOT NULL
        CHECK (length(open) BETWEEN 4 AND 24 AND open GLOB '[0-9]*.[0-9][0-9]' AND open NOT GLOB '*[^0-9.]*' AND instr(substr(open, 1, length(open) - 3), '.') = 0),
    high         TEXT    NOT NULL
        CHECK (length(high) BETWEEN 4 AND 24 AND high GLOB '[0-9]*.[0-9][0-9]' AND high NOT GLOB '*[^0-9.]*' AND instr(substr(high, 1, length(high) - 3), '.') = 0),
    low          TEXT    NOT NULL
        CHECK (length(low) BETWEEN 4 AND 24 AND low GLOB '[0-9]*.[0-9][0-9]' AND low NOT GLOB '*[^0-9.]*' AND instr(substr(low, 1, length(low) - 3), '.') = 0),
    close        TEXT    NOT NULL
        CHECK (length(close) BETWEEN 4 AND 24 AND close GLOB '[0-9]*.[0-9][0-9]' AND close NOT GLOB '*[^0-9.]*' AND instr(substr(close, 1, length(close) - 3), '.') = 0),
    volume       INTEGER NOT NULL CHECK (volume >= 0),
    fetched_at   TEXT    NOT NULL
        CHECK (length(fetched_at) = 30 AND fetched_at GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]T[0-9][0-9]:[0-9][0-9]:[0-9][0-9].[0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9]Z'),
    UNIQUE (symbol, trading_date, source)
) STRICT;

INSERT INTO price_bars (id, symbol, trading_date, source, open, high, low, close, volume, fetched_at)
SELECT id, symbol, trading_date, source, open, high, low, close, volume, fetched_at
FROM price_bars_copy;

DROP TABLE price_bars_copy;

CREATE INDEX price_bars_trading_date ON price_bars (trading_date, source);

-- signals

CREATE TEMP TABLE signals_copy AS SELECT * FROM signals;

DROP TABLE signals;

CREATE TABLE signals (
    id              INTEGER PRIMARY KEY,
    -- Hex SHA-256 of the strategy, stock, side, signal kind and trading date
    -- below (internal/signals.Key). Paper-trading's orders reuse it under
    -- their own unique constraint.
    idempotency_key TEXT    NOT NULL UNIQUE
        CHECK (length(idempotency_key) = 64 AND idempotency_key NOT GLOB '*[^0-9a-f]*'),
    -- The strategy's name in the strategy file.
    strategy        TEXT    NOT NULL CHECK (strategy <> ''),
    symbol          TEXT    NOT NULL
        CHECK ((length(symbol) BETWEEN 1 AND 10 AND symbol GLOB '[A-Z]*' AND symbol NOT GLOB '*[^A-Z0-9.-]*')
               OR (length(symbol) BETWEEN 8 AND 17 AND symbol GLOB 'CRYPTO:[A-Z]*' AND substr(symbol, 8) NOT GLOB '*[^A-Z0-9]*')),
    trading_date    TEXT    NOT NULL
        CHECK (length(trading_date) = 10 AND trading_date GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]'),
    side            TEXT    NOT NULL CHECK (side IN ('buy', 'sell')),
    -- buy: a stock not held. add: more of a holding. trim: part of a holding.
    -- sell: a rule's ordinary exit. stop_sell: a stop rule's sell, the
    -- protective sell that skips approval.
    kind            TEXT    NOT NULL CHECK (kind IN ('buy', 'add', 'trim', 'sell', 'stop_sell')),
    -- The type of the rule whose reason is kept.
    rule_type       TEXT    NOT NULL CHECK (rule_type <> ''),
    -- "<rule type>: <reason>", written by the rule itself.
    reason          TEXT    NOT NULL CHECK (reason <> ''),
    -- Hex SHA-256 of the strategy file that made the signal.
    strategy_hash   TEXT    NOT NULL
        CHECK (length(strategy_hash) = 64 AND strategy_hash NOT GLOB '*[^0-9a-f]*'),
    created_at      TEXT    NOT NULL
        CHECK (length(created_at) = 30 AND created_at GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]T[0-9][0-9]:[0-9][0-9]:[0-9][0-9].[0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9]Z'),
    UNIQUE (strategy, symbol, side, kind, trading_date),
    CHECK ((side = 'buy') = (kind IN ('buy', 'add')))
) STRICT;

INSERT INTO signals (id, idempotency_key, strategy, symbol, trading_date, side, kind, rule_type, reason, strategy_hash, created_at)
SELECT id, idempotency_key, strategy, symbol, trading_date, side, kind, rule_type, reason, strategy_hash, created_at
FROM signals_copy;

DROP TABLE signals_copy;

CREATE INDEX signals_trading_date ON signals (trading_date);

CREATE TRIGGER signals_no_update BEFORE UPDATE ON signals
BEGIN
    SELECT RAISE(ABORT, 'signals is append-only');
END;

CREATE TRIGGER signals_no_delete BEFORE DELETE ON signals
BEGIN
    SELECT RAISE(ABORT, 'signals is append-only');
END;

-- orders

CREATE TEMP TABLE orders_copy AS SELECT * FROM orders;

DROP TABLE orders;

CREATE TABLE orders (
    id              INTEGER PRIMARY KEY,
    -- signals.Key(strategy, symbol, side, kind, trading_date): re-running the
    -- signal job, restarting or replaying a day finds this order instead of
    -- making a second one. Passed to the broker as the client reference
    -- where the route accepts one.
    idempotency_key TEXT    NOT NULL UNIQUE
        CHECK (length(idempotency_key) = 64 AND idempotency_key NOT GLOB '*[^0-9a-f]*'),
    strategy        TEXT    NOT NULL CHECK (strategy <> ''),
    symbol          TEXT    NOT NULL
        CHECK ((length(symbol) BETWEEN 1 AND 10 AND symbol GLOB '[A-Z]*' AND symbol NOT GLOB '*[^A-Z0-9.-]*')
               OR (length(symbol) BETWEEN 8 AND 17 AND symbol GLOB 'CRYPTO:[A-Z]*' AND substr(symbol, 8) NOT GLOB '*[^A-Z0-9]*')),
    -- The trading date the order was made for.
    trading_date    TEXT    NOT NULL
        CHECK (length(trading_date) = 10 AND trading_date GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]'),
    side            TEXT    NOT NULL CHECK (side IN ('buy', 'sell')),
    -- The signal kind, as in signals.kind. stop_sell is the protective sell.
    kind            TEXT    NOT NULL CHECK (kind IN ('buy', 'add', 'trim', 'sell', 'stop_sell')),
    -- day_limit_buy: a day order with a limit. stop: a protective stop
    -- resting at the broker. sell_at_open: a sell made at the next open.
    -- limit_sell: a scheduled strategy's trim or exit, a limit sell sent at
    -- one of its runs.
    order_type      TEXT    NOT NULL CHECK (order_type IN ('day_limit_buy', 'stop', 'sell_at_open', 'limit_sell')),
    quantity        TEXT    NOT NULL
        CHECK (length(quantity) BETWEEN 1 AND 64 AND quantity GLOB '[0-9]*' AND quantity NOT GLOB '*[^0-9.]*'
               AND quantity NOT GLOB '*.*.*' AND quantity NOT GLOB '*.' AND quantity GLOB '*[1-9]*'
               AND quantity NOT GLOB '*.[0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9]*'),
    -- The limit of a day_limit_buy or a limit_sell, or the stop of a stop;
    -- NULL for a sell_at_open.
    price           TEXT
        CHECK (price IS NULL OR (length(price) BETWEEN 4 AND 24 AND price GLOB '[0-9]*.[0-9][0-9]' AND price NOT GLOB '*[^0-9.]*' AND instr(substr(price, 1, length(price) - 3), '.') = 0)),
    state           TEXT    NOT NULL
        CHECK (state IN ('proposed', 'awaiting_approval', 'approved', 'declined', 'blocked', 'submitted',
                         'accepted', 'partially_filled', 'filled', 'cancelled', 'rejected', 'expired', 'unknown')),
    -- The rule's reason, "<rule type>: <reason>", from the signal.
    reason          TEXT    NOT NULL CHECK (reason <> ''),
    -- The newest risk check's verdict in plain words, or NULL before the
    -- first check. Each verdict is also kept on the history row it came with.
    risk_verdict    TEXT    CHECK (risk_verdict IS NULL OR risk_verdict <> ''),
    strategy_hash   TEXT    NOT NULL
        CHECK (length(strategy_hash) = 64 AND strategy_hash NOT GLOB '*[^0-9a-f]*'),
    created_at      TEXT    NOT NULL
        CHECK (length(created_at) = 30 AND created_at GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]T[0-9][0-9]:[0-9][0-9]:[0-9][0-9].[0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9]Z'),
    updated_at      TEXT    NOT NULL
        CHECK (length(updated_at) = 30 AND updated_at GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]T[0-9][0-9]:[0-9][0-9]:[0-9][0-9].[0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9]Z'),
    -- The run of the strategy's schedule the order goes out at, for a
    -- strategy that sets runs; NULL for the default 09:35 send.
    send_at         TEXT
        CHECK (send_at IS NULL OR (length(send_at) = 30 AND send_at GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]T[0-9][0-9]:[0-9][0-9]:[0-9][0-9].[0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9]Z')),
    CHECK ((side = 'buy') = (kind IN ('buy', 'add'))),
    -- Each kind has one order type: buys and adds are day limit buys and
    -- protective sells are stops; trims and ordinary exits sell at the open,
    -- or, sent at a run, as limit sells. A coin has no resting stop: its
    -- protective sell is a limit sell sent at a run (0016).
    CHECK (order_type = CASE WHEN kind IN ('buy', 'add') THEN 'day_limit_buy'
                             WHEN kind = 'stop_sell' AND symbol GLOB 'CRYPTO:*' THEN 'limit_sell'
                             WHEN kind = 'stop_sell' THEN 'stop'
                             WHEN send_at IS NULL THEN 'sell_at_open'
                             ELSE 'limit_sell' END),
    CHECK ((price IS NULL) = (order_type = 'sell_at_open')),
    CHECK (updated_at >= created_at)
) STRICT;

INSERT INTO orders (id, idempotency_key, strategy, symbol, trading_date, side, kind, order_type, quantity, price, state, reason, risk_verdict, strategy_hash, created_at, updated_at, send_at)
SELECT id, idempotency_key, strategy, symbol, trading_date, side, kind, order_type, quantity, price, state, reason, risk_verdict, strategy_hash, created_at, updated_at, send_at
FROM orders_copy;

DROP TABLE orders_copy;

CREATE INDEX orders_trading_date ON orders (trading_date);

CREATE INDEX orders_state ON orders (state);

CREATE INDEX orders_send_at ON orders (strategy, send_at) WHERE send_at IS NOT NULL;

CREATE TRIGGER orders_start_proposed BEFORE INSERT ON orders
WHEN NEW.state <> 'proposed'
BEGIN
    SELECT RAISE(ABORT, 'orders must start in proposed');
END;

CREATE TRIGGER orders_fixed_fields BEFORE UPDATE ON orders
WHEN NEW.id IS NOT OLD.id
  OR NEW.idempotency_key IS NOT OLD.idempotency_key
  OR NEW.strategy IS NOT OLD.strategy
  OR NEW.symbol IS NOT OLD.symbol
  OR NEW.trading_date IS NOT OLD.trading_date
  OR NEW.side IS NOT OLD.side
  OR NEW.kind IS NOT OLD.kind
  OR NEW.order_type IS NOT OLD.order_type
  OR NEW.quantity IS NOT OLD.quantity
  OR NEW.price IS NOT OLD.price
  OR NEW.reason IS NOT OLD.reason
  OR NEW.strategy_hash IS NOT OLD.strategy_hash
  OR NEW.created_at IS NOT OLD.created_at
  OR NEW.send_at IS NOT OLD.send_at
BEGIN
    SELECT RAISE(ABORT, 'orders: only state, risk_verdict and updated_at may change');
END;

CREATE TRIGGER orders_state_recorded BEFORE UPDATE ON orders
WHEN NEW.state IS NOT (SELECT to_state FROM order_history WHERE order_id = NEW.id ORDER BY id DESC LIMIT 1)
BEGIN
    SELECT RAISE(ABORT, 'orders: state must match the newest order_history row');
END;

CREATE TRIGGER orders_updated_forward BEFORE UPDATE ON orders
WHEN NEW.updated_at < OLD.updated_at
BEGIN
    SELECT RAISE(ABORT, 'orders: updated_at may not go back');
END;

CREATE TRIGGER orders_no_delete BEFORE DELETE ON orders
BEGIN
    SELECT RAISE(ABORT, 'orders cannot be deleted');
END;

-- fills

CREATE TEMP TABLE fills_copy AS SELECT * FROM fills;

DROP TABLE fills;

CREATE TABLE fills (
    id           INTEGER PRIMARY KEY,
    order_id     INTEGER NOT NULL REFERENCES orders (id),
    -- The trading date the shares filled on.
    trading_date TEXT    NOT NULL
        CHECK (length(trading_date) = 10 AND trading_date GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]'),
    quantity     TEXT    NOT NULL
        CHECK (length(quantity) BETWEEN 1 AND 64 AND quantity GLOB '[0-9]*' AND quantity NOT GLOB '*[^0-9.]*'
               AND quantity NOT GLOB '*.*.*' AND quantity NOT GLOB '*.' AND quantity GLOB '*[1-9]*'
               AND quantity NOT GLOB '*.[0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9]*'),
    price        TEXT    NOT NULL
        CHECK (length(price) BETWEEN 4 AND 24 AND price GLOB '[0-9]*.[0-9][0-9]' AND price NOT GLOB '*[^0-9.]*' AND instr(substr(price, 1, length(price) - 3), '.') = 0),
    -- quantity × price, exactly.
    value        TEXT    NOT NULL
        CHECK (length(value) BETWEEN 4 AND 64 AND value GLOB '[0-9]*.[0-9][0-9]*' AND value NOT GLOB '*[^0-9.]*' AND value NOT GLOB '*.*.*'),
    -- Why it filled at that price, such as the paper fill model's reason.
    reason       TEXT    NOT NULL CHECK (reason <> ''),
    filled_at    TEXT    NOT NULL
        CHECK (length(filled_at) = 30 AND filled_at GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]T[0-9][0-9]:[0-9][0-9]:[0-9][0-9].[0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9]Z'),
    -- The average cost per share of the shares a sell took out of the
    -- book, exactly; NULL for a buy (0013).
    cost         TEXT
        CHECK (cost IS NULL OR (length(cost) BETWEEN 1 AND 64 AND cost GLOB '[0-9]*' AND cost NOT GLOB '*[^0-9.]*'
               AND cost NOT GLOB '*.*.*' AND cost NOT GLOB '*.')),
    -- What the fill was charged, in whole cents: a crypto fill's fee from
    -- the fee table (package coins). NULL for a fill with no fee, as every
    -- stock fill is.
    fee          TEXT
        CHECK (fee IS NULL OR (length(fee) BETWEEN 4 AND 24 AND fee GLOB '[0-9]*.[0-9][0-9]' AND fee NOT GLOB '*[^0-9.]*' AND instr(substr(fee, 1, length(fee) - 3), '.') = 0))
) STRICT;

INSERT INTO fills (id, order_id, trading_date, quantity, price, value, reason, filled_at, cost)
SELECT id, order_id, trading_date, quantity, price, value, reason, filled_at, cost
FROM fills_copy;

DROP TABLE fills_copy;

CREATE INDEX fills_order ON fills (order_id);

CREATE TRIGGER fills_no_update BEFORE UPDATE ON fills
BEGIN
    SELECT RAISE(ABORT, 'fills is append-only');
END;

CREATE TRIGGER fills_no_delete BEFORE DELETE ON fills
BEGIN
    SELECT RAISE(ABORT, 'fills is append-only');
END;

-- snapshot_holdings

CREATE TEMP TABLE snapshot_holdings_copy AS SELECT * FROM snapshot_holdings;

DROP TABLE snapshot_holdings;

CREATE TABLE snapshot_holdings (
    snapshot_id  INTEGER NOT NULL REFERENCES holding_snapshots (id),
    symbol       TEXT    NOT NULL
        CHECK ((length(symbol) BETWEEN 1 AND 10 AND symbol GLOB '[A-Z]*' AND symbol NOT GLOB '*[^A-Z0-9.-]*')
               OR (length(symbol) BETWEEN 8 AND 17 AND symbol GLOB 'CRYPTO:[A-Z]*' AND substr(symbol, 8) NOT GLOB '*[^A-Z0-9]*')),
    -- Shares held: more than zero, at most six decimal places.
    quantity     TEXT    NOT NULL
        CHECK (length(quantity) BETWEEN 1 AND 64 AND quantity GLOB '[0-9]*' AND quantity NOT GLOB '*[^0-9.]*'
               AND quantity NOT GLOB '*.*.*' AND quantity NOT GLOB '*.' AND quantity GLOB '*[1-9]*'
               AND quantity NOT GLOB '*.[0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9]*'),
    -- Average cost per share, exactly as the source gave it (it may carry
    -- more than two places). Never negative.
    average_cost TEXT    NOT NULL
        CHECK (length(average_cost) BETWEEN 1 AND 64 AND average_cost GLOB '[0-9]*' AND average_cost NOT GLOB '*[^0-9.]*'
               AND average_cost NOT GLOB '*.*.*' AND average_cost NOT GLOB '*.'),
    -- The trading date the holding was opened; trailing stops measure from it.
    opened_on    TEXT    NOT NULL
        CHECK (length(opened_on) = 10 AND opened_on GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]'),
    PRIMARY KEY (snapshot_id, symbol)
) STRICT;

INSERT INTO snapshot_holdings (snapshot_id, symbol, quantity, average_cost, opened_on)
SELECT snapshot_id, symbol, quantity, average_cost, opened_on
FROM snapshot_holdings_copy;

DROP TABLE snapshot_holdings_copy;

CREATE TRIGGER snapshot_holdings_no_update BEFORE UPDATE ON snapshot_holdings
BEGIN SELECT RAISE(ABORT, 'snapshot_holdings is append-only'); END;

CREATE TRIGGER snapshot_holdings_no_delete BEFORE DELETE ON snapshot_holdings
BEGIN SELECT RAISE(ABORT, 'snapshot_holdings is append-only'); END;

CREATE TRIGGER snapshot_holdings_fit
BEFORE INSERT ON snapshot_holdings
BEGIN
    SELECT RAISE(ABORT, 'snapshot_holdings may be added only to the newest snapshot')
    WHERE NEW.snapshot_id <> (SELECT max(id) FROM holding_snapshots);
    SELECT RAISE(ABORT, 'snapshot_holdings would exceed the snapshot''s holding_count')
    WHERE (SELECT count(*) FROM snapshot_holdings WHERE snapshot_id = NEW.snapshot_id)
          >= (SELECT holding_count FROM holding_snapshots WHERE id = NEW.snapshot_id);
END;

-- book_holdings

CREATE TEMP TABLE book_holdings_copy AS SELECT * FROM book_holdings;

DROP TABLE book_holdings;

CREATE TABLE book_holdings (
    snapshot_id  INTEGER NOT NULL REFERENCES holding_snapshots (id),
    revision     INTEGER NOT NULL CHECK (revision >= 0),
    strategy     TEXT    NOT NULL CHECK (strategy <> '' AND length(strategy) <= 200),
    symbol       TEXT    NOT NULL
        CHECK ((length(symbol) BETWEEN 1 AND 10 AND symbol GLOB '[A-Z]*' AND symbol NOT GLOB '*[^A-Z0-9.-]*')
               OR (length(symbol) BETWEEN 8 AND 17 AND symbol GLOB 'CRYPTO:[A-Z]*' AND substr(symbol, 8) NOT GLOB '*[^A-Z0-9]*')),
    quantity     TEXT    NOT NULL
        CHECK (length(quantity) BETWEEN 1 AND 64 AND quantity GLOB '[0-9]*' AND quantity NOT GLOB '*[^0-9.]*'
               AND quantity NOT GLOB '*.*.*' AND quantity NOT GLOB '*.' AND quantity GLOB '*[1-9]*'
               AND quantity NOT GLOB '*.[0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9]*'),
    average_cost TEXT    NOT NULL
        CHECK (length(average_cost) BETWEEN 1 AND 64 AND average_cost GLOB '[0-9]*' AND average_cost NOT GLOB '*[^0-9.]*'
               AND average_cost NOT GLOB '*.*.*' AND average_cost NOT GLOB '*.'),
    opened_on    TEXT    NOT NULL
        CHECK (length(opened_on) = 10 AND opened_on GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]'),
    PRIMARY KEY (snapshot_id, revision, strategy, symbol)
) STRICT;

INSERT INTO book_holdings (snapshot_id, revision, strategy, symbol, quantity, average_cost, opened_on)
SELECT snapshot_id, revision, strategy, symbol, quantity, average_cost, opened_on
FROM book_holdings_copy;

DROP TABLE book_holdings_copy;

CREATE TRIGGER book_holdings_no_update BEFORE UPDATE ON book_holdings
BEGIN SELECT RAISE(ABORT, 'book_holdings is append-only'); END;

CREATE TRIGGER book_holdings_no_delete BEFORE DELETE ON book_holdings
BEGIN SELECT RAISE(ABORT, 'book_holdings is append-only'); END;

CREATE TRIGGER book_holdings_newest
BEFORE INSERT ON book_holdings
WHEN NEW.snapshot_id <> (SELECT max(id) FROM holding_snapshots)
  OR NEW.revision < coalesce((SELECT max(revision) FROM book_holdings WHERE snapshot_id = NEW.snapshot_id), 0)
BEGIN
    SELECT RAISE(ABORT, 'book_holdings may be added only to the newest snapshot''s newest revision');
END;

-- run_prices

CREATE TEMP TABLE run_prices_copy AS SELECT * FROM run_prices;

DROP TABLE run_prices;

CREATE TABLE run_prices (
    id            INTEGER PRIMARY KEY,
    -- The strategy whose run checked the price, and the run: its trading
    -- date and the instant it was due.
    strategy      TEXT    NOT NULL CHECK (strategy <> ''),
    trading_date  TEXT    NOT NULL
        CHECK (length(trading_date) = 10 AND trading_date GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]'),
    run_at        TEXT    NOT NULL
        CHECK (length(run_at) = 30 AND run_at GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]T[0-9][0-9]:[0-9][0-9]:[0-9][0-9].[0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9]Z'),
    symbol        TEXT    NOT NULL
        CHECK ((length(symbol) BETWEEN 1 AND 10 AND symbol GLOB '[A-Z]*' AND symbol NOT GLOB '*[^A-Z0-9.-]*')
               OR (length(symbol) BETWEEN 8 AND 17 AND symbol GLOB 'CRYPTO:[A-Z]*' AND substr(symbol, 8) NOT GLOB '*[^A-Z0-9]*')),
    -- Each source's current price, NULL when it gave none.
    primary_source TEXT   NOT NULL CHECK (primary_source <> ''),
    primary_price TEXT
        CHECK (primary_price IS NULL OR (length(primary_price) BETWEEN 4 AND 24 AND primary_price GLOB '[0-9]*.[0-9][0-9]' AND primary_price NOT GLOB '*[^0-9.]*' AND instr(substr(primary_price, 1, length(primary_price) - 3), '.') = 0)),
    check_source  TEXT    NOT NULL CHECK (check_source <> ''),
    check_price   TEXT
        CHECK (check_price IS NULL OR (length(check_price) BETWEEN 4 AND 24 AND check_price GLOB '[0-9]*.[0-9][0-9]' AND check_price NOT GLOB '*[^0-9.]*' AND instr(substr(check_price, 1, length(check_price) - 3), '.') = 0)),
    -- agreed: the run used the primary price. missing: a source gave no
    -- price. stale: a source's price was not current at the run.
    -- disagreed: the two differ by more than the tolerance.
    status        TEXT    NOT NULL CHECK (status IN ('agreed', 'missing', 'stale', 'disagreed')),
    detail        TEXT    NOT NULL,
    -- 1 when the stock was held, so a disagreement halted trading.
    held          INTEGER NOT NULL CHECK (held IN (0, 1)),
    recorded_at   TEXT    NOT NULL
        CHECK (length(recorded_at) = 30 AND recorded_at GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]T[0-9][0-9]:[0-9][0-9]:[0-9][0-9].[0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9]Z'),
    UNIQUE (strategy, run_at, symbol),
    CHECK (status = 'missing' OR (primary_price IS NOT NULL AND check_price IS NOT NULL))
) STRICT;

INSERT INTO run_prices (id, strategy, trading_date, run_at, symbol, primary_source, primary_price, check_source, check_price, status, detail, held, recorded_at)
SELECT id, strategy, trading_date, run_at, symbol, primary_source, primary_price, check_source, check_price, status, detail, held, recorded_at
FROM run_prices_copy;

DROP TABLE run_prices_copy;

CREATE INDEX run_prices_run ON run_prices (strategy, run_at);

CREATE TRIGGER run_prices_no_update BEFORE UPDATE ON run_prices
BEGIN
    SELECT RAISE(ABORT, 'run_prices is append-only');
END;

CREATE TRIGGER run_prices_no_delete BEFORE DELETE ON run_prices
BEGIN
    SELECT RAISE(ABORT, 'run_prices is append-only');
END;

-- crypto_checks

CREATE TABLE crypto_checks (
    -- The UTC calendar day of the coin's daily bar.
    utc_date       TEXT    NOT NULL
        CHECK (length(utc_date) = 10 AND utc_date GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]'),
    symbol         TEXT    NOT NULL
        CHECK (length(symbol) BETWEEN 8 AND 17 AND symbol GLOB 'CRYPTO:[A-Z]*' AND substr(symbol, 8) NOT GLOB '*[^A-Z0-9]*'),
    primary_source TEXT    NOT NULL CHECK (primary_source <> ''),
    check_source   TEXT    NOT NULL CHECK (check_source <> '' AND check_source <> primary_source),
    -- The strategy file's price_cross_check_tolerance in force, as written.
    tolerance      TEXT    NOT NULL
        CHECK (tolerance <> '' AND tolerance NOT GLOB '*[^0-9.]*'),
    -- 1 for a coin a strategy held that day, 0 for one only listed.
    held           INTEGER NOT NULL CHECK (held IN (0, 1)),
    -- agreed, disagreed or missing, as in price_checks.
    outcome        TEXT    NOT NULL CHECK (outcome IN ('agreed', 'disagreed', 'missing')),
    -- 1 exactly when a held coin's sources disagreed: trading halts.
    halt           INTEGER NOT NULL CHECK (halt IN (0, 1)),
    detail         TEXT    NOT NULL DEFAULT '',
    checked_at     TEXT    NOT NULL
        CHECK (length(checked_at) = 30 AND checked_at GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]T[0-9][0-9]:[0-9][0-9]:[0-9][0-9].[0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9]Z'),
    PRIMARY KEY (utc_date, symbol),
    CHECK (halt = (held = 1 AND outcome = 'disagreed')),
    CHECK ((outcome = 'agreed') = (detail = ''))
) STRICT;

-- The views, as they were, with usable_bars taking agreed coin bars too.

CREATE VIEW usable_bars AS
SELECT b.symbol, b.trading_date, b.open, b.high, b.low, b.close, b.volume
FROM price_bars AS b
JOIN price_days AS d
    ON d.trading_date = b.trading_date AND d.usable = 1 AND b.source = d.primary_source
JOIN price_checks AS c
    ON c.trading_date = b.trading_date AND c.symbol = b.symbol AND c.outcome = 'agreed'
UNION ALL
SELECT b.symbol, b.trading_date, b.open, b.high, b.low, b.close, b.volume
FROM price_bars AS b
JOIN crypto_checks AS k
    ON k.utc_date = b.trading_date AND k.symbol = b.symbol AND k.outcome = 'agreed' AND b.source = k.primary_source;

CREATE VIEW current_holdings AS
SELECT s.id AS snapshot_id, s.source, s.as_of, s.over_limit,
       h.symbol, h.quantity, h.average_cost, h.opened_on
FROM holding_snapshots AS s
JOIN snapshot_holdings AS h ON h.snapshot_id = s.id
WHERE s.id = (SELECT max(id) FROM holding_snapshots);
