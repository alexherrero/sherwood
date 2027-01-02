package rebalance

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/shopspring/decimal"

	"github.com/alexherrero/sherwood/internal/books"
	"github.com/alexherrero/sherwood/internal/clock"
	"github.com/alexherrero/sherwood/internal/config"
	"github.com/alexherrero/sherwood/internal/holdings"
	"github.com/alexherrero/sherwood/internal/money"
	"github.com/alexherrero/sherwood/internal/orders"
	"github.com/alexherrero/sherwood/internal/signals"
)

// Smallest is the least worth moving, selling or buying.
var Smallest = money.Cents(100)

// staleDays is how many calendar days old a holding's newest checked close
// may be for a plan to value it.
const staleDays = 7

// Errors.
var (
	// ErrRefused wraps the reason no plan can be made, in plain words.
	ErrRefused = errors.New("rebalance: not possible now")
	// ErrOpen means a rebalance is already under way.
	ErrOpen = errors.New("rebalance: one is already under way")
	// ErrNone means no rebalance is under way.
	ErrNone = errors.New("rebalance: none is under way")
	// ErrChanged means the books or prices changed after the plan you saw.
	ErrChanged = errors.New("rebalance: the books, orders or prices changed since the plan was worked out; run it again")
)

func refuse(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrRefused, fmt.Sprintf(format, args...))
}

// Querier reads: a *sql.DB or a *sql.Tx.
type Querier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// Sell is shares a strategy sells to give its money.
type Sell struct {
	Symbol string
	// Shares are sold out of Held; Value is their worth at the close.
	Shares, Held money.Quantity
	Value        money.Money
}

// Line is one strategy's part of a plan.
type Line struct {
	Strategy string
	// Value is the book's worth; Target is its share of all of them.
	Value, Target money.Money
	// Amount moves into the book, or out of it when below zero. It is short
	// of Target less Value when some strategy cannot give all it is over by.
	Amount money.Money
	// Now is the free cash a strategy that gives moves at once.
	Now money.Money
	// Sells bring in the rest.
	Sells []Sell
}

// Plan is a rebalance worked out and not started.
type Plan struct {
	// Mode is the trading mode it is for.
	Mode  config.Mode
	Lines []Line
	// Total is what the strategies are worth together.
	Total money.Money
	// LeftOut names the strategies that take no part: those that trade on
	// paper only, in live mode.
	LeftOut []string
}

// Needed reports whether the plan moves anything.
func (p Plan) Needed() bool {
	return slices.ContainsFunc(p.Lines, func(l Line) bool { return !l.Amount.IsZero() })
}

// equal reports whether two plans do the same.
func (p Plan) equal(o Plan) bool {
	return p.Mode == o.Mode && slices.EqualFunc(p.Lines, o.Lines, func(a, b Line) bool {
		return a.Strategy == b.Strategy && a.Amount.Equal(b.Amount) && a.Now.Equal(b.Now) &&
			slices.EqualFunc(a.Sells, b.Sells, func(x, y Sell) bool { return x.Symbol == y.Symbol && x.Shares.Equal(y.Shares) })
	})
}

// takesPart lists file's strategies a rebalance in mode moves money between,
// and names the rest: in live mode a strategy kept on paper has no real money.
func takesPart(file *config.Strategy, mode config.Mode) (in []config.StrategyDef, out []string) {
	for _, def := range file.Strategies {
		if mode == config.ModeLive && def.PaperOnly {
			out = append(out, def.Name)
			continue
		}
		in = append(in, def)
	}
	return in, out
}

// Make works out a rebalance now, changing nothing. Each strategy's target is
// its capital's share of the strategies' worth together, at the newest checked
// closes. It refuses (ErrRefused) when it cannot value a book, and when a
// strategy has not been given its capital.
func Make(ctx context.Context, q Querier, file *config.Strategy, mode config.Mode, at time.Time) (Plan, error) {
	p := Plan{Mode: mode}
	defs, out := takesPart(file, mode)
	p.LeftOut = out
	if len(defs) < 2 {
		return Plan{}, refuse("it takes at least two strategies to move money between")
	}
	b, err := holdings.CurrentBooks(ctx, q)
	if errors.Is(err, holdings.ErrNone) {
		return Plan{}, refuse("no holdings or cash have been recorded yet")
	}
	if err != nil {
		return Plan{}, fmt.Errorf("rebalance: %w", err)
	}
	given, err := books.ReadGiven(ctx, q, file)
	if err != nil {
		return Plan{}, err
	}
	closes, err := freshCloses(ctx, q, at)
	if err != nil {
		return Plan{}, err
	}
	open, err := openOrders(ctx, q)
	if err != nil {
		return Plan{}, err
	}
	var capital money.Money
	for _, def := range defs {
		if !given[def.Name].Funded {
			return Plan{}, refuse("%s has not been given its capital yet", def.Name)
		}
		l := Line{Strategy: def.Name, Value: b.CashOf(def.Name)}
		for _, h := range b.Holdings(def.Name) {
			c, ok := closes[h.Symbol]
			if !ok {
				return Plan{}, refuse("%s holds %s, which has had no checked price in the last %d days, so it cannot be valued",
					def.Name, h.Symbol, staleDays)
			}
			l.Value = l.Value.Add(h.Value(c))
		}
		p.Total, capital = p.Total.Add(l.Value), capital.Add(def.Capital)
		p.Lines = append(p.Lines, l)
	}
	if !p.Total.IsPositive() || !capital.IsPositive() {
		return Plan{}, refuse("the strategies are worth nothing")
	}

	var gives, needs money.Money
	policy := money.PolicyFor(file.Limits.FractionalShares)
	for i, def := range defs {
		l := &p.Lines[i]
		l.Target = money.FromDecimal(p.Total.Decimal().Mul(def.Capital.Decimal()).Div(capital.Decimal())).RoundCents()
		over := floorCents(l.Value.Sub(l.Target))
		if over.Cmp(Smallest) < 0 {
			if under := floorCents(l.Target.Sub(l.Value)); under.Cmp(Smallest) >= 0 {
				l.Amount = under
				needs = needs.Add(under)
			}
			continue
		}
		free := floorCents(b.CashOf(def.Name).Sub(open.buys[def.Name]))
		l.Now = least(over, atLeastZero(free))
		if rest := over.Sub(l.Now); rest.Cmp(Smallest) >= 0 && !def.Scheduled() {
			if l.Sells, err = sellPart(b.Holdings(def.Name), closes, open, def.Name, rest, policy); err != nil {
				return Plan{}, err
			}
		}
		give := l.Now
		for _, s := range l.Sells {
			give = give.Add(s.Value)
		}
		give = least(floorCents(give), over)
		l.Amount = give.Neg()
		gives = gives.Add(give)
	}
	if gives.Cmp(Smallest) < 0 || needs.Cmp(Smallest) < 0 {
		for i := range p.Lines {
			p.Lines[i].Amount, p.Lines[i].Now, p.Lines[i].Sells = money.Money{}, money.Money{}, nil
		}
		return p, nil
	}
	p.match(gives, needs)
	return p, nil
}

// match makes what goes out equal what comes in: whichever side is larger is
// cut in proportion.
func (p *Plan) match(gives, needs money.Money) {
	total := least(gives, needs)
	cut := func(side func(money.Money) bool, from money.Money) {
		left, last := total, -1
		for i, l := range p.Lines {
			if side(l.Amount) {
				last = i
			}
		}
		for i := range p.Lines {
			l := &p.Lines[i]
			if !side(l.Amount) {
				continue
			}
			part := floorCents(money.FromDecimal(l.Amount.Abs().Decimal().Mul(total.Decimal()).Div(from.Decimal())))
			if i == last {
				part = left
			}
			left = left.Sub(part)
			if l.Amount.IsNegative() {
				part = part.Neg()
			}
			l.Amount = part
		}
	}
	cut(money.Money.IsPositive, needs)
	cut(money.Money.IsNegative, gives)
	for i := range p.Lines {
		if l := &p.Lines[i]; l.Amount.IsNegative() {
			l.Now = least(l.Now, l.Amount.Neg())
		}
	}
}

// sellPart is the shares to sell for amount: the same part of every holding,
// at its close, rounded down. Shares already in an open sell are left out.
func sellPart(held []holdings.Holding, closes map[string]money.Price, open openWork, strategy string,
	amount money.Money, policy money.QuantityPolicy) ([]Sell, error) {
	free := make([]money.Quantity, len(held))
	var worth money.Money
	for i, h := range held {
		q, err := h.Quantity.Sub(open.sells[bookStock{strategy, h.Symbol}])
		if err != nil {
			continue // all of it, or more, is being sold
		}
		free[i], worth = q, worth.Add(closes[h.Symbol].Mul(q))
	}
	if !worth.IsPositive() {
		return nil, nil
	}
	part := decimal.NewFromInt(1)
	if amount.Cmp(worth) < 0 {
		part = amount.Decimal().Div(worth.Decimal())
	}
	var out []Sell
	for i, h := range held {
		q, err := policy.Round(free[i].Decimal().Mul(part))
		if err != nil {
			return nil, fmt.Errorf("rebalance: %s's %s shares: %w", strategy, h.Symbol, err)
		}
		if v := closes[h.Symbol].Mul(q); v.Cmp(Smallest) >= 0 {
			out = append(out, Sell{Symbol: h.Symbol, Shares: q, Held: h.Quantity, Value: v})
		}
	}
	return out, nil
}

// bookStock is a stock in a strategy's book.
type bookStock struct{ strategy, symbol string }

// openWork is what orders not yet settled still have to do.
type openWork struct {
	// buys is the cash each strategy's buys may still spend.
	buys map[string]money.Money
	// sells is the shares each strategy's ordinary sells may still take.
	sells map[bookStock]money.Quantity
}

// unsettled are the states of an order that may still fill.
var unsettled = []orders.State{orders.Proposed, orders.AwaitingApproval, orders.Approved, orders.Submitted,
	orders.Accepted, orders.PartiallyFilled, orders.Unknown}

func openOrders(ctx context.Context, q Querier) (openWork, error) {
	w := openWork{buys: map[string]money.Money{}, sells: map[bookStock]money.Quantity{}}
	list, err := orders.InState(ctx, q, unsettled...)
	if err != nil {
		return w, err
	}
	for _, o := range list {
		if o.Protective() {
			continue
		}
		left, err := unfilled(ctx, q, o)
		if err != nil {
			return w, err
		}
		if o.Side == signals.SideSell {
			k := bookStock{o.Strategy, o.Symbol}
			w.sells[k] = w.sells[k].Add(left)
		} else if o.Price != nil {
			w.buys[o.Strategy] = w.buys[o.Strategy].Add(o.Price.Mul(left))
		}
	}
	return w, nil
}

// unfilled is the shares of o that have not filled.
func unfilled(ctx context.Context, q Querier, o orders.Order) (money.Quantity, error) {
	fills, err := orders.Fills(ctx, q, o.ID)
	if err != nil {
		return money.Quantity{}, err
	}
	left := o.Quantity
	for _, f := range fills {
		if left, err = left.Sub(f.Quantity); err != nil {
			return money.Quantity{}, fmt.Errorf("rebalance: order %d filled past its quantity: %w", o.ID, err)
		}
	}
	return left, nil
}

// freshCloses is each stock's newest checked close, leaving out any older
// than staleDays.
func freshCloses(ctx context.Context, q Querier, at time.Time) (map[string]money.Price, error) {
	today := clock.DateOf(at.In(clock.Eastern))
	rows, err := q.QueryContext(ctx, `SELECT b.symbol, b.close FROM usable_bars AS b
		WHERE b.trading_date >= ? AND b.trading_date = (SELECT max(u.trading_date) FROM usable_bars AS u
			WHERE u.symbol = b.symbol AND u.trading_date <= ?)`,
		today.AddDate(0, 0, -staleDays).Format(clock.DateLayout), today.Format(clock.DateLayout))
	if err != nil {
		return nil, fmt.Errorf("rebalance: reading the newest closes: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := map[string]money.Price{}
	for rows.Next() {
		var sym string
		var c money.Price
		if err := rows.Scan(&sym, &c); err != nil {
			return nil, fmt.Errorf("rebalance: reading the newest closes: %w", err)
		}
		if !c.IsZero() {
			out[sym] = c
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("rebalance: reading the newest closes: %w", err)
	}
	return out, nil
}

// floorCents rounds an amount down to the cent.
func floorCents(m money.Money) money.Money { return money.FromDecimal(m.Decimal().RoundFloor(2)) }

func least(a, b money.Money) money.Money {
	if a.Cmp(b) < 0 {
		return a
	}
	return b
}

func atLeastZero(m money.Money) money.Money {
	if m.IsNegative() {
		return money.Money{}
	}
	return m
}
