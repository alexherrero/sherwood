package orders

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/alexherrero/sherwood/internal/clock"
	"github.com/alexherrero/sherwood/internal/money"
	"github.com/alexherrero/sherwood/internal/risk"
	"github.com/alexherrero/sherwood/internal/signals"
	"github.com/alexherrero/sherwood/internal/store"
)

const orderColumns = `id, idempotency_key, strategy, symbol, trading_date, side, kind, order_type,
	quantity, price, state, reason, risk_verdict, strategy_hash, created_at, updated_at, send_at, overrides`

// Get reads one order by id, or ErrNotFound.
func Get(ctx context.Context, q Querier, id int64) (Order, error) {
	o, err := scanOrder(q.QueryRowContext(ctx, `SELECT `+orderColumns+` FROM orders WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return Order{}, fmt.Errorf("%w: id %d", ErrNotFound, id)
	}
	return o, err
}

// ByKey reads one order by its idempotency key, or ErrNotFound.
func ByKey(ctx context.Context, q Querier, key string) (Order, error) {
	o, err := scanOrder(q.QueryRowContext(ctx, `SELECT `+orderColumns+` FROM orders WHERE idempotency_key = ?`, key))
	if errors.Is(err, sql.ErrNoRows) {
		return Order{}, fmt.Errorf("%w: key %s", ErrNotFound, key)
	}
	return o, err
}

// ForDate lists the orders made for a trading date, oldest first.
func ForDate(ctx context.Context, q Querier, date time.Time) ([]Order, error) {
	return list(ctx, q, `SELECT `+orderColumns+` FROM orders WHERE trading_date = ? ORDER BY id`,
		clock.DateOf(date).Format(clock.DateLayout))
}

// SentAt lists strategy's orders that go out at the run at, oldest first.
func SentAt(ctx context.Context, q Querier, strategy string, at time.Time) ([]Order, error) {
	return list(ctx, q, `SELECT `+orderColumns+` FROM orders WHERE strategy = ? AND send_at = ? ORDER BY id`,
		strategy, store.FormatTime(at))
}

// ScheduledThrough lists strategy's orders that go out at one of its runs
// up to and including through, in any of the given states, oldest first.
func ScheduledThrough(ctx context.Context, q Querier, strategy string, through time.Time, states ...State) ([]Order, error) {
	args := []any{strategy, store.FormatTime(through)}
	for _, st := range states {
		if !st.Valid() {
			return nil, fmt.Errorf("%w: unknown state %q", ErrInvalid, st)
		}
		args = append(args, string(st))
	}
	if len(states) == 0 {
		return nil, nil
	}
	marks := strings.Repeat(", ?", len(states))[2:]
	return list(ctx, q, `SELECT `+orderColumns+` FROM orders WHERE strategy = ? AND send_at IS NOT NULL AND send_at <= ?
		AND state IN (`+marks+`) ORDER BY id`, args...)
}

// RecentFor lists strategy's newest n orders, newest first.
func RecentFor(ctx context.Context, q Querier, strategy string, n int) ([]Order, error) {
	return list(ctx, q, `SELECT `+orderColumns+` FROM orders WHERE strategy = ? ORDER BY id DESC LIMIT ?`, strategy, n)
}

// RecentOf lists symbol's newest n orders, whatever strategy they are for,
// newest first.
func RecentOf(ctx context.Context, q Querier, symbol string, n int) ([]Order, error) {
	return list(ctx, q, `SELECT `+orderColumns+` FROM orders WHERE symbol = ? ORDER BY id DESC LIMIT ?`, symbol, n)
}

// InState lists every order in any of the given states, oldest first.
func InState(ctx context.Context, q Querier, states ...State) ([]Order, error) {
	if len(states) == 0 {
		return nil, nil
	}
	args := make([]any, len(states))
	for i, st := range states {
		if !st.Valid() {
			return nil, fmt.Errorf("%w: unknown state %q", ErrInvalid, st)
		}
		args[i] = string(st)
	}
	marks := strings.Repeat(", ?", len(states))[2:]
	return list(ctx, q, `SELECT `+orderColumns+` FROM orders WHERE state IN (`+marks+`) ORDER BY id`, args...)
}

func list(ctx context.Context, q Querier, query string, args ...any) ([]Order, error) {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("orders: reading orders: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []Order
	for rows.Next() {
		o, err := scanOrder(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, o)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("orders: reading orders: %w", err)
	}
	return out, nil
}

type scanner interface {
	Scan(dest ...any) error
}

func scanOrder(r scanner) (Order, error) {
	var (
		o                         Order
		date, side, kind, typ, st string
		price, verdict, sendAt    sql.NullString
		overrides                 sql.NullString
		created, updated          string
	)
	err := r.Scan(&o.ID, &o.Key, &o.Strategy, &o.Symbol, &date, &side, &kind, &typ,
		&o.Quantity, &price, &st, &o.Reason, &verdict, &o.StrategyHash, &created, &updated, &sendAt, &overrides)
	if errors.Is(err, sql.ErrNoRows) {
		return Order{}, err
	}
	if err != nil {
		return Order{}, fmt.Errorf("orders: reading an order: %w", err)
	}
	o.Side, o.Kind, o.Type, o.State = signals.Side(side), signals.Kind(kind), Type(typ), State(st)
	o.Verdict = verdict.String
	if overrides.Valid {
		o.Overrides = strings.Split(overrides.String, "\n")
	}
	if price.Valid {
		p, err := money.ParsePrice(price.String)
		if err != nil {
			return Order{}, fmt.Errorf("orders: reading order %d's price: %w", o.ID, err)
		}
		o.Price = &p
	}
	if o.Date, err = parseDate(date); err != nil {
		return Order{}, fmt.Errorf("orders: reading order %d: %w", o.ID, err)
	}
	if o.Created, err = store.ParseTime(created); err != nil {
		return Order{}, fmt.Errorf("orders: reading order %d: %w", o.ID, err)
	}
	if o.Updated, err = store.ParseTime(updated); err != nil {
		return Order{}, fmt.Errorf("orders: reading order %d: %w", o.ID, err)
	}
	if sendAt.Valid {
		at, err := store.ParseTime(sendAt.String)
		if err != nil {
			return Order{}, fmt.Errorf("orders: reading order %d: %w", o.ID, err)
		}
		o.SendAt = &at
	}
	return o, nil
}

// History lists an order's changes, oldest first. The first is its creation.
func History(ctx context.Context, q Querier, id int64) ([]Event, error) {
	rows, err := q.QueryContext(ctx, `SELECT id, order_id, from_state, to_state, actor, reason, risk_verdict, at
		FROM order_history WHERE order_id = ? ORDER BY id`, id)
	if err != nil {
		return nil, fmt.Errorf("orders: reading order %d's history: %w", id, err)
	}
	defer func() { _ = rows.Close() }()
	var out []Event
	for rows.Next() {
		var (
			e             Event
			from, verdict sql.NullString
			to, actor, at string
		)
		if err := rows.Scan(&e.ID, &e.OrderID, &from, &to, &actor, &e.Reason, &verdict, &at); err != nil {
			return nil, fmt.Errorf("orders: reading order %d's history: %w", id, err)
		}
		e.From, e.To, e.Actor, e.Verdict = State(from.String), State(to), Actor(actor), verdict.String
		if e.At, err = store.ParseTime(at); err != nil {
			return nil, fmt.Errorf("orders: reading order %d's history: %w", id, err)
		}
		out = append(out, e)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("orders: reading order %d's history: %w", id, err)
	}
	return out, nil
}

// Fills lists an order's fills, oldest first.
func Fills(ctx context.Context, q Querier, id int64) ([]Fill, error) {
	rows, err := q.QueryContext(ctx, `SELECT id, order_id, trading_date, quantity, price, value, reason, filled_at, cost, fee
		FROM fills WHERE order_id = ? ORDER BY id`, id)
	if err != nil {
		return nil, fmt.Errorf("orders: reading order %d's fills: %w", id, err)
	}
	defer func() { _ = rows.Close() }()
	var out []Fill
	for rows.Next() {
		var (
			f        Fill
			date, at string
			cost     sql.NullString
			fee      sql.NullString
		)
		if err := rows.Scan(&f.ID, &f.OrderID, &date, &f.Quantity, &f.Price, &f.Value, &f.Reason, &at, &cost, &fee); err != nil {
			return nil, fmt.Errorf("orders: reading order %d's fills: %w", id, err)
		}
		if f.Date, err = parseDate(date); err != nil {
			return nil, fmt.Errorf("orders: reading order %d's fills: %w", id, err)
		}
		if f.At, err = store.ParseTime(at); err != nil {
			return nil, fmt.Errorf("orders: reading order %d's fills: %w", id, err)
		}
		if cost.Valid {
			c, err := money.ParseMoney(cost.String)
			if err != nil {
				return nil, fmt.Errorf("orders: reading order %d's fills: %w", id, err)
			}
			f.Cost = &c
		}
		if fee.Valid {
			c, err := money.ParseMoney(fee.String)
			if err != nil {
				return nil, fmt.Errorf("orders: reading order %d's fills: %w", id, err)
			}
			f.Fee = &c
		}
		out = append(out, f)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("orders: reading order %d's fills: %w", id, err)
	}
	return out, nil
}

// parseDate reads a stored trading date as midnight Eastern.
func parseDate(s string) (time.Time, error) {
	return time.ParseInLocation(clock.DateLayout, s, clock.Eastern)
}

// CryptoVolume is the value of strategy's coin fills from 30 days before at
// up to at: its trailing 30-day volume, which sets its tier in the crypto
// fee table (coins.Fee).
func CryptoVolume(ctx context.Context, q Querier, strategy string, at time.Time) (money.Money, error) {
	rows, err := q.QueryContext(ctx, `SELECT f.value FROM fills AS f JOIN orders AS o ON o.id = f.order_id
		WHERE o.strategy = ? AND o.symbol GLOB 'CRYPTO:*' AND f.filled_at >= ? AND f.filled_at < ?`,
		strategy, store.FormatTime(at.AddDate(0, 0, -30)), store.FormatTime(at))
	if err != nil {
		return money.Money{}, fmt.Errorf("orders: reading %s's crypto volume: %w", strategy, err)
	}
	defer func() { _ = rows.Close() }()
	var total money.Money
	for rows.Next() {
		var v money.Money
		if err := rows.Scan(&v); err != nil {
			return money.Money{}, fmt.Errorf("orders: reading %s's crypto volume: %w", strategy, err)
		}
		total = total.Add(v)
	}
	if err := rows.Err(); err != nil {
		return money.Money{}, fmt.Errorf("orders: reading %s's crypto volume: %w", strategy, err)
	}
	return total, nil
}

// CoinsStoppedOn is each coin's protective sell that filled on date but was
// made for an earlier one: a stop found hit at a day's last run fills at the
// next day's first. The same-day rule counts it on the day the coins were sold.
func CoinsStoppedOn(ctx context.Context, q Querier, date time.Time) ([]Order, error) {
	day := clock.DateOf(date).Format(clock.DateLayout)
	return list(ctx, q, `SELECT `+orderColumns+` FROM orders AS o
		WHERE o.kind = 'stop_sell' AND o.symbol GLOB 'CRYPTO:*' AND o.trading_date <> ?
		  AND EXISTS (SELECT 1 FROM fills AS f WHERE f.order_id = o.id AND f.trading_date = ?)
		ORDER BY o.id`, day, day)
}

// CoinsBought is each strategy's buys of each coin since the coin's latest
// usable close on or before through (the close prices.LatestCloses gives),
// oldest first, by strategy and symbol, for risk.Book.Bought. A coin's day is
// the UTC day, so its close is at 00:00 UTC the day after. A coin with no such
// close is absent.
func CoinsBought(ctx context.Context, q Querier, through time.Time) (map[string]map[string][]risk.Lot, error) {
	rows, err := q.QueryContext(ctx, `SELECT o.strategy, o.symbol, f.quantity, f.price
		FROM fills AS f JOIN orders AS o ON o.id = f.order_id
		WHERE o.side = 'buy' AND o.symbol GLOB 'CRYPTO:*'
		  AND f.filled_at >= (SELECT date(max(u.trading_date), '+1 day') || 'T00:00:00.000000000Z' FROM usable_bars AS u
		                      WHERE u.symbol = o.symbol AND u.trading_date <= ?)
		ORDER BY f.filled_at, f.id`,
		clock.DateOf(through).Format(clock.DateLayout))
	if err != nil {
		return nil, fmt.Errorf("orders: reading the coins bought: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := map[string]map[string][]risk.Lot{}
	for rows.Next() {
		var strategy, symbol string
		var lot risk.Lot
		if err := rows.Scan(&strategy, &symbol, &lot.Quantity, &lot.Price); err != nil {
			return nil, fmt.Errorf("orders: reading the coins bought: %w", err)
		}
		if out[strategy] == nil {
			out[strategy] = map[string][]risk.Lot{}
		}
		out[strategy][symbol] = append(out[strategy][symbol], lot)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("orders: reading the coins bought: %w", err)
	}
	return out, nil
}

// SellsUnder is the shares of symbol that the strategy's ordinary sells for
// the session already cover: those approved, sent, or in an unclear state,
// less what a partly filled one has already filled (the book no longer holds
// those). Protective stops are left out: they
// rest over the whole holding and are resized when it changes. except
// leaves one order out.
func SellsUnder(ctx context.Context, q Querier, strategy, symbol string, session time.Time, except int64) (money.Quantity, error) {
	list, err := ForDate(ctx, q, session)
	if err != nil {
		return money.Quantity{}, err
	}
	var total money.Quantity
	for _, o := range list {
		if o.ID == except || o.Strategy != strategy || o.Symbol != symbol || o.Side != signals.SideSell || o.Protective() {
			continue
		}
		switch o.State {
		case Approved, Submitted, Accepted, Unknown:
			total = total.Add(o.Quantity)
		case PartiallyFilled:
			left := o.Quantity
			fills, err := Fills(ctx, q, o.ID)
			if err != nil {
				return money.Quantity{}, err
			}
			for _, f := range fills {
				if left, err = left.Sub(f.Quantity); err != nil {
					return money.Quantity{}, err
				}
			}
			total = total.Add(left)
		}
	}
	return total, nil
}
