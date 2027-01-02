// Package books moves cash and shares between the strategy books outside of
// fills: funding each strategy with its capital, and assigning imported
// shares to a strategy.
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

	"github.com/alexherrero/sherwood/internal/config"
	"github.com/alexherrero/sherwood/internal/holdings"
	"github.com/alexherrero/sherwood/internal/limits"
	"github.com/alexherrero/sherwood/internal/money"
	"github.com/alexherrero/sherwood/internal/store"
)

// The kinds of book setting in the settings history.
const (
	// KindCapital records the capital a strategy has been given so far:
	// books.<strategy>.capital, old value before, new value after.
	KindCapital = "capital"
	// KindStartingCash and KindCash are the records of the portfolio-share
	// books before capital (v2.3.0): a strategy's starting cash, and a
	// rebalance's move of its cash. They are still read, never written.
	KindStartingCash = "starting_cash" // books.<strategy>.starting_cash
	KindCash         = "cash"          // books.<strategy>.cash
	KindShares       = "shares"        // books.<strategy>.shares.<SYMBOL>
	// KindRebalanced records the cash rebalances have moved into a
	// strategy's book in all, below zero for out of it (Transfer):
	// books.<strategy>.rebalanced. It is not part of the capital given.
	KindRebalanced = "rebalanced"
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
	for _, k := range []string{KindCapital, KindStartingCash, KindCash, KindRebalanced} {
		if strategy, found := strings.CutSuffix(rest, "."+k); found && strategy != "" {
			return Setting{Strategy: strategy, Kind: k}, true
		}
	}
	return Setting{}, false
}

var (
	// ErrUnknownStrategy means a strategy the strategy file does not name.
	ErrUnknownStrategy = errors.New("books: no such strategy in the strategy file")
	// ErrNoCash means no cash reading has been recorded, so there is no
	// unassigned cash to fund a strategy from.
	ErrNoCash = errors.New("books: no cash reading has been recorded yet")
	// ErrChanged means the books changed between the plan you were shown
	// and the move.
	ErrChanged = errors.New("books: the books changed since the moves were worked out; run it again")
)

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

// Given is the capital a strategy has been given so far.
type Given struct {
	Amount money.Money
	// Funded is false for a strategy that has never been given its capital.
	Funded bool
}

// ReadGiven returns the capital each of file's strategies has been given so
// far, by name: the newest books.<strategy>.capital record. A strategy funded
// before capital existed (v2.3.0) counts its starting cash plus each later
// rebalance move of its cash.
func ReadGiven(ctx context.Context, q Querier, file *config.Strategy) (map[string]Given, error) {
	out := make(map[string]Given, len(file.Strategies))
	for _, def := range file.Strategies {
		g, err := givenTo(ctx, q, def.Name)
		if err != nil {
			return nil, err
		}
		out[def.Name] = g
	}
	return out, nil
}

func givenTo(ctx context.Context, q Querier, strategy string) (Given, error) {
	rows, err := q.QueryContext(ctx, `SELECT setting, coalesce(old_value, ''), coalesce(new_value, '') FROM settings_changes
		WHERE setting IN (?, ?, ?) ORDER BY id`,
		Setting{Strategy: strategy, Kind: KindCapital}.Name(), Setting{Strategy: strategy, Kind: KindStartingCash}.Name(),
		Setting{Strategy: strategy, Kind: KindCash}.Name())
	if err != nil {
		return Given{}, fmt.Errorf("books: reading %s's capital: %w", strategy, err)
	}
	defer func() { _ = rows.Close() }()
	var g Given
	parse := func(name, text string) (money.Money, error) {
		if text == "" {
			return money.Money{}, nil
		}
		m, err := money.ParseMoney(text)
		if err != nil {
			return money.Money{}, fmt.Errorf("books: reading %s: %w", name, err)
		}
		return m, nil
	}
	for rows.Next() {
		var name, oldV, newV string
		if err := rows.Scan(&name, &oldV, &newV); err != nil {
			return Given{}, fmt.Errorf("books: reading %s's capital: %w", strategy, err)
		}
		set, _ := ParseSetting(name)
		after, err := parse(name, newV)
		if err != nil {
			return Given{}, err
		}
		switch set.Kind {
		case KindCapital:
			g = Given{Amount: after, Funded: true}
		case KindStartingCash: // a short v2.3.0 funding may have given nothing
			g = Given{Amount: after, Funded: after.IsPositive()}
		case KindCash:
			before, err := parse(name, oldV)
			if err != nil {
				return Given{}, err
			}
			g.Amount = g.Amount.Add(after.Sub(before))
		}
	}
	if err := rows.Err(); err != nil {
		return Given{}, fmt.Errorf("books: reading %s's capital: %w", strategy, err)
	}
	return g, nil
}

// Funded is one strategy's first funding at an after-close run.
type Funded struct {
	Strategy string
	// Capital is the strategy's capital in the strategy file.
	Capital money.Money
	// Moved is true when the capital moved from the unassigned book. It is
	// false when the unassigned cash, Spare, was short of it: nothing moved.
	Moved bool
	Spare money.Money
}

// FundNew gives each strategy in file that has never been given its capital
// its whole capital from the unassigned book's cash, in the file's order. A
// strategy whose capital the unassigned cash cannot cover in full gets
// nothing, is listed with Moved false, and is tried again at the next call.
// It does nothing before any holdings or cash have been recorded. A strategy
// already funded keeps what it has: a later change to its capital moves cash
// only through Plan and Fund (sherwood fund-books).
func FundNew(ctx context.Context, s *store.Store, file *config.Strategy, at time.Time) ([]Funded, error) {
	var out []Funded
	err := inTx(ctx, s, func(tx *sql.Tx) error {
		b, err := holdings.CurrentBooks(ctx, tx)
		if err != nil {
			return err // ErrNone: nothing recorded yet
		}
		if !b.HasCash {
			return nil
		}
		given, err := ReadGiven(ctx, tx, file)
		if err != nil {
			return err
		}
		bk, err := holdings.ReadBook(ctx, tx)
		if err != nil {
			return err
		}
		moved := false
		for _, def := range file.Strategies {
			if given[def.Name].Funded {
				continue
			}
			f := Funded{Strategy: def.Name, Capital: def.Capital, Spare: bk.Books().CashOf(holdings.Unassigned)}
			if f.Spare.Cmp(def.Capital) < 0 {
				out = append(out, f)
				continue
			}
			if err := movePeak(ctx, tx, bk.Books(), def.Name, def.Capital, at); err != nil {
				return err
			}
			if err := bk.MoveCash(holdings.Unassigned, def.Name, def.Capital); err != nil {
				return err
			}
			f.Moved, moved = true, true
			if err := limits.RecordChange(ctx, tx, at, Setting{Strategy: def.Name, Kind: KindCapital}.Name(), "",
				def.Capital.String(), limits.NAS); err != nil {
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

// Move is one strategy's line of fund-books.
type Move struct {
	Strategy string
	// Capital is the strategy's capital in the file; Given is the capital
	// it has been given so far, and GivenAfter what it will have been given
	// after the move.
	Capital, Given, GivenAfter money.Money
	// Before and After are the book's cash around the move. After is less
	// than Before when cash goes back to the unassigned book.
	Before, After money.Money
	// Short is what the move could not cover: the unassigned cash was short
	// of a whole raise (nothing moves), or the capital to give back is held
	// in shares, not cash.
	Short money.Money
}

// Moved reports whether the move changes the book's cash.
func (m Move) Moved() bool { return !m.Before.Equal(m.After) }

// Plan works out fund-books without changing anything: for each strategy in
// file, the difference between its capital and the capital it has been given
// so far (given, from ReadGiven). Gains and losses stay in the book: only
// capital moves. Books whose capital went down give cash back first, as far
// as their cash goes; then books whose capital went up, or that were never
// funded, take the whole difference from the unassigned book in the file's
// order, or nothing when the unassigned cash is short of it.
func Plan(b holdings.Books, file *config.Strategy, given map[string]Given) ([]Move, error) {
	if !b.HasCash {
		return nil, ErrNoCash
	}
	spare := b.CashOf(holdings.Unassigned)
	moves := make([]Move, len(file.Strategies))
	for i, def := range file.Strategies {
		cash := b.CashOf(def.Name)
		g := given[def.Name].Amount
		moves[i] = Move{Strategy: def.Name, Capital: def.Capital, Given: g, GivenAfter: g, Before: cash, After: cash}
	}
	for i := range moves { // give back first
		m := &moves[i]
		over := m.Given.Sub(m.Capital)
		if !over.IsPositive() {
			continue
		}
		back := money.Money{}
		if m.Before.IsPositive() {
			back = over
			if m.Before.Cmp(over) < 0 {
				back = m.Before
			}
		}
		m.After, m.GivenAfter, m.Short = m.Before.Sub(back), m.Given.Sub(back), over.Sub(back)
		spare = spare.Add(back)
	}
	for i := range moves { // then take, in the file's order, all or nothing
		m := &moves[i]
		under := m.Capital.Sub(m.Given)
		if !under.IsPositive() {
			continue
		}
		if spare.Cmp(under) < 0 {
			m.Short = under
			continue
		}
		m.After, m.GivenAfter = m.Before.Add(under), m.Capital
		spare = spare.Sub(under)
	}
	return moves, nil
}

// Fund makes the moves Plan gives now, which must equal want (the plan you
// were shown; ErrChanged otherwise), and records each moved strategy's
// capital given in the settings history. A moved strategy's highest value
// moves in proportion, so its max_loss_from_peak sees no loss in the move.
func Fund(ctx context.Context, s *store.Store, file *config.Strategy, want []Move, at time.Time) error {
	return inTx(ctx, s, func(tx *sql.Tx) error {
		bk, err := holdings.ReadBook(ctx, tx)
		if err != nil {
			return err
		}
		b, err := holdings.CurrentBooks(ctx, tx)
		if err != nil {
			return err
		}
		given, err := ReadGiven(ctx, tx, file)
		if err != nil {
			return err
		}
		moves, err := Plan(b, file, given)
		if err != nil {
			return err
		}
		if !slices.EqualFunc(moves, want, func(x, y Move) bool {
			return x.Strategy == y.Strategy && x.Before.Equal(y.Before) && x.After.Equal(y.After) && x.Given.Equal(y.Given)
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
			if !m.Moved() {
				continue
			}
			if err := movePeak(ctx, tx, b, m.Strategy, m.After.Sub(m.Before), at); err != nil {
				return err
			}
			before := ""
			if given[m.Strategy].Funded {
				before = m.Given.String()
			}
			if err := limits.RecordChange(ctx, tx, at, Setting{Strategy: m.Strategy, Kind: KindCapital}.Name(),
				before, m.GivenAfter.String(), limits.NAS); err != nil {
				return err
			}
		}
		return nil
	})
}
