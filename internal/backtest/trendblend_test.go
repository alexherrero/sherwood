package backtest

import (
	"testing"

	"github.com/shopspring/decimal"

	"github.com/alexherrero/sherwood/internal/prices"
)

const blendStrategy = `  - name: test-blend
    capital: "1000.00"
    stocks: [AAA]
    rules:
      - type: trend_blend
        settings: {max_share: 0.50, volatility: 0.40, step: 0.05}
`

// climb is n days of a made-up stock that gains ten cents a day to 100.00.
func climb(n int) [][4]string {
	rows := make([][4]string, n)
	for i := range rows {
		c := decimal.New(int64(10000-10*(n-1-i)), -2).StringFixed(2)
		rows[i] = [4]string{c, c, c, c}
	}
	return rows
}

func flat(p string) [4]string { return [4]string{p, p, p, p} }

// A buy that opens over its limit is made again the next day, and a trim sells
// only down to the target, both worked out from the strategy's value that day.
func TestTrendBlendTriesAMissedBuyAgainAndTradesOnlyTheGap(t *testing.T) {
	s := strategyFile(t, 1, blendStrategy)
	s.Limits.FractionalShares = true
	rows := append(climb(251),
		flat("102.00"), // 251: opens above the 101.00 limit: the buy is missed
		flat("102.50"), // 252: under the new limit of 103.02, which 500.00 divides into
		flat("120.00"), // 253: 53.7% of the book, against a target of 40.1% after such a day
		flat("150.00"), // 254: 44.2%, against 22.7%
		flat("149.00"), // 255: 22.7%, at its target
	)
	r := run(t, Config{Strategy: s, Bars: map[string][]prices.Bar{"AAA": bars(t, "AAA", rows...)}})
	wantTrades(t, r, date(dateN(252))+" buy AAA 4.853426 at 102.50", date(dateN(254))+" sell AAA 1.227166 at 150.00",
		date(dateN(255))+" sell AAA 1.760866 at 149.00")
	if r.Unfilled != 1 {
		t.Errorf("%d buys unfilled, want 1", r.Unfilled)
	}
}
