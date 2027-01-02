package books

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/shopspring/decimal"

	"github.com/alexherrero/sherwood/internal/clock"
	"github.com/alexherrero/sherwood/internal/config"
	"github.com/alexherrero/sherwood/internal/holdings"
	"github.com/alexherrero/sherwood/internal/limits"
	"github.com/alexherrero/sherwood/internal/money"
	"github.com/alexherrero/sherwood/internal/prices"
	"github.com/alexherrero/sherwood/internal/store"
)

// A strategy pauses when its book's value falls its max_loss_from_peak below
// the highest value recorded for it. A paused strategy's buys are refused by
// the risk check; its stops and its other sells carry on, and so do the
// other strategies. Only you resume it, from Settings on an approval device,
// with a reason. Capital moved in or out of the book is neither a gain nor a
// loss: it moves the highest value in proportion (movePeak).

// Errors Resume returns.
var (
	// ErrNotPaused means the strategy is not paused.
	ErrNotPaused = errors.New("books: the strategy is not paused")
	// ErrNoReason means the resume gave no reason, or one over 500
	// characters.
	ErrNoReason = errors.New("books: a resume needs a reason of at most 500 characters")
)

// Pause is a strategy's pause in force.
type Pause struct {
	Strategy string
	// Reason gives the figures behind the pause.
	Reason string
	At     time.Time
}

// Querier reads: a *sql.DB or a *sql.Tx.
type Querier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// Paused returns the pauses in force, by strategy: each strategy whose newest
// pause or resume is a pause.
func Paused(ctx context.Context, q Querier) (map[string]Pause, error) {
	rows, err := q.QueryContext(ctx, `SELECT p.strategy, p.reason, p.at FROM strategy_pauses AS p
		WHERE p.action = 'pause' AND p.id = (SELECT max(id) FROM strategy_pauses WHERE strategy = p.strategy)`)
	if err != nil {
		return nil, fmt.Errorf("books: reading pauses: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := map[string]Pause{}
	for rows.Next() {
		var p Pause
		var at string
		if err := rows.Scan(&p.Strategy, &p.Reason, &at); err != nil {
			return nil, fmt.Errorf("books: reading pauses: %w", err)
		}
		if p.At, err = store.ParseTime(at); err != nil {
			return nil, fmt.Errorf("books: reading pauses: %w", err)
		}
		out[p.Strategy] = p
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("books: reading pauses: %w", err)
	}
	return out, nil
}

// Reasons returns each paused strategy's reason, for the risk check
// (risk.NewBooks).
func Reasons(p map[string]Pause) map[string]string {
	out := make(map[string]string, len(p))
	for name, pause := range p {
		out[name] = pause.Reason
	}
	return out
}

// CheckPeaks is Scope.CheckPeaks for every strategy's book as it stands now.
func CheckPeaks(ctx context.Context, s *store.Store, file *config.Strategy,
	closes map[string]money.Price, date, at time.Time) ([]Pause, error) {
	return Scope{}.CheckPeaks(ctx, s, file, closes, date, at)
}

// CheckPeaks values each strategy's book in the scope at closes after the close of date,
// raises its recorded peak when the book is worth more, and pauses a
// strategy whose book has fallen its max_loss_from_peak below its peak, as
// in force (limits.StrategiesInForce: the file's, tightened from the phone
// app). A strategy already paused, or whose book cannot be
// valued (a holding with no close) or is worth nothing, is left as it is.
// So is one whose capital moved after the scope's AsOf: the peak already
// counts the move and the book as it stood then may not, so the next run
// checks it instead. It returns the pauses it made.
func (sc Scope) CheckPeaks(ctx context.Context, s *store.Store, file *config.Strategy,
	closes map[string]money.Price, date, at time.Time) ([]Pause, error) {
	var made []Pause
	err := inTx(ctx, s, func(tx *sql.Tx) error {
		lims, err := limits.StrategiesInForce(ctx, tx, file)
		if err != nil {
			return err
		}
		b, err := sc.books(ctx, tx)
		if errors.Is(err, holdings.ErrNone) {
			return nil
		}
		if err != nil {
			return err
		}
		paused, err := Paused(ctx, tx)
		if err != nil {
			return err
		}
		day := date.In(clock.Eastern).Format(clock.DateLayout)
		for _, def := range file.Strategies {
			if _, ok := paused[def.Name]; ok || !sc.covers(b, def.Name) {
				continue
			}
			if !sc.AsOf.IsZero() {
				moved, err := capitalMovedAfter(ctx, tx, def.Name, sc.AsOf)
				if err != nil {
					return err
				}
				if moved {
					continue
				}
			}
			value, ok := bookValue(b, def.Name, closes)
			if !ok || !value.IsPositive() {
				continue
			}
			var peak money.Money
			var peakDay string
			err := tx.QueryRowContext(ctx, `SELECT value, trading_date FROM book_peaks WHERE strategy = ?`, def.Name).Scan(&peak, &peakDay)
			switch {
			case errors.Is(err, sql.ErrNoRows), err == nil && value.Cmp(peak) > 0:
				if _, err := tx.ExecContext(ctx, `INSERT INTO book_peaks (strategy, value, trading_date) VALUES (?, ?, ?)
					ON CONFLICT (strategy) DO UPDATE SET value = excluded.value, trading_date = excluded.trading_date`,
					def.Name, value.String(), day); err != nil {
					return fmt.Errorf("books: recording %s's peak: %w", def.Name, err)
				}
				continue
			case err != nil:
				return fmt.Errorf("books: reading %s's peak: %w", def.Name, err)
			}
			loss, err := decimal.NewFromString(lims[def.Name].MaxLossFromPeak.String())
			if err != nil || !loss.IsPositive() {
				return fmt.Errorf("books: %s's max_loss_from_peak is not set", def.Name)
			}
			floor := peak.Decimal().Mul(decimal.NewFromInt(1).Sub(loss))
			if value.Decimal().Cmp(floor) > 0 {
				continue
			}
			fall := peak.Decimal().Sub(value.Decimal()).Div(peak.Decimal())
			reached, err := time.ParseInLocation(clock.DateLayout, peakDay, clock.Eastern)
			if err != nil {
				return fmt.Errorf("books: reading %s's peak: %w", def.Name, err)
			}
			counted := ""
			if moved, err := capitalMovedAfter(ctx, tx, def.Name, reached); err != nil {
				return err
			} else if moved {
				counted = " (counting the capital moved in or out from that day on)"
			}
			p := Pause{Strategy: def.Name, At: at, Reason: fmt.Sprintf(
				"%s's book was worth $%s at the %s close, %s below its highest value of $%s at the %s close%s, "+
					"which reaches its max_loss_from_peak of %s. Its buys are refused until you resume it in Settings; "+
					"its stops keep working.",
				def.Name, value.RoundCents(), day, percent(fall), peak.RoundCents(), peakDay, counted, percent(loss))}
			if _, err := tx.ExecContext(ctx, `INSERT INTO strategy_pauses (strategy, action, at, source, reason) VALUES (?, 'pause', ?, 'nas', ?)`,
				p.Strategy, store.FormatTime(at), p.Reason); err != nil {
				return fmt.Errorf("books: pausing %s: %w", def.Name, err)
			}
			made = append(made, p)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return made, nil
}

// peakPlaces is how finely a peak moved with its book's capital is kept.
const peakPlaces = 8

// movePeak moves a strategy's recorded peak in proportion to capital moved
// into its book, or out of it when moved is negative. The book then stands
// as far below its peak as it did before, so taking capital out does not
// read as a loss, and putting capital in does not hide one. b is the book
// before the move, valued at the newest checked close of each holding, or at
// its average cost when it has none. A book worth nothing on either side of
// the move has no proportion to keep, so its peak starts again from the next
// run's value, even when the book had lost money before it was emptied.
func movePeak(ctx context.Context, tx *sql.Tx, b holdings.Books, name string, moved money.Money, at time.Time) error {
	var peak money.Money
	err := tx.QueryRowContext(ctx, `SELECT value FROM book_peaks WHERE strategy = ?`, name).Scan(&peak)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("books: reading %s's peak: %w", name, err)
	}
	closes, err := prices.LatestCloses(ctx, tx, at)
	if err != nil {
		return fmt.Errorf("books: %w", err)
	}
	before := b.CashOf(name)
	for _, h := range b.Holdings(name) {
		if c, ok := closes[h.Symbol]; ok && !c.IsZero() {
			before = before.Add(h.Value(c))
		} else {
			before = before.Add(h.Cost())
		}
	}
	after := before.Add(moved)
	var next decimal.Decimal
	if before.IsPositive() && after.IsPositive() {
		next = peak.Decimal().Mul(after.Decimal()).DivRound(before.Decimal(), peakPlaces)
	}
	if !next.IsPositive() {
		if _, err := tx.ExecContext(ctx, `DELETE FROM book_peaks WHERE strategy = ?`, name); err != nil {
			return fmt.Errorf("books: clearing %s's peak: %w", name, err)
		}
		return nil
	}
	if _, err := tx.ExecContext(ctx, `UPDATE book_peaks SET value = ? WHERE strategy = ?`,
		money.FromDecimal(next).String(), name); err != nil {
		return fmt.Errorf("books: moving %s's peak with its capital: %w", name, err)
	}
	return nil
}

// capitalMovedAfter reports whether cash was moved into or out of the
// strategy's book later than t, as its capital or by a rebalance, its first
// funding included.
func capitalMovedAfter(ctx context.Context, q Querier, name string, t time.Time) (bool, error) {
	var moved bool
	err := q.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM settings_changes
		WHERE setting IN (?, ?) AND changed_at > ?)`, Setting{Strategy: name, Kind: KindCapital}.Name(),
		Setting{Strategy: name, Kind: KindRebalanced}.Name(), store.FormatTime(t)).Scan(&moved)
	if err != nil {
		return false, fmt.Errorf("books: reading %s's capital changes: %w", name, err)
	}
	return moved, nil
}

// bookValue is a book's cash plus its shares at closes; false when a share
// has no close.
func bookValue(b holdings.Books, name string, closes map[string]money.Price) (money.Money, bool) {
	v := b.CashOf(name)
	for _, h := range b.Holdings(name) {
		c, ok := closes[h.Symbol]
		if !ok || c.IsZero() {
			return money.Money{}, false
		}
		v = v.Add(h.Value(c))
	}
	return v, true
}

// percent writes a share as a percentage to one place, such as 0.153 as
// "15.3%".
func percent(d decimal.Decimal) string {
	return d.Mul(decimal.NewFromInt(100)).Round(1).String() + "%"
}

// Resume ends a strategy's pause, from the phone app, with your reason. Its
// peak is cleared, so the next run records the book's value then as its new
// peak.
func Resume(ctx context.Context, s *store.Store, strategy, reason string, at time.Time) error {
	reason = strings.TrimSpace(reason)
	if reason == "" || len(reason) > 500 {
		return ErrNoReason
	}
	return inTx(ctx, s, func(tx *sql.Tx) error {
		paused, err := Paused(ctx, tx)
		if err != nil {
			return err
		}
		if _, ok := paused[strategy]; !ok {
			return ErrNotPaused
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO strategy_pauses (strategy, action, at, source, reason) VALUES (?, 'resume', ?, 'phone', ?)`,
			strategy, store.FormatTime(at), reason); err != nil {
			return fmt.Errorf("books: resuming %s: %w", strategy, err)
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM book_peaks WHERE strategy = ?`, strategy); err != nil {
			return fmt.Errorf("books: clearing %s's peak: %w", strategy, err)
		}
		return nil
	})
}
