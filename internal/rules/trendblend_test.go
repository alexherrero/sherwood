package rules

import (
	"errors"
	"math"
	"math/rand"
	"strconv"
	"strings"
	"testing"

	"github.com/shopspring/decimal"

	"github.com/alexherrero/sherwood/internal/config"
	"github.com/alexherrero/sherwood/internal/money"
)

// steady is n closes that all move by step cents a day, ending at 100.00.
func steady(n, step int) []string {
	out := make([]string, n)
	for i := range out {
		c := 10000 - step*(n-1-i)
		out[i] = decimal.New(int64(c), -2).StringFixed(2)
	}
	return out
}

func blend(t *testing.T) TrendBlend {
	t.Helper()
	return mustParse(t, config.RuleTrendBlend, "max_share", "0.50", "volatility", "0.40", "step", "0.05").(TrendBlend)
}

// holdingOf is a holding of qty shares.
func holdingOf(qty string) *Holding {
	h := held("90.00")
	h.Quantity = money.MustParseQuantity(qty)
	return h
}

func TestTrendBlendHoldsTheShareItsTrendsAskFor(t *testing.T) {
	const up = "24 of its 24 trend checks point up and its price swings are 1.6% a year, so it aims to hold 50% of the strategy's money"
	const down = "0 of its 24 trend checks point up and its price swings are 1.6% a year, so it aims to hold 0% of the strategy's money"
	thousand := money.MustParseMoney("1000.00")
	rising, falling := closes(steady(blendNeed, 10)...), closes(steady(blendNeed, -10)...)
	for name, c := range map[string]struct {
		in   Input
		want want
	}{
		"too little history": {Input{Bars: rising[1:], Capital: thousand}, want{NoChange, "needs 251 days of prices and has 250", "none"}},
		"no book value":      {Input{Bars: rising}, want{NoChange, "the strategy's book has no value to size against", "none"}},
		"buys":               {Input{Bars: rising, Capital: thousand}, want{Buy, up + " and holds 0%", "none"}},
		"adds":               {Input{Bars: rising, Capital: thousand, Holding: holdingOf("4.4")}, want{Add, up + " and holds 44%", "none"}},
		"holds, exactly a step under": {Input{Bars: rising, Capital: thousand, Holding: holdingOf("4.5")},
			want{NoChange, up + " and holds 45%, within the 5% it leaves alone", "none"}},
		"holds, exactly a step over": {Input{Bars: rising, Capital: thousand, Holding: holdingOf("5.5")},
			want{NoChange, up + " and holds 55%, within the 5% it leaves alone", "none"}},
		"trims":                         {Input{Bars: rising, Capital: thousand, Holding: holdingOf("5.6")}, want{Trim, up + " and holds 56%", "none"}},
		"sells, however little is left": {Input{Bars: falling, Capital: thousand, Holding: holdingOf("0.01")}, want{Sell, down, "none"}},
		"sells without a book value":    {Input{Bars: falling, Holding: holdingOf("4")}, want{Sell, down, "none"}},
		"sells what left the list":      {Input{Bars: rising[:1], Holding: holdingOf("4"), Unlisted: true}, want{Sell, "no longer on the strategy's list", "none"}},
		"stays out":                     {Input{Bars: falling, Capital: thousand}, want{NoChange, down + " and holds 0%, within the 5% it leaves alone", "none"}},
	} {
		t.Run(name, func(t *testing.T) {
			c.in.Symbol = "AAA"
			d, err := blend(t).Decide(c.in)
			if err != nil {
				t.Fatal(err)
			}
			check(t, d, "AAA", c.want)
		})
	}
}

func TestTrendBlendOrdersOnlyTheGap(t *testing.T) {
	bars := closes(steady(blendNeed, 10)...)
	for name, c := range map[string]struct {
		held   *Holding
		price  string
		policy money.QuantityPolicy
		want   string
	}{
		"a buy at its limit": {nil, "101.00", money.PolicyFor(true), "4.950495"}, // 500 / 101
		"an add":             {holdingOf("2"), "101.00", money.PolicyFor(true), "2.970297"},
		"whole shares":       {nil, "101.00", money.PolicyFor(false), "4"},
		"a trim":             {holdingOf("8"), "100.00", money.PolicyFor(true), "3"},
	} {
		t.Run(name, func(t *testing.T) {
			s, err := blend(t).Order(Input{Symbol: "AAA", Bars: bars, Capital: money.MustParseMoney("1000.00"), Holding: c.held},
				price(c.price), c.policy)
			if err != nil {
				t.Fatal(err)
			}
			if s.Quantity.String() != c.want {
				t.Errorf("%s shares, want %s (%s)", s.Quantity, c.want, s.Reason)
			}
		})
	}
	_, err := blend(t).Order(Input{Symbol: "AAA", Bars: bars, Capital: money.MustParseMoney("1000.00"), Holding: holdingOf("5")},
		price("100.00"), money.PolicyFor(true))
	if !errors.Is(err, errNoOrder) {
		t.Errorf("an order for a holding at its target: %v", err)
	}
}

// The rule against a plain rewrite of its description, on made-up prices.
func TestTrendBlendMatchesItsDescription(t *testing.T) {
	rng := rand.New(rand.NewSource(1)) //nolint:gosec // made-up prices
	r := blend(t)
	outcomes := map[Outcome]int{}
	for range 100 {
		n := blendNeed + rng.Intn(20)
		cs := make([]string, n)
		p, drift, swing := 100.0, (rng.Float64()-.5)*.01, .005+rng.Float64()*.05
		for i := range cs {
			p = math.Max(1, p*(1+drift+swing*rng.NormFloat64()))
			cs[i] = strconv.FormatFloat(p, 'f', 2, 64)
		}
		c := make([]float64, n)
		for i := range cs {
			c[i], _ = strconv.ParseFloat(cs[i], 64)
		}
		up := 0
		for _, days := range []int{10, 20, 40, 60, 90, 120, 180, 250} {
			w := c[n-1-days:]
			lo, hi, sum := w[0], w[0], 0.0
			for i, x := range w {
				lo, hi = math.Min(lo, x), math.Max(hi, x)
				if i > 0 {
					sum += x
				}
			}
			for _, yes := range []bool{c[n-1] > w[0], c[n-1] > sum/float64(days)+1e-9, c[n-1] > (lo+hi)/2+1e-9} {
				if yes {
					up++
				}
			}
		}
		sq := 0.0
		for i := n - 30; i < n; i++ {
			move := c[i]/c[i-1] - 1
			sq += move * move
		}
		part := float64(up) / 24 * math.Min(1, .40/math.Sqrt(sq/30*252))
		target := part * .5
		if part < .02 {
			target = 0
		}
		qty := rng.Float64() * 600 / c[n-1]
		in := Input{Symbol: "AAA", Bars: closes(cs...), Capital: money.MustParseMoney("1000.00"),
			Holding: holdingOf(strconv.FormatFloat(qty, 'f', 4, 64))}
		got := r.target(in.Bars)
		if share, _ := got.share.Float64(); got.up != up || math.Abs(share-target) > 1e-6 {
			t.Fatalf("up %d, share %s; want %d, %f", got.up, got.share, up, target)
		}
		d, err := r.Decide(in)
		if err != nil {
			t.Fatal(err)
		}
		outcomes[d.Outcome]++
		gap := target - qty*c[n-1]/1000
		want := NoChange
		switch {
		case target == 0:
			want = Sell
		case gap > .05:
			want = Add
		case gap < -.05:
			want = Trim
		}
		if d.Outcome != want {
			t.Fatalf("%s, want %s: %s", d.Outcome, want, d.Reason)
		}
	}
	for _, o := range []Outcome{NoChange, Add, Trim, Sell} {
		if outcomes[o] == 0 {
			t.Errorf("the prices never gave %s", o)
		}
	}
}

func TestTrendBlendMustStandAlone(t *testing.T) {
	const rule = "      - type: trend_blend\n        settings: {max_share: 0.50, volatility: 0.40, step: 0.05}\n"
	for name, c := range map[string]struct{ body, want string }{
		"alone over one stock": {"    stocks: [AAA]\n    rules:\n" + rule, ""},
		"beside a stop": {"    stocks: [AAA]\n    rules:\n" + rule + "      - type: fixed_stop\n        settings: {distance: 0.10}\n",
			"must be its strategy's only rule"},
		"over two stocks":  {"    stocks: [AAA, BBB]\n    rules:\n" + rule, "must list exactly one"},
		"on the watchlist": {"    stocks: [AAA]\n    include_watchlist: true\n    rules:\n" + rule, "cannot set include_watchlist"},
		"at set times":     {"    stocks: [AAA]\n    runs: [\"10:00\"]\n    rules:\n" + rule, "cannot hold a coin or set runs"},
		"a step too large": {"    stocks: [AAA]\n    rules:\n" + strings.Replace(rule, "step: 0.05", "step: 0.50", 1), "must be less than max_share"},
	} {
		t.Run(name, func(t *testing.T) {
			s, err := config.ParseStrategy([]byte(`version: 1
limits: {max_stock_share: 0.60, max_order_value: "900.00", max_orders_per_day: 5, daily_loss_limit: "100.00", max_loss_from_peak: 0.20,
  max_limit_distance: 0.05, buy_limit_margin: 0.01, fractional_shares: true, price_cross_check_tolerance: 0.02, min_paper_weeks: 4}
watchlist: []
strategies:
  - name: test-blend
    capital: "1000.00"
    limits: {max_holdings: 1}
` + c.body))
			if err != nil {
				t.Fatal(err)
			}
			err = Validate(s)
			if c.want == "" && err != nil || c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)) {
				t.Errorf("Validate gave %v, want %q", err, c.want)
			}
		})
	}
}
