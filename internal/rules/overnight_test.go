package rules

import (
	"strings"
	"testing"
	"time"

	"github.com/alexherrero/sherwood/internal/clock"
	"github.com/alexherrero/sherwood/internal/config"
	"github.com/alexherrero/sherwood/internal/money"
)

func etAt(t *testing.T, s string) time.Time {
	t.Helper()
	d, err := time.ParseInLocation("2006-01-02 15:04", s, clock.Eastern)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// The rule buys at the buy run, sells at the sell run, and does nothing at
// any other time or outside a scheduled run.
func TestOvernightHoldBuysAtTheCloseAndSellsAtTheOpen(t *testing.T) {
	r := mustParse(t, config.RuleOvernightHold, "buy_at", "15:55", "sell_at", "09:25").(SignalRule)
	held := &Holding{Quantity: money.MustParseQuantity("0.001"), Cost: money.MustParsePrice("90000.00")}
	cases := []struct {
		at      string
		holding *Holding
		want    Outcome
		reason  string
	}{
		{"2031-01-06 15:55", nil, Buy, "buys, to hold until the run at 09:25 ET"},
		{"2031-01-07 09:25", held, Sell, "sells what the run at 15:55 ET bought"},
		{"2031-01-06 15:55", held, NoChange, "already held"},
		{"2031-01-07 09:25", nil, NoChange, "not held"},
		{"2031-01-06 16:00", nil, NoChange, "this run is at 16:00 ET"},
		{"", held, NoChange, "only at its strategy's own runs"},
	}
	for _, c := range cases {
		in := Input{Symbol: "CRYPTO:BTC", Holding: c.holding}
		if c.at != "" {
			in.At = etAt(t, c.at)
		}
		d, err := r.Decide(in)
		if err != nil {
			t.Fatal(err)
		}
		if d.Outcome != c.want || !strings.Contains(d.Reason, c.reason) {
			t.Errorf("%q held=%v: %s (%s), want %s (%q)", c.at, c.holding != nil, d.Outcome, d.Reason, c.want, c.reason)
		}
	}
}

func TestOvernightHoldSettings(t *testing.T) {
	for _, kv := range [][]string{
		{"buy_at", "15:55", "sell_at", "15:55"},
		{"buy_at", "3:55pm", "sell_at", "09:25"},
		{"buy_at", "15:55"},
	} {
		if _, err := Parse(config.Rule{Type: config.RuleOvernightHold, Settings: settings(kv...)}); err == nil {
			t.Errorf("%v accepted", kv)
		}
	}
	// Both times must be runs of the strategy.
	s := &config.Strategy{Strategies: []config.StrategyDef{{Name: "night", Stocks: []string{"CRYPTO:BTC"},
		Runs:  []clock.TimeOfDay{clock.At(15, 55), clock.At(16, 0)},
		Rules: []config.Rule{{Type: config.RuleOvernightHold, Settings: settings("buy_at", "15:55", "sell_at", "09:25")}}}}}
	err := Validate(s)
	if err == nil || !strings.Contains(err.Error(), "09:25 is not one of the strategy's runs") {
		t.Errorf("Validate = %v", err)
	}
}
