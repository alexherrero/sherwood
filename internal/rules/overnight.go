package rules

import (
	"fmt"

	"github.com/alexherrero/sherwood/internal/clock"
	"github.com/alexherrero/sherwood/internal/config"
)

var overnightHoldSettings = []Setting{
	{Name: "buy_at", Type: TimeOfDay, Doc: "the run, US Eastern, at which a stock not held is bought, such as \"15:55\" near the US close"},
	{Name: "sell_at", Type: TimeOfDay, Doc: "the run, US Eastern, at which a holding is sold, such as \"09:25\" before the next US open"},
}

// OvernightHold holds a stock, most often a coin, between two of its
// strategy's runs: it buys at the run at BuyAt when the stock is not held,
// and sells at the run at SellAt when it is. At any other time, and at a
// run that is not a scheduled run (the after-close run, a back-test on
// daily closes), it gives no change. Both times must be among the
// strategy's runs.
type OvernightHold struct {
	BuyAt, SellAt clock.TimeOfDay
}

func newOvernightHold(v *values) Rule {
	r := OvernightHold{BuyAt: v.times["buy_at"], SellAt: v.times["sell_at"]}
	if _, ok1 := v.times["buy_at"]; ok1 {
		if _, ok2 := v.times["sell_at"]; ok2 && r.BuyAt == r.SellAt {
			v.addf("buy_at and sell_at are both %s; the rule buys at one run and sells at another", r.BuyAt)
		}
	}
	return r
}

// Type returns "overnight_hold".
func (OvernightHold) Type() string { return config.RuleOvernightHold }

// Kind returns KindSignal.
func (OvernightHold) Kind() Kind { return KindSignal }

// Decide buys at the buy run and sells at the sell run.
func (r OvernightHold) Decide(in Input) (Decision, error) {
	if in.At.IsZero() {
		return noChange(in, "trades only at its strategy's own runs"), nil
	}
	e := in.At.In(clock.Eastern)
	t := clock.At(e.Hour(), e.Minute())
	switch {
	case t == r.BuyAt && in.Holding == nil:
		return Decision{Symbol: in.Symbol, Outcome: Buy,
			Reason: fmt.Sprintf("the run at %s ET buys, to hold until the run at %s ET", r.BuyAt, r.SellAt)}, nil
	case t == r.SellAt && in.Holding != nil:
		return Decision{Symbol: in.Symbol, Outcome: Sell,
			Reason: fmt.Sprintf("the run at %s ET sells what the run at %s ET bought", r.SellAt, r.BuyAt)}, nil
	case t == r.BuyAt:
		return noChange(in, fmt.Sprintf("already held at the %s ET buy run", r.BuyAt)), nil
	case t == r.SellAt:
		return noChange(in, fmt.Sprintf("not held at the %s ET sell run", r.SellAt)), nil
	}
	return noChange(in, fmt.Sprintf("buys at %s ET and sells at %s ET; this run is at %s ET", r.BuyAt, r.SellAt, t)), nil
}
