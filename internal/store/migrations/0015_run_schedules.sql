-- 0015: run schedules. A strategy may set its own run times (task 011);
-- each run checks a current price for its stocks, sends the orders approved
-- since its last run and runs its rules.
--
-- orders gains send_at, the run an order goes out at (NULL for the default
-- 09:35 send), and the order type limit_sell, a trim or exit sent at a run:
-- outside the regular session the broker takes limit orders only. Both sit
-- in CHECKs SQLite cannot change in place, so orders is rebuilt with the
-- same rows and ids, as 0014 rebuilt the snapshot tables. Deferring the
-- foreign keys lets order_history and fills point at no row between the
-- drop and the copy back; they all point at theirs again before the
-- migration commits, or it fails. The triggers on orders go with the table
-- and are made again; those on order_history and fills stay.
--
-- run_prices records each run's checked prices: both sources' current price
-- for every stock the strategy holds or watches, and what the check made of
-- them.

PRAGMA defer_foreign_keys = ON;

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
        CHECK (length(symbol) BETWEEN 1 AND 10 AND symbol GLOB '[A-Z]*' AND symbol NOT GLOB '*[^A-Z0-9.-]*'),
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
               AND quantity NOT GLOB '*.[0-9][0-9][0-9][0-9][0-9][0-9][0-9]*'),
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
    -- or, sent at a run, as limit sells.
    CHECK (order_type = CASE WHEN kind IN ('buy', 'add') THEN 'day_limit_buy'
                             WHEN kind = 'stop_sell' THEN 'stop'
                             WHEN send_at IS NULL THEN 'sell_at_open'
                             ELSE 'limit_sell' END),
    CHECK ((price IS NULL) = (order_type = 'sell_at_open')),
    CHECK (updated_at >= created_at)
) STRICT;

INSERT INTO orders (id, idempotency_key, strategy, symbol, trading_date, side, kind, order_type, quantity, price,
                    state, reason, risk_verdict, strategy_hash, created_at, updated_at, send_at)
SELECT id, idempotency_key, strategy, symbol, trading_date, side, kind, order_type, quantity, price,
       state, reason, risk_verdict, strategy_hash, created_at, updated_at, NULL
FROM orders_copy ORDER BY id;

DROP TABLE orders_copy;

CREATE INDEX orders_trading_date ON orders (trading_date);
CREATE INDEX orders_state ON orders (state);
CREATE INDEX orders_send_at ON orders (strategy, send_at) WHERE send_at IS NOT NULL;

-- An order is born proposed.
CREATE TRIGGER orders_start_proposed BEFORE INSERT ON orders
WHEN NEW.state <> 'proposed'
BEGIN
    SELECT RAISE(ABORT, 'orders must start in proposed');
END;

-- Only the state, the risk verdict and the updated time may change, and the
-- state must match the newest history row, so no state changes unrecorded.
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
        CHECK (length(symbol) BETWEEN 1 AND 10 AND symbol GLOB '[A-Z]*' AND symbol NOT GLOB '*[^A-Z0-9.-]*'),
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

CREATE INDEX run_prices_run ON run_prices (strategy, run_at);

CREATE TRIGGER run_prices_no_update BEFORE UPDATE ON run_prices
BEGIN
    SELECT RAISE(ABORT, 'run_prices is append-only');
END;

CREATE TRIGGER run_prices_no_delete BEFORE DELETE ON run_prices
BEGIN
    SELECT RAISE(ABORT, 'run_prices is append-only');
END;
