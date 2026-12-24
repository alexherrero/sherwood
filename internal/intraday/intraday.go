// Package intraday keeps the prices during the day that the phone app shows:
// five-minute prices of the stocks and coins you hold, and of one you are
// looking at.
//
// They are for showing only. One source gives them and nothing checks them
// against another, so no rule, risk check, order, halt or paper record may
// read them; those keep to the checked closes and the checked run prices. A
// failure here is logged and changes nothing else.
//
// The price source's free plan has a daily allowance that the evening run and
// the strategies' own runs need. The charts get what is left after setting
// aside the most those may use, and stand still while a job runs or is about
// to.
package intraday

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/alexherrero/sherwood/internal/money"
	"github.com/alexherrero/sherwood/internal/prices"
	"github.com/alexherrero/sherwood/internal/store"
)

// keep is how long a price is kept: long enough for the last five sessions
// and the close before them, across any holiday.
const keep = 14 * 24 * time.Hour

// Querier is a database or a transaction to read from.
type Querier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// Price is a stock's or coin's price at an instant.
type Price struct {
	// At is when the price stood: the end of its bar, or when it was fetched
	// for a bar still forming then.
	At    time.Time
	Price money.Price
}

func scan(rows interface{ Scan(...any) error }) (Price, error) {
	var start, fetched string
	var p Price
	if err := rows.Scan(&start, &fetched, &p.Price); err != nil {
		return Price{}, err
	}
	from, err := store.ParseTime(start)
	if err != nil {
		return Price{}, err
	}
	got, err := store.ParseTime(fetched)
	if err != nil {
		return Price{}, err
	}
	p.At = from.Add(prices.DayBar)
	if got.Before(p.At) {
		p.At = got
	}
	return p, nil
}

// Since reads the symbol's prices from bars that began at from or later,
// oldest first.
func Since(ctx context.Context, q Querier, symbol string, from time.Time) ([]Price, error) {
	rows, err := q.QueryContext(ctx,
		`SELECT bar_start, fetched_at, price FROM intraday_prices WHERE symbol = ? AND bar_start >= ? ORDER BY bar_start`,
		symbol, store.FormatTime(from))
	if err != nil {
		return nil, fmt.Errorf("intraday: reading prices: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []Price
	for rows.Next() {
		p, err := scan(rows)
		if err != nil {
			return nil, fmt.Errorf("intraday: reading prices: %w", err)
		}
		out = append(out, p)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("intraday: reading prices: %w", err)
	}
	return out, nil
}

// Before reads the symbol's newest price from a bar that began before t; ok
// is false when there is none.
func Before(ctx context.Context, q Querier, symbol string, t time.Time) (p Price, ok bool, err error) {
	rows, err := q.QueryContext(ctx,
		`SELECT bar_start, fetched_at, price FROM intraday_prices WHERE symbol = ? AND bar_start < ? ORDER BY bar_start DESC LIMIT 1`,
		symbol, store.FormatTime(t))
	if err != nil {
		return Price{}, false, fmt.Errorf("intraday: reading the latest price: %w", err)
	}
	defer func() { _ = rows.Close() }()
	if rows.Next() {
		if p, err = scan(rows); err != nil {
			return Price{}, false, fmt.Errorf("intraday: reading the latest price: %w", err)
		}
		ok = true
	}
	if err := rows.Err(); err != nil {
		return Price{}, false, fmt.Errorf("intraday: reading the latest price: %w", err)
	}
	return p, ok, nil
}

// save records a fetch, replacing a bar that was still forming at the last
// one, and drops prices older than keep.
func save(ctx context.Context, st *store.Store, symbol, source string, ps []prices.DayPrice, now time.Time) (err error) {
	tx, err := st.Writer().BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("intraday: recording prices: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	at := store.FormatTime(now)
	for _, p := range ps {
		if p.Start.After(now) {
			return fmt.Errorf("intraday: a price for %s is from the future", symbol)
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO intraday_prices (symbol, bar_start, price, source, fetched_at) VALUES (?, ?, ?, ?, ?)
			 ON CONFLICT (symbol, bar_start) DO UPDATE SET price = excluded.price, source = excluded.source, fetched_at = excluded.fetched_at`,
			symbol, store.FormatTime(p.Start), p.Price, source, at); err != nil {
			return fmt.Errorf("intraday: recording prices: %w", err)
		}
	}
	old := now.Add(-keep)
	if _, err := tx.ExecContext(ctx, `DELETE FROM intraday_prices WHERE bar_start < ?`, store.FormatTime(old)); err != nil {
		return fmt.Errorf("intraday: dropping old prices: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM intraday_requests WHERE utc_date < ?`, store.FormatDate(old.UTC())); err != nil {
		return fmt.Errorf("intraday: dropping old counts: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("intraday: recording prices: %w", err)
	}
	return nil
}
