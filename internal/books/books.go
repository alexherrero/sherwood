// Package books moves cash and shares between the strategy books outside of
// fills: each strategy's starting cash, assigning imported shares to a
// strategy, and rebalancing cash to the strategy file's portfolio shares.
//
// None of these changes the account's totals, so each is written as a new
// revision of the books (holdings.Book.WriteMoves), and each is recorded in
// the settings history with source nas, under a setting named by Setting.
package books

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/shopspring/decimal"

	"github.com/alexherrero/sherwood/internal/config"
	"github.com/alexherrero/sherwood/internal/holdings"
	"github.com/alexherrero/sherwood/internal/limits"
	"github.com/alexherrero/sherwood/internal/money"
	"github.com/alexherrero/sherwood/internal/store"
)

// The kinds of book setting in the settings history.
const (
	KindStartingCash = "starting_cash" // books.<strategy>.starting_cash
	KindCash         = "cash"          // books.<strategy>.cash
	KindShares       = "shares"        // books.<strategy>.shares.<SYMBOL>
)

const prefix = "books."

// Setting is a book setting's name, parsed.
type Setting struct {
	Strategy, Kind, Symbol string
}

// Name is the setting's dotted name in the settings history.
func (s Setting) Name() string {
	if s.Kind == KindShares {
		return prefix + s.Strategy + "." + KindShares + "." + s.Symbol
	}
	return prefix + s.Strategy + "." + s.Kind
}

// ParseSetting parses a book setting's name; ok is false for any other.
func ParseSetting(name string) (s Setting, ok bool) {
	rest, ok := strings.CutPrefix(name, prefix)
	if !ok {
		return Setting{}, false
	}
	if i := strings.LastIndex(rest, "."+KindShares+"."); i > 0 {
		return Setting{Strategy: rest[:i], Kind: KindShares, Symbol: rest[i+len(KindShares)+2:]}, true
	}
	for _, k := range []string{KindStartingCash, KindCash} {
		if strategy, found := strings.CutSuffix(rest, "."+k); found && strategy != "" {
			return Setting{Strategy: strategy, Kind: k}, true
		}
	}
	return Setting{}, false
}

var (
	// ErrUnknownStrategy means a strategy the strategy file does not name.
	ErrUnknownStrategy = errors.New("books: no such strategy in the strategy file")
	// ErrUnvalued means the account could not be valued: a holding has no
	// checked close, or no cash reading has been recorded.
	ErrUnvalued = errors.New("books: the account cannot be valued")
	// ErrChanged means the books changed between the plan you were shown
	// and the move.
	ErrChanged = errors.New("books: the books changed since the moves were worked out; run it again")
)

func share(def config.StrategyDef) (decimal.Decimal, error) {
	d, err := decimal.NewFromString(def.PortfolioShare.String())
	if err != nil {
		return decimal.Decimal{}, fmt.Errorf("books: strategy %q: portfolio_share %q: %w", def.Name, def.PortfolioShare, err)
	}
	return d, nil
}

// targetOf is share × value, in whole cents, rounded down.
func targetOf(def config.StrategyDef, value money.Money) (money.Money, error) {
	sh, err := share(def)
	if err != nil {
		return money.Money{}, err
	}
	return money.FromDecimal(value.Decimal().Mul(sh).Truncate(money.CentPlaces)), nil
}

func minMoney(a, b money.Money) money.Money {
	if a.Cmp(b) < 0 {
		return a
	}
	return b
}

func inTx(ctx context.Context, s *store.Store, f func(tx *sql.Tx) error) error {
	tx, err := s.Writer().BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("books: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := f(tx); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("books: committing: %w", err)
	}
	return nil
}

// Funded is one strategy's starting cash.
type Funded struct {
	Strategy string
	// Target is portfolio_share × the account's value.
	Target money.Money
	// Amount is what the unassigned book could give: Target, or less when
	// the unassigned cash was short.
	Amount money.Money
}

// StartingCash gives each strategy in file that has never had its starting
// cash set its starting cash: portfolio_share × value (the account's value
// at the run's close), moved from the unassigned book's cash, or as much of
// it as the unassigned book has. It is set once per strategy, so a strategy
// added to the file later gets its own at the next run; a later change to
// portfolio_share moves cash only through Rebalance. It does nothing before
// any holdings or cash have been recorded, or when value is not positive.
func StartingCash(ctx context.Context, s *store.Store, file *config.Strategy, value money.Money, at time.Time) ([]Funded, error) {
	if !value.IsPositive() {
		return nil, nil
	}
	var out []Funded
	err := inTx(ctx, s, func(tx *sql.Tx) error {
		if _, err := holdings.CurrentBooks(ctx, tx); err != nil {
			return err // ErrNone: nothing recorded yet
		}
		bk, err := holdings.ReadBook(ctx, tx)
		if err != nil {
			return err
		}
		moved := false
		for _, def := range file.Strategies {
			name := Setting{Strategy: def.Name, Kind: KindStartingCash}.Name()
			var n int
			if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM settings_changes WHERE setting = ?`, name).Scan(&n); err != nil {
				return fmt.Errorf("books: reading %s: %w", name, err)
			}
			if n > 0 {
				continue
			}
			target, err := targetOf(def, value)
			if err != nil {
				return err
			}
			f := Funded{Strategy: def.Name, Target: target}
			if spare := bk.Books().CashOf(holdings.Unassigned); spare.IsPositive() {
				f.Amount = minMoney(target, spare)
			}
			if f.Amount.IsPositive() {
				if err := bk.MoveCash(holdings.Unassigned, def.Name, f.Amount); err != nil {
					return err
				}
				moved = true
			}
			if err := limits.RecordChange(ctx, tx, at, name, "", f.Amount.String(), limits.NAS); err != nil {
				return err
			}
			out = append(out, f)
		}
		if moved {
			return bk.WriteMoves(ctx, tx)
		}
		return nil
	})
	if errors.Is(err, holdings.ErrNone) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return out, nil
}

// Assigned is one assign-holding move.
type Assigned struct {
	Strategy, Symbol string
	// Shares were moved from the unassigned book; Before and After are the
	// strategy's shares of the stock around the move.
	Shares, Before, After money.Quantity
	// Cost is the strategy's average cost after the move.
	Cost money.Money
	// Left is the unassigned shares left.
	Left money.Quantity
}

// Assign moves shares of symbol from the unassigned book to strategy's book,
// with their cost; nil shares moves every unassigned share of it. The
// strategy must be in file. It writes no new snapshot and records the change
// in the settings history.
func Assign(ctx context.Context, s *store.Store, file *config.Strategy, symbol, strategy string, shares *money.Quantity,
	at time.Time) (Assigned, error) {
	if !slices.ContainsFunc(file.Strategies, func(d config.StrategyDef) bool { return d.Name == strategy }) {
		return Assigned{}, fmt.Errorf("%w: %q", ErrUnknownStrategy, strategy)
	}
	a := Assigned{Strategy: strategy, Symbol: symbol}
	err := inTx(ctx, s, func(tx *sql.Tx) error {
		bk, err := holdings.ReadBook(ctx, tx)
		if err != nil {
			return err
		}
		b := bk.Books()
		spare, _ := b.Find(holdings.Unassigned, symbol)
		own, _ := b.Find(strategy, symbol)
		a.Shares, a.Before = spare.Quantity, own.Quantity
		if shares != nil {
			a.Shares = *shares
		}
		if err := bk.Assign(strategy, symbol, a.Shares); err != nil {
			return err
		}
		b = bk.Books()
		after, _ := b.Find(strategy, symbol)
		left, _ := b.Find(holdings.Unassigned, symbol)
		a.After, a.Cost, a.Left = after.Quantity, after.AverageCost, left.Quantity
		if err := bk.WriteMoves(ctx, tx); err != nil {
			return err
		}
		before := ""
		if !a.Before.IsZero() {
			before = a.Before.String()
		}
		return limits.RecordChange(ctx, tx, at, Setting{Strategy: strategy, Kind: KindShares, Symbol: symbol}.Name(),
			before, a.After.String(), limits.NAS)
	})
	if err != nil {
		return Assigned{}, err
	}
	return a, nil
}

// Move is one strategy's line of a rebalance.
type Move struct {
	Strategy string
	// Value is the book's value now (cash plus holdings at the latest
	// closes) and Target its portfolio_share of the account's value.
	Value, Target money.Money
	// Before and After are the book's cash around the move. After is less
	// than Before when cash goes back to the unassigned book.
	Before, After money.Money
	// Short is what the move could not cover: the unassigned cash ran out,
	// or the book's value over its target is in shares, not cash.
	Short money.Money
}

// Moved reports whether the move changes the book's cash.
func (m Move) Moved() bool { return !m.Before.Equal(m.After) }

// Plan works out the rebalance of b to file's portfolio shares at closes,
// without changing anything. Books over their target give back cash first,
// as much as they hold, then books under it take cash from the unassigned
// book in the file's order, as far as it goes. It refuses (ErrUnvalued) an
// account it cannot value.
func Plan(b holdings.Books, file *config.Strategy, closes map[string]money.Price) ([]Move, money.Money, error) {
	if !b.HasCash {
		return nil, money.Money{}, fmt.Errorf("%w: no cash reading has been recorded", ErrUnvalued)
	}
	var unpriced []string
	valueOf := func(hs []holdings.Holding) money.Money {
		var v money.Money
		for _, h := range hs {
			c, ok := closes[h.Symbol]
			if !ok {
				unpriced = append(unpriced, h.Symbol)
				continue
			}
			v = v.Add(h.Value(c))
		}
		return v
	}
	total := b.Cash.Amount.Add(valueOf(b.Set.Holdings))
	if len(unpriced) > 0 {
		return nil, money.Money{}, fmt.Errorf("%w: no checked close for %s", ErrUnvalued, strings.Join(unpriced, ", "))
	}
	spare := b.CashOf(holdings.Unassigned)
	moves := make([]Move, len(file.Strategies))
	for i, def := range file.Strategies {
		target, err := targetOf(def, total)
		if err != nil {
			return nil, money.Money{}, err
		}
		cash := b.CashOf(def.Name)
		moves[i] = Move{Strategy: def.Name, Value: cash.Add(valueOf(b.Holdings(def.Name))), Target: target,
			Before: cash, After: cash}
	}
	for i := range moves { // give back first
		m := &moves[i]
		over := m.Value.Sub(m.Target)
		if !over.IsPositive() {
			continue
		}
		back := money.Money{}
		if m.Before.IsPositive() {
			back = minMoney(over, m.Before)
		}
		m.After, m.Short = m.Before.Sub(back), over.Sub(back)
		spare = spare.Add(back)
	}
	for i := range moves { // then take, in the file's order
		m := &moves[i]
		under := m.Target.Sub(m.Value)
		if !under.IsPositive() {
			continue
		}
		take := money.Money{}
		if spare.IsPositive() {
			take = minMoney(under, spare)
		}
		m.After, m.Short = m.Before.Add(take), under.Sub(take)
		spare = spare.Sub(take)
	}
	return moves, total, nil
}

// Rebalance makes the moves Plan gives now, which must equal want (the plan
// you were shown; ErrChanged otherwise), and records each book's new cash in
// the settings history.
func Rebalance(ctx context.Context, s *store.Store, file *config.Strategy, closes map[string]money.Price,
	want []Move, at time.Time) error {
	return inTx(ctx, s, func(tx *sql.Tx) error {
		bk, err := holdings.ReadBook(ctx, tx)
		if err != nil {
			return err
		}
		b, err := holdings.CurrentBooks(ctx, tx)
		if err != nil {
			return err
		}
		moves, _, err := Plan(b, file, closes)
		if err != nil {
			return err
		}
		if !slices.EqualFunc(moves, want, func(x, y Move) bool {
			return x.Strategy == y.Strategy && x.Before.Equal(y.Before) && x.After.Equal(y.After)
		}) {
			return ErrChanged
		}
		changed := false
		for _, m := range moves { // give back first, so the unassigned cash covers the takes
			if m.After.Cmp(m.Before) < 0 {
				if err := bk.MoveCash(m.Strategy, holdings.Unassigned, m.Before.Sub(m.After)); err != nil {
					return err
				}
				changed = true
			}
		}
		for _, m := range moves {
			if m.After.Cmp(m.Before) > 0 {
				if err := bk.MoveCash(holdings.Unassigned, m.Strategy, m.After.Sub(m.Before)); err != nil {
					return err
				}
				changed = true
			}
		}
		if !changed {
			return nil
		}
		if err := bk.WriteMoves(ctx, tx); err != nil {
			return err
		}
		for _, m := range moves {
			if m.Moved() {
				if err := limits.RecordChange(ctx, tx, at, Setting{Strategy: m.Strategy, Kind: KindCash}.Name(),
					m.Before.String(), m.After.String(), limits.NAS); err != nil {
					return err
				}
			}
		}
		return nil
	})
}
