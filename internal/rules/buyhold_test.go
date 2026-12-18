package rules

import (
	"strings"
	"testing"

	"github.com/alexherrero/sherwood/internal/config"
)

func TestBuyAndHold(t *testing.T) {
	r := mustParse(t, config.RuleBuyAndHold, "rebuy_after_days", "3").(BuyAndHold)
	bars := closes("10.00", "10.10", "10.20", "10.30", "10.40")
	cases := []struct {
		name string
		in   Input
		want want
	}{
		{"listed, not held: buy", Input{Symbol: "AAAA", Bars: bars},
			want{Buy, "on the strategy's list and not held", ""}},
		{"listed, held: hold", Input{Symbol: "AAAA", Bars: bars, Holding: held("10.00")},
			want{NoChange, "held, and on the strategy's list", ""}},
		{"off the list, held: sell", Input{Symbol: "AAAA", Bars: bars, Holding: held("10.00"), Unlisted: true},
			want{Sell, "no longer on the strategy's list", ""}},
		{"off the list, not held: nothing", Input{Symbol: "AAAA", Bars: bars, Unlisted: true},
			want{NoChange, "not on the strategy's list", ""}},
		{"sold two days ago: waits", Input{Symbol: "AAAA", Bars: bars, LastSold: day(2)},
			want{NoChange, "sold on 2026-01-07; waits 3 trading days to buy again, and 2 have passed", ""}},
		{"sold three days ago: buys again", Input{Symbol: "AAAA", Bars: bars, LastSold: day(1)},
			want{Buy, "on the strategy's list and not held", ""}},
		{"no bars: nothing", Input{Symbol: "AAAA"},
			want{NoChange, "needs 1 day of prices and has 0", ""}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			d, err := r.Decide(c.in)
			if err != nil {
				t.Fatal(err)
			}
			check(t, d, "AAAA", c.want)
		})
	}
}

// TestBuyAndHoldNeverAddsOrTrims checks a held, listed stock gets no change
// however its price moves.
func TestBuyAndHoldNeverAddsOrTrims(t *testing.T) {
	r := mustParse(t, config.RuleBuyAndHold, "rebuy_after_days", "1").(BuyAndHold)
	for _, bars := range [][]Bar{closes("10.00", "20.00"), closes("10.00", "1.00")} {
		d, err := r.Decide(Input{Symbol: "AAAA", Bars: bars, Holding: held("10.00")})
		if err != nil {
			t.Fatal(err)
		}
		if d.Outcome != NoChange {
			t.Errorf("outcome = %s", d.Outcome)
		}
	}
}

func TestBuyAndHoldValidation(t *testing.T) {
	strategyOf := func(watch bool, rules ...config.Rule) *config.Strategy {
		return &config.Strategy{Strategies: []config.StrategyDef{{Name: "hold", Stocks: []string{"AAAA", "BBBB"},
			IncludeWatchlist: watch, Rules: rules}}}
	}
	bh := config.Rule{Type: config.RuleBuyAndHold, Settings: settings("rebuy_after_days", "20")}
	stop := config.Rule{Type: config.RuleTrailingStop, Settings: settings("distance", "0.30")}
	filter := config.Rule{Type: config.RuleMinDividendYield, Settings: settings("min", "0.02")}
	breakout := config.Rule{Type: config.RuleBreakout, Settings: settings("days", "20", "exit_days", "10")}
	if err := Validate(strategyOf(false, bh, filter, stop)); err != nil {
		t.Errorf("buy_and_hold with a filter and a stop: %v", err)
	}
	err := Validate(strategyOf(false, bh, breakout, stop))
	if err == nil || !strings.Contains(err.Error(), "cannot sit beside other signal or ranking rules (rules[1] (breakout))") {
		t.Errorf("beside breakout: %v", err)
	}
	err = Validate(strategyOf(true, bh, stop))
	if err == nil || !strings.Contains(err.Error(), "cannot set include_watchlist") {
		t.Errorf("with the watchlist: %v", err)
	}
}
