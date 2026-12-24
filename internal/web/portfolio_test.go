package web

import (
	"strings"
	"testing"

	"github.com/alexherrero/sherwood/internal/config"
	"github.com/alexherrero/sherwood/internal/signals"
)

// Every symbol, amount, reason and note below is made up.

// portfolioFixture holds AAAA (10 at $12.50) and BBBB (4 at $50.00) with
// $500.00 cash, and watches AAAA, CCCC, DDDD and EEEE. Closes: AAAA $14.00
// then $15.00, BBBB $48.00 then $45.00, CCCC $30.00 then $31.50; DDDD has
// none and EEEE's only close disagreed.
func portfolioFixture(t *testing.T) *fixture {
	t.Helper()
	f := newFixtureWith(t, config.ModePaper, func(_ *fixture, cfg *Config) {
		cfg.Strategy = &config.Strategy{Watchlist: []string{"AAAA", "CCCC", "DDDD", "EEEE"}}
	})
	f.recordHoldings("2026-11-16T14:00:00Z", "500.00", holding(t, "AAAA", "10", "12.50"), holding(t, "BBBB", "4", "50.00"))
	f.recordPrices("2026-11-12",
		priceCheck{symbol: "AAAA", held: true, outcome: "agreed", close: "14.00"},
		priceCheck{symbol: "BBBB", held: true, outcome: "agreed", close: "48.00"},
		priceCheck{symbol: "CCCC", outcome: "agreed", close: "30.00"})
	f.recordPrices("2026-11-13",
		priceCheck{symbol: "AAAA", held: true, outcome: "agreed", close: "15.00"},
		priceCheck{symbol: "BBBB", held: true, outcome: "agreed", close: "45.00"},
		priceCheck{symbol: "CCCC", outcome: "agreed", close: "31.50"},
		priceCheck{symbol: "EEEE", outcome: "disagreed", close: "9.00"})
	return f
}

func TestPortfolioSummaryShowsTodaysChange(t *testing.T) {
	f := portfolioFixture(t)
	// Holdings were 10 × 14.00 + 4 × 48.00 = 332.00 and are now
	// 10 × 15.00 + 4 × 45.00 = 330.00: down $2.00. It is Monday, with no price
	// from today yet, so the change says it is Friday's.
	body := f.page("/portfolio")
	wantIn(t, body,
		`<p class="summary-total" id="total" data-live>$830.00<span class="row-meta">Total with cash</span></p>`,
		"Holdings $330.00, invested $325.00 · Cash $500.00",
		`<span class="gain-pill delta delta--up"><span aria-hidden="true">▲ </span>&#43;$5.00, up 1.5%</span>`,
		// It stands beside the total, so its share is of 332.00 + 500.00, cash
		// and all: 0.2%.
		`Fri 13 Nov <span class="delta delta--down">−$2.00, down 0.2%</span>`)
	// Home says the same.
	wantIn(t, f.page("/"), `<li>Fri 13 Nov <span class="delta delta--down">−$2.00, down 0.2%</span></li>`)
}

func TestPortfolioSaysWhyTodaysChangeIsMissing(t *testing.T) {
	f := newFixture(t)
	f.recordHoldings("2026-11-16T14:00:00Z", "0.00", holding(t, "AAAA", "1", "10.00"))
	f.recordPrices("2026-11-13", priceCheck{symbol: "AAAA", held: true, outcome: "agreed", close: "11.00"})
	body := f.page("/portfolio")
	wantIn(t, body, "Today&#39;s change is not shown until every holding has a close stored for the trading day before its latest.")
	wantNotIn(t, body, "Today <span", "Fri 13 Nov <span")
	wantNotIn(t, f.page("/"), "home-day")
}

func TestPortfolioRowsLinkToEachStockWithTheirTagAndSparkline(t *testing.T) {
	f := portfolioFixture(t)
	f.recordSuggestion("steady", "AAAA", "2026-11-13", string(signals.Hold), "fake_rule: a made-up reason", "")
	f.recordSuggestion("steady", "BBBB", "2026-11-13", string(signals.Hold), "", "")
	f.recordSuggestion("swing", "BBBB", "2026-11-13", string(signals.SuggestTrim), "fake_rule: another made-up reason", "")
	body := f.page("/portfolio")
	wantIn(t, body,
		"Holdings · 2</h2>",
		`<a class="stock-row" href="/stock/AAAA">`,
		`AAAA <span class="tag tag--Hold">Hold</span>`, `<span class="row-meta">10 sh · $12.50</span>`,
		`$150.00<span class="stock-row-pct delta--up">&#43;20.0%</span>`,
		`BBBB <span class="tag tag--Mixed">Mixed</span>`,
		`$180.00<span class="stock-row-pct delta--down">−10.0%</span>`,
		`<svg class="spark chart--up" viewBox="0 0 120 36" aria-hidden="true" focusable="false">`,
		`<svg class="spark chart--down"`)
	// The detail that moved to Stock Detail is not repeated here.
	wantNotIn(t, body, "fake_rule:", "Held since", "Invested", "AI note", "Average cost")
}

func TestPortfolioListsTheWatchlist(t *testing.T) {
	f := portfolioFixture(t)
	f.propose(signals.KindBuy, "CCCC", "1", "31.50")
	body := f.page("/portfolio")
	// AAAA is held, so it is listed once, under Holdings.
	wantIn(t, body, "Watchlist · 3", `<a class="add-link" href="/portfolio?show=ideas">`,
		`<a class="stock-row" href="/stock/CCCC">`, `CCCC <span class="tag tag--waiting">Buy waiting</span>`,
		`$31.50<span class="stock-row-pct delta--up">&#43;5.0% today</span>`,
		`DDDD <span class="tag">Watching</span>`, "Prices come with the next evening's run.",
		`EEEE <span class="tag">Watching</span>`, "Latest close not cross-checked yet.")
	if n := strings.Count(body, `href="/stock/AAAA"`); n != 1 {
		t.Errorf("AAAA is listed %d times, want once", n)
	}
}

func TestPortfolioShowsTheWatchlistBeforeAnImport(t *testing.T) {
	f := newFixtureWith(t, config.ModePaper, func(_ *fixture, cfg *Config) {
		cfg.Strategy = &config.Strategy{Watchlist: []string{"CCCC"}}
	})
	f.recordPrices("2026-11-13", priceCheck{symbol: "CCCC", outcome: "agreed", close: "31.50"})
	body := f.page("/portfolio")
	wantIn(t, body, "Holdings not imported yet.", "Watchlist · 1", `<a class="stock-row" href="/stock/CCCC">`, "$31.50")
	wantNotIn(t, body, `id="holdings"`)
	wantIn(t, f.page("/stock/CCCC"), "Not held. CCCC is on the watchlist")
}

func TestARowChangeThatRoundsToZeroIsFlat(t *testing.T) {
	for pct, want := range map[string]string{"+0.1%": "delta--up", minus + "2.0%": "delta--down", "0.0%": "delta--flat", "": "delta--flat"} {
		if got := pctClass(pct); got != want {
			t.Errorf("pctClass(%q) = %q, want %q", pct, got, want)
		}
	}
}

// The total stands beside the page's title on My Stocks, and the gain beside
// the list it is about. AI Ideas is not about your money, so it shows neither.
func TestHoldingsKeepsItsFiguresShort(t *testing.T) {
	f := portfolioFixture(t)
	inOrder(t, f.page("/portfolio"), "<h1>Holdings</h1>", `<p class="summary-total" id="total" data-live>$830.00`, "My Stocks</a>",
		"Holdings · 2</h2>", "up 1.5%</span> vs cost</span>", `<a class="stock-row"`, "Holdings $330.00, invested $325.00")
	wantNotIn(t, f.page(ideasPath), "summary-total", "summary-day", "vs cost")
}
