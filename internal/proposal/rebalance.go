package proposal

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/shopspring/decimal"

	"github.com/alexherrero/sherwood/internal/clock"
	"github.com/alexherrero/sherwood/internal/config"
	"github.com/alexherrero/sherwood/internal/limits"
	"github.com/alexherrero/sherwood/internal/money"
	"github.com/alexherrero/sherwood/internal/orders"
	"github.com/alexherrero/sherwood/internal/rebalance"
	"github.com/alexherrero/sherwood/internal/risk"
	"github.com/alexherrero/sherwood/internal/rules"
	"github.com/alexherrero/sherwood/internal/signals"
)

// RebalanceReason starts the stored reason of an order made for a rebalance.
const RebalanceReason = "rebalance: "

// rebalancer works out the evening's orders for a rebalance under way.
type rebalancer struct {
	p       *Proposer
	in      *inputs
	st      rebalance.Status
	session time.Time
	limits  map[string]config.StrategyLimits
	// orders counts each strategy's ordinary orders for the session: those
	// made, and those the signals are about to make.
	orders map[string]int
	// sides is which way each stock trades in the session, whatever the
	// strategy, and busy the strategy's stocks that have an order already.
	sides map[string]map[signals.Side]bool
	busy  map[string]bool
	// selling and buying are the dollars each strategy's open orders bring
	// in and may spend.
	selling, buying map[string]money.Money
	plans           []plan
	// left is true when something may still be sold or topped up at a later
	// run.
	left bool
	log  *slog.Logger
}

// rebalance adds the orders of the rebalance d carries to those the signals
// make: part of each holding of the strategies that have more to give, or,
// once the money has moved, top-ups for those that buy and hold. It keeps
// inside each strategy's own daily order count and largest order, so a
// rebalance may take several evenings. left reports whether the step it is at,
// selling or topping up, has more to do.
func (p *Proposer) rebalance(ctx context.Context, log *slog.Logger, d Day, in *inputs, from []plan, session time.Time) (plans []plan, left bool, err error) {
	q := p.cfg.Store.Reader()
	r := &rebalancer{p: p, in: in, st: *d.Rebalance, session: session, log: log, orders: map[string]int{},
		sides: map[string]map[signals.Side]bool{}, busy: map[string]bool{},
		selling: map[string]money.Money{}, buying: map[string]money.Money{}}
	if r.limits, err = limits.StrategiesInForce(ctx, q, p.cfg.Strategy); err != nil {
		return nil, false, err
	}
	made, err := orders.ForDate(ctx, q, session)
	if err != nil {
		return nil, false, err
	}
	keys := map[string]bool{}
	for _, o := range made {
		keys[o.Key] = true
		switch o.State {
		case orders.Declined, orders.Blocked, orders.Cancelled, orders.Rejected, orders.Expired:
			// It trades nothing more, but the rebalance does not ask for
			// the same stock twice for one session.
			r.busy[stopKey(o.Strategy, o.Symbol)] = r.busy[stopKey(o.Strategy, o.Symbol)] || !o.Protective()
			continue
		}
		r.count(o.Strategy, o.Symbol, o.Kind, o.Quantity, o.Price)
	}
	for _, pl := range from {
		o := pl.order
		if keys[o.Key()] {
			continue
		}
		had := r.buying[o.Strategy]
		r.count(o.Strategy, o.Symbol, o.Kind, o.Quantity, o.Price)
		if o.Kind.Side() == signals.SideBuy && r.buying[o.Strategy].Cmp(in.books.CashOf(o.Strategy)) > 0 {
			// The risk check refuses a buy the cash does not cover, so it
			// keeps none from the top-ups.
			r.buying[o.Strategy] = had
		}
	}
	if err := r.readSent(ctx, q); err != nil {
		return nil, false, err
	}
	for _, b := range r.st.Books {
		if len(b.Sells) > 0 {
			if err := r.sell(b); err != nil {
				return nil, false, err
			}
		}
		if b.TopUp.Cmp(rebalance.Smallest) >= 0 && !d.CatchUp {
			if err := r.topUp(ctx, b); err != nil {
				return nil, false, err
			}
		}
	}
	return r.plans, r.left, nil
}

// readSent takes into account the orders of earlier sessions that were sent
// and have no final result. One may have filled since the books were read, so
// asking for its stock again could trade the same shares twice. A protective
// stop is left out: one rests on most holdings until the day's last
// reconciliation, and the risk check at the send sees what it sold.
func (r *rebalancer) readSent(ctx context.Context, q orders.Querier) error {
	sent, err := orders.InState(ctx, q, orders.Submitted, orders.Accepted, orders.PartiallyFilled, orders.Unknown)
	if err != nil {
		return err
	}
	for _, o := range sent {
		if o.Protective() || !clock.DateOf(o.Date).Before(clock.DateOf(r.session)) {
			continue
		}
		left := o.Quantity
		fills, err := orders.Fills(ctx, q, o.ID)
		if err != nil {
			return err
		}
		for _, f := range fills {
			if left, err = left.Sub(f.Quantity); err != nil {
				return err
			}
		}
		r.busy[stopKey(o.Strategy, o.Symbol)] = true
		r.money(o.Strategy, o.Symbol, o.Side, left, o.Price)
	}
	return nil
}

// count takes an order for the session into account. A protective sell is not
// one of the strategy's daily orders.
func (r *rebalancer) count(strategy, symbol string, kind signals.Kind, q money.Quantity, price *money.Price) {
	if kind != signals.KindStopSell {
		r.orders[strategy]++
	}
	r.busy[stopKey(strategy, symbol)] = true
	if r.sides[symbol] == nil {
		r.sides[symbol] = map[signals.Side]bool{}
	}
	r.sides[symbol][kind.Side()] = true
	r.money(strategy, symbol, kind.Side(), q, price)
}

// money adds what an open order brings in or may spend.
func (r *rebalancer) money(strategy, symbol string, side signals.Side, q money.Quantity, price *money.Price) {
	at := r.in.closes[symbol]
	if price != nil {
		at = *price
	}
	if side == signals.SideSell {
		r.selling[strategy] = r.selling[strategy].Add(at.Mul(q))
	} else {
		r.buying[strategy] = r.buying[strategy].Add(at.Mul(q))
	}
}

// room reports whether the strategy may have another order in the session,
// and why not.
func (r *rebalancer) room(strategy, symbol string, side signals.Side) (bool, string) {
	other := signals.SideBuy
	if side == signals.SideBuy {
		other = signals.SideSell
	}
	switch {
	case r.busy[stopKey(strategy, symbol)]:
		return false, "it already has an order, for the session or sent earlier with no final result yet"
	case r.sides[symbol][other]:
		return false, "another order trades it the other way in the same session"
	case r.orders[strategy] >= r.limits[strategy].MaxOrdersPerDay:
		return false, fmt.Sprintf("%s has no more orders left for the session", strategy)
	}
	return true, ""
}

func (r *rebalancer) wait(b rebalance.Book, symbol, why string) {
	r.left = true
	r.log.Info("rebalance order waits for a later run", "strategy", b.Strategy, "symbol", symbol, "reason", why)
}

// sell plans b's sells: the shares you agreed to, and no more than brings in
// what the strategy has still to give.
func (r *rebalancer) sell(b rebalance.Book) error {
	need := b.Left().Sub(r.selling[b.Strategy])
	r.left = r.left || r.selling[b.Strategy].IsPositive()
	for _, s := range b.Sells {
		if need.Cmp(rebalance.Smallest) < 0 {
			return nil
		}
		held, _ := r.in.books.Find(b.Strategy, s.Symbol)
		if held.Quantity.IsZero() {
			continue
		}
		if ok, why := r.room(b.Strategy, s.Symbol, signals.SideSell); !ok {
			r.wait(b, s.Symbol, why)
			continue
		}
		closePrice, ok := r.in.closes[s.Symbol]
		if !ok {
			r.wait(b, s.Symbol, "the stock has no checked close tonight")
			continue
		}
		q := s.Shares
		if q.Cmp(held.Quantity) > 0 {
			q = held.Quantity
		}
		q, err := r.within(b.Strategy, s.Symbol, q, need, closePrice)
		if err != nil {
			return err
		}
		value := closePrice.Mul(q)
		if value.Cmp(rebalance.Smallest) < 0 {
			continue
		}
		pl := r.plan(b.Strategy, s.Symbol, signals.KindTrim, q)
		pl.order.Reason = fmt.Sprintf("%ssells part of this holding to move money to your other strategies; %s of %s shares, %s of the %s still to move",
			RebalanceReason, q, held.Quantity, value.RoundCents(), b.Left())
		pl.risk.Kind = risk.Sell
		r.add(pl, nil)
		r.left = true
		need = need.Sub(value)
	}
	return nil
}

// within cuts q to what budget and the strategy's largest order allow at
// price.
func (r *rebalancer) within(strategy, symbol string, q money.Quantity, budget money.Money, price money.Price) (money.Quantity, error) {
	if most := r.limits[strategy].MaxOrderValue; most.Cmp(budget) < 0 {
		budget = most
	}
	most, err := r.p.policyFor(symbol).SharesFor(budget, price)
	if err != nil {
		return money.Quantity{}, err
	}
	if most.Cmp(q) < 0 {
		q = most
	}
	return q, nil
}

func (r *rebalancer) plan(strategy, symbol string, kind signals.Kind, q money.Quantity) plan {
	return plan{rebalance: r.st.ID,
		order: orders.New{Strategy: strategy, Symbol: symbol, Date: r.session, Kind: kind, Quantity: q,
			StrategyHash: r.p.cfg.Strategy.Hash, Rebalance: r.st.ID},
		risk: risk.Order{Strategy: strategy, Symbol: symbol, Session: r.session, Quantity: q}}
}

func (r *rebalancer) add(pl plan, price *money.Price) {
	r.plans = append(r.plans, pl)
	r.count(pl.order.Strategy, pl.order.Symbol, pl.order.Kind, pl.order.Quantity, price)
}

// closeEnough is how far below its size a stock already topped up may stay, as
// a share of that size.
var closeEnough = decimal.RequireFromString("0.02")

// gap is a holding worth less than its sizing rule would buy now.
type gap struct {
	symbol       string
	held, target money.Quantity
	close, limit money.Price
	// short is the shares it is under target, worth shortBy at limit.
	short   money.Quantity
	shortBy money.Money
}

// topUp plans buys that take b's holdings up to the size its sizing rule gives
// them in the book it now has, the furthest below first. Together they spend
// no more than the rebalance brought in. A top-up cut short, by a partial fill
// or the strategy's largest order, carries on at the next run; a stock already
// bought is done once it is within closeEnough of its size, so a price that
// moves a little makes no more orders.
func (r *rebalancer) topUp(ctx context.Context, b rebalance.Book) error {
	set := r.p.defs[b.Strategy].set
	if set.Sizing == nil {
		return nil
	}
	if why := r.in.paused[b.Strategy]; why != "" {
		r.wait(b, "", "the strategy is paused, so it buys nothing")
		return nil
	}
	capital, unvalued := r.in.bookValue(b.Strategy)
	if unvalued != "" {
		r.wait(b, "", unvalued)
		return nil
	}
	var gaps []gap
	for _, h := range r.in.books.Holdings(b.Strategy) {
		if !slices.Contains(r.in.lists[b.Strategy], h.Symbol) {
			continue
		}
		g, err := r.gapOf(ctx, set, h.Symbol, h.Quantity, capital)
		if err != nil {
			return err
		}
		near := money.FromDecimal(g.limit.Mul(g.target).Decimal().Mul(closeEnough))
		if slices.Contains(b.ToppedUp, h.Symbol) && g.shortBy.Cmp(near) < 0 {
			continue
		}
		if g.shortBy.Cmp(rebalance.Smallest) >= 0 {
			gaps = append(gaps, g)
		}
	}
	slices.SortStableFunc(gaps, func(x, y gap) int { return y.shortBy.Cmp(x.shortBy) })
	// What top-ups already made may still spend is not spent twice, and the
	// rebalance waits for how they end.
	r.left = r.left || b.Ordered.IsPositive()
	budget := b.TopUp.Sub(b.Ordered)
	if free := r.in.books.CashOf(b.Strategy).Sub(r.buying[b.Strategy]); free.Cmp(budget) < 0 {
		budget = free
	}
	for _, g := range gaps {
		if ok, why := r.room(b.Strategy, g.symbol, signals.SideBuy); !ok {
			r.wait(b, g.symbol, why)
			continue
		}
		if !budget.IsPositive() {
			if r.buying[b.Strategy].IsPositive() {
				r.wait(b, g.symbol, "other buys may spend the cash")
			}
			return nil
		}
		q, err := r.within(b.Strategy, g.symbol, g.short, budget, g.limit)
		if err != nil {
			return err
		}
		value := g.limit.Mul(q)
		if value.Cmp(rebalance.Smallest) < 0 {
			continue
		}
		limit := g.limit
		pl := r.plan(b.Strategy, g.symbol, signals.KindAdd, q)
		pl.order.Price = &limit
		pl.order.Reason = fmt.Sprintf("%sbuys more of this holding with money from your other strategies; %s shares on top of %s, toward the %s its sizing rule gives it now; limit %s is the close of %s plus %s",
			RebalanceReason, q, g.held, g.target, limit, g.close, percent(r.p.margin))
		pl.risk.Kind, pl.risk.Price = risk.Buy, limit
		r.add(pl, &limit)
		r.left = true
		budget = budget.Sub(value)
	}
	return nil
}

// gapOf measures how far a holding is below the size its sizing rule gives it.
func (r *rebalancer) gapOf(ctx context.Context, set rules.Set, symbol string, held money.Quantity, capital money.Money) (gap, error) {
	g := gap{symbol: symbol, held: held, close: r.in.closes[symbol]}
	var err error
	if g.limit, err = money.RoundPrice(g.close.Decimal().Mul(decimal.NewFromInt(1).Add(r.p.margin))); err != nil {
		return g, err
	}
	bars, err := r.p.bars(ctx, symbol, r.in, g.close)
	if err != nil {
		return g, err
	}
	stop, err := set.InitialStop(rules.Input{Symbol: symbol, Bars: bars}, g.limit)
	if err != nil {
		return g, err
	}
	size, err := set.Sizing.Size(rules.SizeInput{Symbol: symbol, Price: g.limit, Stop: stop, Capital: capital,
		Policy: r.p.policyFor(symbol)})
	if errors.Is(err, rules.ErrNoStop) {
		return g, nil
	}
	if err != nil {
		return g, err
	}
	g.target = size.Quantity
	if g.target.Cmp(held) <= 0 {
		return g, nil
	}
	if g.short, err = g.target.Sub(held); err != nil {
		return g, err
	}
	g.shortBy = g.limit.Mul(g.short)
	return g, nil
}
