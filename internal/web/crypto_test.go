package web

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/alexherrero/sherwood/internal/config"
	"github.com/alexherrero/sherwood/internal/store"
)

// Every strategy, coin quantity and price here is made up.

// coinStrategy is the example strategy file with a third strategy trading
// Bitcoin on its own runs, on paper.
func coinStrategy(t *testing.T) *config.Strategy {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "strategy.example.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	b = append(b, `
  - name: test-coin
    capital: "300.00"
    stocks: [CRYPTO:BTC]
    limits:
      max_holdings: 1
    runs: ["09:20", "09:25", "09:30", "15:50", "15:55", "16:00"]
    days: every_day
    paper_only: true
    rules:
      - type: overnight_hold
        settings: {buy_at: "15:50", sell_at: "09:20"}
      - type: size_fixed_amount
        settings: {amount: "100.00"}
`...)
	s, err := config.ParseStrategy(b)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// recordCoinClose stores a coin's daily close from both sources and its
// agreed check, as the crypto-close job does.
func (f *fixture) recordCoinClose(utcDate, symbol, close string) {
	f.t.Helper()
	now := store.FormatTime(at(f.t, startOfTest))
	for _, src := range []string{"primary", "check"} {
		if _, err := f.store.Writer().Exec(`INSERT INTO price_bars (symbol, trading_date, source, open, high, low, close, volume, fetched_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, 1000, ?)`, symbol, utcDate, src, close, close, close, close, now); err != nil {
			f.t.Fatal(err)
		}
	}
	if _, err := f.store.Writer().Exec(`INSERT INTO crypto_checks (utc_date, symbol, primary_source, check_source, tolerance, held, outcome, halt, checked_at)
		VALUES (?, ?, 'primary', 'check', '0.01', 1, 'agreed', 0, ?)`, utcDate, symbol, now); err != nil {
		f.t.Fatal(err)
	}
}

// A coin shows in Portfolio, on its own Stock Detail page with its chart,
// and its strategy on Strategies, each tagged Crypto.
func TestACoinIsShownTaggedCrypto(t *testing.T) {
	f := newFixtureWith(t, config.ModePaper, func(_ *fixture, cfg *Config) { cfg.Strategy = coinStrategy(t) })
	f.recordHoldings("2026-11-16T14:00:00Z", "90.00", holding(t, "CRYPTO:BTC", "0.00234567", "50000.00"))
	// Weekend closes too: a coin trades every day.
	for _, d := range []struct{ date, close string }{
		{"2026-11-13", "50000.00"}, {"2026-11-14", "51000.00"}, {"2026-11-15", "52000.00"},
	} {
		f.recordCoinClose(d.date, "CRYPTO:BTC", d.close)
	}
	tag := `<span class="tag tag--class">Crypto</span>`

	wantIn(t, f.page("/portfolio"), "CRYPTO:BTC "+tag, `<span class="row-meta">0.00234567 sh · $50,000.00</span>`)

	body := f.page("/stock/CRYPTO:BTC")
	wantIn(t, body, "<h1>CRYPTO:BTC "+tag+"</h1>", `<span id="stock-close">$52,000.00</span>`, "Close of Sun 15 Nov 2026",
		`<a href="/stock/CRYPTO:BTC?range=1w">1W</a>`)
	if got := chartPoints(t, body); got != 3 {
		t.Errorf("the chart has %d points, want the 3 daily closes", got)
	}

	wantIn(t, f.page(strategiesPath), `id="strategy-test-coin">test-coin `+tag)
	wantNotIn(t, f.page(strategiesPath), `id="strategy-example-trend">example-trend `+tag)
	wantIn(t, f.page(strategiesPath+"/test-coin"), "<h1>test-coin "+tag)

	// A coin no strategy trades has no page.
	if w := f.do(req{method: "GET", path: "/stock/CRYPTO:ETH"}); w.Code != 404 {
		t.Errorf("GET /stock/CRYPTO:ETH = %d, want 404", w.Code)
	}
}
