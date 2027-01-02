package books

import (
	"context"
	"fmt"
	"time"

	"github.com/shopspring/decimal"

	"github.com/alexherrero/sherwood/internal/clock"
	"github.com/alexherrero/sherwood/internal/holdings"
	"github.com/alexherrero/sherwood/internal/money"
	"github.com/alexherrero/sherwood/internal/store"
)

// CoinRun is a job that values the books as they stood at its own hour,
// however late it runs (Scope.AsOf).
type CoinRun struct {
	Job string
	// Hour and Minute are its time on the trading date, in US Eastern.
	Hour, Minute int
}

// The crypto-close job's two attempts. Never rename one once it has run.
const (
	CryptoCloseJob      = "crypto-close"
	CryptoCloseRetryJob = "crypto-close-retry"
)

// CoinRuns are the crypto-close job's attempts, in order.
var CoinRuns = []CoinRun{{CryptoCloseJob, 20, 15}, {CryptoCloseRetryJob, 22, 0}}

// CapitalMove is cash moved into or out of a strategy's book other than by its
// trading: its capital, from or to the unassigned book, or a rebalance's move,
// from or to the other strategies.
type CapitalMove struct {
	Strategy string
	// Amount went into the strategy's book, or out of it when negative.
	Amount money.Money
	// First is true for a strategy's first funding.
	First bool
	// At is when the move was made.
	At time.Time
	// Since is the time of the cash reading whose books the move rewrote. A
	// move writes no new reading, so the books read as of any time from Since
	// on count it, even a time before At.
	Since time.Time
}

// CapitalMoves are every capital move recorded, in the order made.
type CapitalMoves []CapitalMove

// ReadCapitalMoves reads every capital move from the settings history, each
// with the cash reading whose books it rewrote.
func ReadCapitalMoves(ctx context.Context, q Querier) (CapitalMoves, error) {
	rows, err := q.QueryContext(ctx, `SELECT setting, coalesce(old_value, ''), coalesce(new_value, ''), changed_at
		FROM settings_changes WHERE setting LIKE ? ORDER BY id`, prefix+"%")
	if err != nil {
		return nil, fmt.Errorf("books: reading capital moves: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out CapitalMoves
	for rows.Next() {
		var name, before, after, at string
		if err := rows.Scan(&name, &before, &after, &at); err != nil {
			return nil, fmt.Errorf("books: reading capital moves: %w", err)
		}
		set, ok := ParseSetting(name)
		if !ok || set.Kind == KindShares {
			continue
		}
		m := CapitalMove{Strategy: set.Strategy, First: before == ""}
		if after != "" {
			if m.Amount, err = money.ParseMoney(after); err != nil {
				return nil, fmt.Errorf("books: reading %s: %w", name, err)
			}
		}
		if before != "" {
			was, err := money.ParseMoney(before)
			if err != nil {
				return nil, fmt.Errorf("books: reading %s: %w", name, err)
			}
			m.Amount = m.Amount.Sub(was)
		}
		if m.At, err = store.ParseTime(at); err != nil {
			return nil, fmt.Errorf("books: reading %s: %w", name, err)
		}
		if m.Since = m.At; !m.Amount.IsZero() {
			out = append(out, m)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("books: reading capital moves: %w", err)
	}
	if err := rows.Close(); err != nil {
		return nil, fmt.Errorf("books: reading capital moves: %w", err)
	}
	for i := range out {
		if err := out[i].findReading(ctx, q); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// findReading sets Since: the newest cash reading, as of no later than the
// move, with a revision that changed the strategy's cash by Amount. Without
// one, Since stays the time of the move.
func (m *CapitalMove) findReading(ctx context.Context, q Querier) error {
	rows, err := q.QueryContext(ctx, `SELECT c.as_of, coalesce(o.amount, '0'), coalesce(n.amount, '0')
		FROM (SELECT DISTINCT cash_id, revision FROM book_cash WHERE revision > 0) AS r
		JOIN cash_snapshots AS c ON c.id = r.cash_id
		LEFT JOIN book_cash AS n ON n.cash_id = r.cash_id AND n.revision = r.revision AND n.strategy = ?
		LEFT JOIN book_cash AS o ON o.cash_id = r.cash_id AND o.revision = r.revision - 1 AND o.strategy = ?
		WHERE c.as_of <= ? ORDER BY r.cash_id DESC, r.revision DESC`, m.Strategy, m.Strategy, store.FormatTime(m.At))
	if err != nil {
		return fmt.Errorf("books: reading %s's capital moves: %w", m.Strategy, err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var asOf string
		var before, after money.Money
		if err := rows.Scan(&asOf, &before, &after); err != nil {
			return fmt.Errorf("books: reading %s's capital moves: %w", m.Strategy, err)
		}
		if !after.Sub(before).Equal(m.Amount) {
			continue
		}
		if m.Since, err = store.ParseTime(asOf); err != nil {
			return fmt.Errorf("books: reading %s's capital moves: %w", m.Strategy, err)
		}
		return nil
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("books: reading %s's capital moves: %w", m.Strategy, err)
	}
	return nil
}

// Into is the capital moved into the book named name by the moves counted
// reports true for, less what they took out; a nil counted is all of them.
// The unassigned book has the other side of every move. A strategy's first
// funding is left out, because its record begins with it: a value recorded
// for an earlier day stands in for a strategy it replaced, not for an empty
// book.
func (ms CapitalMoves) Into(name string, counted func(CapitalMove) bool) money.Money {
	var sum money.Money
	for _, m := range ms {
		switch {
		case counted != nil && !counted(m):
		case name == holdings.Unassigned:
			sum = sum.Sub(m.Amount)
		case name == m.Strategy && !m.First:
			sum = sum.Add(m.Amount)
		}
	}
	return sum
}

// Counts reports whether the recorded value counts the move m: it was made
// before the run valued the book, and a run that values the books as they
// stood at its own hour read them after the move's reading.
func (v Value) Counts(m CapitalMove) bool {
	if m.At.After(v.At) {
		return false
	}
	for _, r := range CoinRuns {
		if r.Job == v.Run {
			y, mo, d := v.Date.Date()
			return !m.Since.After(time.Date(y, mo, d, r.Hour, r.Minute, 0, 0, clock.Eastern))
		}
	}
	return true
}

// Yield is how a book has done since the first of its values, with the
// capital moved in or out counted as neither a gain nor a loss.
type Yield struct {
	// Value against Base is the return so far: the book's value, and what it
	// would be with nothing gained or lost. A book emptied of its last dollar
	// keeps the ones from before it was.
	Value, Base money.Money
	// Put is the first value and the capital moved in since, so the book's
	// value less Put is the dollars it made.
	Put money.Money
}

// yieldPlaces is how finely a base moved with its book's capital is kept.
const yieldPlaces = 16

// Chain measures a book's values one after another, from the first above
// zero. The zero Chain is ready to use.
type Chain struct {
	last Yield
	// before is the newest value, and into the capital it counts.
	before, into money.Money
}

// Add measures the book's next value, which counts into of capital in all
// (CapitalMoves.Into). Capital it counts that the value before did not
// changes the base in proportion, as it does a strategy's peak (movePeak),
// taking the book to be worth the value before when the move was made. What
// it had gained or lost between the two is so measured on the money it had
// after. Until a value is above zero the yield is zero.
func (c *Chain) Add(value, into money.Money) Yield {
	was, before, moved := c.last, c.before, into.Sub(c.into)
	c.before, c.into = value, into
	if !was.Base.IsPositive() {
		if value.IsPositive() {
			c.last = Yield{Value: value, Base: value, Put: value}
		}
		return c.last
	}
	y := Yield{Value: value, Base: was.Base, Put: was.Put.Add(moved)}
	after := before.Add(moved)
	switch {
	case moved.IsZero() && was.Value.Equal(before):
	case !after.IsPositive():
		y.Value = was.Value // emptied: nothing left to gain or lose on
	case was.Value.IsPositive():
		y.Base = rebase(after, was.Base, was.Value)
	default:
		y.Base = after
	}
	c.last = y
	return y
}

// rebase is amount times over divided by under.
func rebase(amount, over, under money.Money) money.Money {
	return money.FromDecimal(amount.Decimal().Mul(over.Decimal()).DivRound(under.Decimal(), yieldPlaces))
}

// Since is ys measured from the first of them, whose book was worth value,
// in place of the start of its chain.
func Since(ys []Yield, value money.Money) []Yield {
	out := make([]Yield, len(ys))
	for i, y := range ys {
		first := ys[0]
		if !first.Value.IsPositive() { // nothing to measure the chain from
			first.Value = value
		}
		out[i] = Yield{Value: y.Value, Base: first.Value, Put: value.Add(y.Put.Sub(first.Put))}
		if !y.Base.Equal(first.Base) {
			out[i].Base = rebase(y.Base, first.Value, first.Base)
		}
	}
	return out
}

// WorstDrop is the largest fall of the return from its highest so far, as a
// share, such as 0.25.
func WorstDrop(ys []Yield) decimal.Decimal {
	var worst decimal.Decimal
	var top Yield
	for _, y := range ys {
		// y.Value / y.Base against top.Value / top.Base, multiplied out.
		now, high := y.Value.Decimal().Mul(top.Base.Decimal()), top.Value.Decimal().Mul(y.Base.Decimal())
		if !top.Value.IsPositive() || now.GreaterThan(high) {
			top = y
			continue
		}
		if drop := high.Sub(now).Div(high); drop.GreaterThan(worst) {
			worst = drop
		}
	}
	return worst
}
