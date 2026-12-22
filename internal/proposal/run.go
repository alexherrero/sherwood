package proposal

import (
	"context"
	"errors"
	"time"

	"github.com/alexherrero/sherwood/internal/clock"
	"github.com/alexherrero/sherwood/internal/coins"
	"github.com/alexherrero/sherwood/internal/holdings"
	"github.com/alexherrero/sherwood/internal/money"
	"github.com/alexherrero/sherwood/internal/prices"
	"github.com/alexherrero/sherwood/internal/signals"
)

// Run is one scheduled run's proposal.
type Run struct {
	// Strategy names the strategy that ran.
	Strategy string
	// Date is the run's trading date and At the instant it was due.
	Date time.Time
	At   time.Time
	// SendAt is the strategy's next run, when the orders go out.
	SendAt time.Time
	// Plan is the run's rules outcome (signals.EvaluateRun).
	Plan *signals.Plan
	// Prices is the run's cross-checked prices; the agreed ones stand in
	// for the last close.
	Prices *prices.RunPrices
	// Holdings and Cash are what the rules ran with.
	Holdings holdings.Set
	Cash     *holdings.Cash
}

// ProposeRun turns a scheduled run's signals into orders sent at the
// strategy's next run: a buy or add is a limit buy within the buy limit
// margin above the run's checked price, a trim or exit a limit sell the same
// margin below it, and a protective sell a stop. Each order's key names the
// run that made it, so the run tried again finds its orders and leaves them
// as they are.
func (p *Proposer) ProposeRun(ctx context.Context, r Run) (Result, error) {
	if r.Plan == nil || r.Prices == nil || r.At.IsZero() || !r.SendAt.After(r.At) {
		return Result{}, errors.New("proposal: a run needs its plan, its prices, and a send time after it")
	}
	date := clock.DateOf(r.Date)
	market := clock.Stocks
	if d, ok := p.defs[r.Strategy]; ok {
		market = d.market
	}
	sessionDate := clock.MustHours(market).TradingDateOf(r.SendAt)
	res := Result{Session: sessionDate}
	log := p.cfg.Logger.With("trading_date", sessionDate.Format(clock.DateLayout))
	if len(r.Plan.Signals) == 0 {
		log.Info("no orders proposed", "strategy", r.Strategy, "reason", "the run at "+r.At.In(clock.Eastern).Format("15:04")+" ET made no signals")
		return res, nil
	}
	in := &inputs{date: date, stops: map[string]*money.Price{}, closes: r.Prices.Agreed(),
		held: map[string]money.Quantity{}, primary: r.Prices.PrimarySource,
		run: &runInfo{at: r.At, sendAt: r.SendAt}}
	for _, s := range r.Plan.Signals {
		if s.Strategy == r.Strategy {
			in.signals = append(in.signals, s)
		}
	}
	for _, s := range r.Plan.Suggestions {
		in.stops[stopKey(s.Strategy, s.Symbol)] = s.Stop
	}
	if err := p.readBooks(ctx, in, market, r.Holdings, r.Cash); err != nil {
		return res, err
	}

	now := p.cfg.Clock.Now()
	send := r.SendAt.In(clock.Eastern).Format("2006-01-02 15:04") + " ET"
	var plans []plan
	for _, s := range in.signals {
		pl, why, err := p.plan(ctx, s, in, sessionDate)
		switch {
		case err != nil:
			return res, err
		case why == "" && !now.Before(r.SendAt) && !runProtective(pl):
			// Never an order into a later run's window: a run caught up
			// after its send run has come proposes nothing.
			why = "its send run at " + send + " has already come"
		}
		if why != "" {
			res.Skipped = append(res.Skipped, s.Symbol+" "+string(s.Kind)+": "+why)
			log.Info("no order for a signal", "strategy", s.Strategy, "symbol", s.Symbol, "signal", string(s.Kind), "order_key", s.Key,
				"reason", why)
			continue
		}
		plans = append(plans, pl)
	}
	return p.commit(ctx, log, res, plans, in, sessionDate, now)
}

// runProtective is true of a coin's protective sell, which goes out at the
// run that made it rather than at the next one.
func runProtective(pl plan) bool {
	return pl.order.Kind == signals.KindStopSell && coins.IsSymbol(pl.order.Symbol)
}
