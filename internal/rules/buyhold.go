package rules

import (
	"fmt"
	"time"

	"github.com/alexherrero/sherwood/internal/config"
)

// BuyAndHold holds every stock on its strategy's list. It buys each listed
// stock the strategy does not hold, never adds or trims, and sells a
// holding only when the stock has left the list; the strategy's stop rules
// still sell on a stop. After any sell it waits RebuyAfterDays trading days
// before buying the stock again, so a stop is not undone the next day.
//
// It is a level, not an event: a stock on the list and not held gets a buy
// every day until it is bought, so a declined buy is offered again the next
// trading day. Taking the stock off the list stops the offers.
type BuyAndHold struct {
	RebuyAfterDays int
}

var buyAndHoldSettings = []Setting{
	{Name: "rebuy_after_days", Type: WholeNumber, Min: 1, Max: maxDays, Doc: "trading days to wait after selling a stock before buying it again"},
}

func newBuyAndHold(v *values) Rule { return BuyAndHold{RebuyAfterDays: v.whole["rebuy_after_days"]} }

// Type returns "buy_and_hold".
func (BuyAndHold) Type() string { return config.RuleBuyAndHold }

// Kind returns KindSignal.
func (BuyAndHold) Kind() Kind { return KindSignal }

// Decide buys a listed stock not held, sells a holding off the list, and
// otherwise holds.
func (r BuyAndHold) Decide(in Input) (Decision, error) {
	if err := checkBars(in); err != nil {
		return Decision{}, err
	}
	switch {
	case in.Unlisted && in.Holding != nil:
		return Decision{Symbol: in.Symbol, Outcome: Sell, Reason: "no longer on the strategy's list"}, nil
	case in.Unlisted:
		return noChange(in, "not on the strategy's list"), nil
	case in.Holding != nil:
		return noChange(in, "held, and on the strategy's list"), nil
	case len(in.Bars) == 0:
		return tooFew(in, 1), nil
	}
	if !in.LastSold.IsZero() {
		sold := dayKey(in.LastSold)
		since := 0
		for _, b := range in.Bars {
			if dayKey(b.Date) > sold {
				since++
			}
		}
		if since < r.RebuyAfterDays {
			return noChange(in, fmt.Sprintf("sold on %s; waits %d trading days to buy again, and %d have passed",
				in.LastSold.Format(time.DateOnly), r.RebuyAfterDays, since)), nil
		}
	}
	return Decision{Symbol: in.Symbol, Outcome: Buy, Reason: "on the strategy's list and not held"}, nil
}
