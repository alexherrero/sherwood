package books

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/alexherrero/sherwood/internal/clock"
	"github.com/alexherrero/sherwood/internal/config"
	"github.com/alexherrero/sherwood/internal/holdings"
	"github.com/alexherrero/sherwood/internal/money"
	"github.com/alexherrero/sherwood/internal/store"
)

// Value is one book's value after a run: the record each strategy is
// compared by. A book with a holding that has no checked close is not
// valued: Skipped says why, and the amounts are zero.
type Value struct {
	Strategy string
	// Date is the trading date whose closes valued the book.
	Date time.Time
	// Run is the job that recorded it.
	Run string
	At  time.Time
	// Cash and Holdings make up Value. Peak is the highest Value the book
	// has had, this one included.
	Cash, Holdings, Value, Peak money.Money
	Skipped                     string
}

// Scope picks the books a job values, and the time it reads them as of. The
// zero Scope is every book as it stands now.
type Scope struct {
	// Only reports whether the job values the book named name; nil means it
	// values them all.
	Only func(b holdings.Books, name string) bool
	// AsOf, when set, reads the books as they stood then, so a late run does
	// not price a day with what was traded since.
	AsOf time.Time
}

// books reads the books in the scope's time, or holdings.ErrNone.
func (sc Scope) books(ctx context.Context, tx *sql.Tx) (holdings.Books, error) {
	if sc.AsOf.IsZero() {
		return holdings.CurrentBooks(ctx, tx)
	}
	set, err := holdings.AsOf(ctx, tx, sc.AsOf)
	hasSet := err == nil
	if err != nil && !errors.Is(err, holdings.ErrNone) {
		return holdings.Books{}, err
	}
	cash, err := holdings.CashAsOf(ctx, tx, sc.AsOf)
	hasCash := err == nil
	if err != nil && !errors.Is(err, holdings.ErrNone) {
		return holdings.Books{}, err
	}
	switch {
	case hasSet && hasCash:
		return holdings.BooksOf(ctx, tx, &set, &cash)
	case hasSet:
		return holdings.BooksOf(ctx, tx, &set, nil)
	case hasCash:
		return holdings.BooksOf(ctx, tx, nil, &cash)
	}
	return holdings.Books{}, holdings.ErrNone
}

func (sc Scope) covers(b holdings.Books, name string) bool {
	return sc.Only == nil || sc.Only(b, name)
}

// RecordValues is Scope.RecordValues for every book as it stands now.
func RecordValues(ctx context.Context, s *store.Store, file *config.Strategy,
	closes map[string]money.Price, date time.Time, run string, at time.Time) ([]Value, error) {
	return Scope{}.RecordValues(ctx, s, file, closes, date, run, at)
}

// RecordValues values the scope's books at closes after the close of date and
// records one row for each, under run: the strategies in the strategy
// file's order, then any other book that holds shares or cash, then the
// unassigned book. A book with a holding missing from closes is recorded as
// skipped, naming the stocks. Before anything has been imported there are
// no books, and nothing is recorded. A book already recorded for the date
// and run keeps its row, so a run that is tried again adds nothing. It
// returns the rows it recorded.
func (sc Scope) RecordValues(ctx context.Context, s *store.Store, file *config.Strategy,
	closes map[string]money.Price, date time.Time, run string, at time.Time) ([]Value, error) {
	var made []Value
	err := inTx(ctx, s, func(tx *sql.Tx) error {
		b, err := sc.books(ctx, tx)
		if errors.Is(err, holdings.ErrNone) {
			return nil
		}
		if err != nil {
			return err
		}
		day := date.In(clock.Eastern).Format(clock.DateLayout)
		for _, name := range valuedBooks(file, b) {
			if !sc.covers(b, name) {
				continue
			}
			v := Value{Strategy: name, Date: date, Run: run, At: at}
			if missing := unpriced(b, name, closes); len(missing) > 0 {
				v.Skipped = "no checked close for " + strings.Join(missing, ", ")
			} else {
				v.Cash = b.CashOf(name)
				v.Value, _ = bookValue(b, name, closes)
				v.Holdings = v.Value.Sub(v.Cash)
				if v.Peak, err = peakOf(ctx, tx, name, v.Value); err != nil {
					return err
				}
			}
			res, err := tx.ExecContext(ctx, `INSERT INTO book_values
				(strategy, trading_date, run, at, cash, holdings_value, value, peak, skipped)
				VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?) ON CONFLICT (strategy, trading_date, run) DO NOTHING`,
				name, day, run, store.FormatTime(at), amount(v, v.Cash), amount(v, v.Holdings), amount(v, v.Value),
				amount(v, v.Peak), v.Skipped)
			if err != nil {
				return fmt.Errorf("books: recording %s's value: %w", name, err)
			}
			if n, err := res.RowsAffected(); err != nil {
				return fmt.Errorf("books: recording %s's value: %w", name, err)
			} else if n == 1 {
				made = append(made, v)
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return made, nil
}

// valuedBooks lists the books to value: the file's strategies in its order,
// then other books that hold anything, then the unassigned book.
func valuedBooks(file *config.Strategy, b holdings.Books) []string {
	var names []string
	for _, def := range file.Strategies {
		names = append(names, def.Name)
	}
	for _, name := range b.Names() {
		if name != holdings.Unassigned && !slices.Contains(names, name) {
			names = append(names, name)
		}
	}
	return append(names, holdings.Unassigned)
}

// unpriced lists the book's stocks with no close, in symbol order.
func unpriced(b holdings.Books, name string, closes map[string]money.Price) []string {
	var out []string
	for _, h := range b.Holdings(name) {
		if c, ok := closes[h.Symbol]; !ok || c.IsZero() {
			out = append(out, h.Symbol)
		}
	}
	return out
}

// peakOf is the larger of value and the book's highest recorded value.
func peakOf(ctx context.Context, tx *sql.Tx, name string, value money.Money) (money.Money, error) {
	var last money.Money
	err := tx.QueryRowContext(ctx, `SELECT peak FROM book_values WHERE strategy = ? AND peak IS NOT NULL
		ORDER BY id DESC LIMIT 1`, name).Scan(&last)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return value, nil
	case err != nil:
		return money.Money{}, fmt.Errorf("books: reading %s's highest value: %w", name, err)
	case last.Cmp(value) > 0:
		return last, nil
	}
	return value, nil
}

// amount is m for the database, or NULL when the book was not valued.
func amount(v Value, m money.Money) any {
	if v.Skipped != "" {
		return nil
	}
	return m.String()
}

// ReadValues returns every recorded book value, by trading date and then
// in the order recorded.
func ReadValues(ctx context.Context, q Querier) ([]Value, error) {
	rows, err := q.QueryContext(ctx, `SELECT strategy, trading_date, run, at, coalesce(cash, ''), coalesce(holdings_value, ''),
		coalesce(value, ''), coalesce(peak, ''), skipped FROM book_values ORDER BY trading_date, id`)
	if err != nil {
		return nil, fmt.Errorf("books: reading book values: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []Value
	for rows.Next() {
		var v Value
		var day, at, cash, held, value, peak string
		if err := rows.Scan(&v.Strategy, &day, &v.Run, &at, &cash, &held, &value, &peak, &v.Skipped); err != nil {
			return nil, fmt.Errorf("books: reading book values: %w", err)
		}
		if v.Date, err = time.ParseInLocation(clock.DateLayout, day, clock.Eastern); err != nil {
			return nil, fmt.Errorf("books: reading book values: %w", err)
		}
		if v.At, err = store.ParseTime(at); err != nil {
			return nil, fmt.Errorf("books: reading book values: %w", err)
		}
		if v.Skipped == "" {
			for _, f := range []struct {
				dst *money.Money
				src string
			}{{&v.Cash, cash}, {&v.Holdings, held}, {&v.Value, value}, {&v.Peak, peak}} {
				if *f.dst, err = money.ParseMoney(f.src); err != nil {
					return nil, fmt.Errorf("books: reading %s's value on %s: %w", v.Strategy, day, err)
				}
			}
		}
		out = append(out, v)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("books: reading book values: %w", err)
	}
	return out, nil
}
