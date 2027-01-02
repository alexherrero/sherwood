package books

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/alexherrero/sherwood/internal/holdings"
	"github.com/alexherrero/sherwood/internal/limits"
	"github.com/alexherrero/sherwood/internal/money"
)

// ErrUneven means a transfer's amounts do not add up to zero.
var ErrUneven = errors.New("books: a transfer between strategies must add up to zero")

// Shift is cash moved into a strategy's book by a transfer, or out of it when
// Amount is below zero.
type Shift struct {
	Strategy string
	Amount   money.Money
}

// Transfer moves cash between strategies' books on tx, a transaction on the
// store's writer; the unassigned book takes no part. Each move is
// recorded in the settings history as books.<strategy>.rebalanced, apart from
// the capital the strategy has been given, so fund-books never moves it back;
// the returns count it as money put in or taken out, and the strategy's
// highest value moves with it in proportion (movePeak).
func Transfer(ctx context.Context, tx *sql.Tx, shifts []Shift, at time.Time) error {
	var sum money.Money
	moving := false
	for _, s := range shifts {
		sum = sum.Add(s.Amount)
		moving = moving || !s.Amount.IsZero()
	}
	switch {
	case !sum.IsZero():
		return fmt.Errorf("%w: they add up to %s", ErrUneven, sum)
	case !moving:
		return nil
	}
	bk, err := holdings.ReadBook(ctx, tx)
	if err != nil {
		return err
	}
	before, err := holdings.CurrentBooks(ctx, tx)
	if err != nil {
		return err
	}
	// Each dollar goes straight from a book that gives to one that takes.
	left := make([]money.Money, len(shifts))
	for i, s := range shifts {
		left[i] = s.Amount
	}
	for from, to := 0, 0; ; {
		for from < len(left) && !left[from].IsNegative() {
			from++
		}
		for to < len(left) && !left[to].IsPositive() {
			to++
		}
		if from == len(left) || to == len(left) {
			break
		}
		amount := left[from].Neg()
		if left[to].Cmp(amount) < 0 {
			amount = left[to]
		}
		if err := bk.MoveCash(shifts[from].Strategy, shifts[to].Strategy, amount); err != nil {
			return err
		}
		left[from], left[to] = left[from].Add(amount), left[to].Sub(amount)
	}
	if err := bk.WriteMoves(ctx, tx); err != nil {
		return err
	}
	for _, s := range shifts {
		if s.Amount.IsZero() {
			continue
		}
		if err := movePeak(ctx, tx, before, s.Strategy, s.Amount, at); err != nil {
			return err
		}
		was, err := rebalancedSoFar(ctx, tx, s.Strategy)
		if err != nil {
			return err
		}
		if err := limits.RecordChange(ctx, tx, at, Setting{Strategy: s.Strategy, Kind: KindRebalanced}.Name(),
			was.String(), was.Add(s.Amount).String(), limits.NAS); err != nil {
			return err
		}
	}
	return nil
}

// rebalancedSoFar is the cash rebalances have moved into a strategy's book so
// far, less what they moved out.
func rebalancedSoFar(ctx context.Context, q Querier, strategy string) (money.Money, error) {
	var text string
	err := q.QueryRowContext(ctx, `SELECT new_value FROM settings_changes WHERE setting = ? ORDER BY id DESC LIMIT 1`,
		Setting{Strategy: strategy, Kind: KindRebalanced}.Name()).Scan(&text)
	if errors.Is(err, sql.ErrNoRows) {
		return money.Money{}, nil
	}
	if err != nil {
		return money.Money{}, fmt.Errorf("books: reading what rebalances moved into %s: %w", strategy, err)
	}
	m, err := money.ParseMoney(text)
	if err != nil {
		return money.Money{}, fmt.Errorf("books: reading what rebalances moved into %s: %w", strategy, err)
	}
	return m, nil
}
