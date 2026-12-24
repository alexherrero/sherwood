package web

import (
	"context"
	"net/http"
	"regexp"
	"strings"
	"testing"

	"github.com/alexherrero/sherwood/internal/config"
	"github.com/alexherrero/sherwood/internal/holdings"
	"github.com/alexherrero/sherwood/internal/money"
	"github.com/alexherrero/sherwood/internal/signals"
)

// Every symbol, price, reason and note below is made up.

// stockFixture holds AAAA (10 shares at $15.00, with $90.00 cash) and
// watches BBBB. AAAA has closes on five trading days, the last two cross-
// checked and agreed; BBBB has one.
func stockFixture(t *testing.T) *fixture {
	t.Helper()
	f := newFixtureWith(t, config.ModePaper, func(_ *fixture, cfg *Config) {
		cfg.Strategy = &config.Strategy{Watchlist: []string{"BBBB"}}
	})
	f.recordHoldings("2026-11-16T14:00:00Z", "90.00", holding(t, "AAAA", "10", "15.00"))
	for _, d := range []struct{ date, close string }{
		{"2026-10-01", "16.00"}, {"2026-10-20", "17.00"}, {"2026-11-06", "19.00"},
	} {
		f.recordPrices(d.date, priceCheck{symbol: "AAAA", held: true, outcome: "agreed", close: d.close})
	}
	f.recordPrices("2026-11-12", priceCheck{symbol: "AAAA", held: true, outcome: "agreed", close: "20.00"})
	f.recordPrices("2026-11-13",
		priceCheck{symbol: "AAAA", held: true, outcome: "agreed", close: "21.00"},
		priceCheck{symbol: "BBBB", outcome: "agreed", close: "50.00"})
	return f
}

var pathPointsRE = regexp.MustCompile(`class="chart-line" d="([^"]*)"`)

// chartPoints counts the points of the page's chart line.
func chartPoints(t *testing.T, body string) int {
	t.Helper()
	m := pathPointsRE.FindStringSubmatch(body)
	if m == nil {
		t.Fatal("the page has no chart line")
	}
	return strings.Count(m[1], "M") + strings.Count(m[1], "L")
}

func TestStockDetailExistsForHeldAndWatchedStocksOnly(t *testing.T) {
	f := stockFixture(t)
	wantIn(t, f.page("/stock/AAAA"), "<h1>AAAA</h1>", "<title>AAAA · Sherwood</title>")
	wantIn(t, f.page("/stock/BBBB"), "<h1>BBBB</h1>")
	for _, p := range []string{"/stock/CCCC", "/stock/aaaa", "/stock/A%24B", "/stock/ABCDEFGHIJK"} {
		w := f.do(req{method: http.MethodGet, path: p})
		if w.Code != http.StatusNotFound {
			t.Errorf("GET %s = %d, want 404", p, w.Code)
		}
		if cc := w.Header().Get("Cache-Control"); cc != "no-store" {
			t.Errorf("GET %s: Cache-Control = %q, want no-store", p, cc)
		}
	}
}

func TestStockDetailShowsTheCloseAndTheDaysChange(t *testing.T) {
	body := stockFixture(t).page("/stock/AAAA")
	wantIn(t, body, `<span id="stock-close">$21.00</span>`, "Close of Fri 13 Nov 2026",
		`<span class="gain-pill delta delta--up"><span aria-hidden="true">▲ </span>&#43;$1.00, up 5.0%`)
}

func TestStockDetailChartsEachRange(t *testing.T) {
	f := stockFixture(t)
	// One month back from the 13 November close reaches 20 October.
	body := f.page("/stock/AAAA")
	if got := chartPoints(t, body); got != 4 {
		t.Errorf("the default range has %d points, want 4 (a month of closes)", got)
	}
	wantIn(t, body, `<a href="/stock/AAAA?range=1m" aria-current="true">1M</a>`,
		`<a href="/stock/AAAA?range=1d">1D</a>`, `<a href="/stock/AAAA?range=3d">3D</a>`, `<a href="/stock/AAAA?range=5d">5D</a>`, `<a href="/stock/AAAA?range=3m">3M</a>`, `<a href="/stock/AAAA?range=1y">1Y</a>`,
		`<figure class="chart chart--up" data-read=`,
		"Price chart for the past month: $17.00 on Tue 20 Oct 2026, $21.00 on Fri 13 Nov 2026, &#43;$4.00, up 23.5%.")
	for _, c := range []struct {
		rng  string
		want int
	}{{"3m", 5}, {"1y", 5}, {"everything", 4}, {"", 4}} {
		body := f.page("/stock/AAAA?range=" + c.rng)
		if got := chartPoints(t, body); got != c.want {
			t.Errorf("range %q has %d points, want %d", c.rng, got, c.want)
		}
	}
	wantIn(t, f.page("/stock/AAAA?range=3m"), `<a href="/stock/AAAA?range=3m" aria-current="true">3M</a>`)
}

func TestStockDetailChartIsHiddenFromScreenReadersButDescribed(t *testing.T) {
	body := stockFixture(t).page("/stock/AAAA")
	wantIn(t, body, `<svg class="chart-svg" viewBox="0 0 1000 320" aria-hidden="true" focusable="false">`,
		`<figcaption class="visually-hidden">Price chart for the past month:`)
}

func TestStockDetailMarksTheAverageCostAndTheStop(t *testing.T) {
	f := stockFixture(t)
	f.recordSuggestion("steady", "AAAA", "2026-11-13", string(signals.Hold), "fake_rule: a made-up reason", "18.00")
	f.recordSuggestion("swing", "AAAA", "2026-11-13", string(signals.SuggestTrim), "fake_rule: another made-up reason", "19.50")
	body := f.page("/stock/AAAA")
	wantIn(t, body, "</svg>Avg cost $15.00</li>", "</svg>Stop $18.00</li>",
		`<line class="chart-ref chart-ref--cost"`, `<line class="chart-ref chart-ref--stop"`)
	wantNotIn(t, body, "Stop $19.50</li>")
	// The rule suggestion card names each strategy's word and reason.
	wantIn(t, body, "<strong>steady</strong>", `<span class="tag">Hold</span>`, "fake_rule: a made-up reason Stop at $18.00.",
		"<strong>swing</strong>", `<span class="tag">Trim</span>`)
	// A watched stock has neither line.
	wantNotIn(t, f.page("/stock/BBBB"), "chart-ref--cost", "chart-ref--stop")
}

func TestStockDetailSaysWhereThePricesComeFrom(t *testing.T) {
	f := stockFixture(t)
	wantIn(t, f.page("/stock/AAAA"),
		"Daily closes from primary. The latest was checked against check. Earlier closes are primary's alone")
	// CCCC's only close disagreed between the sources, so it is shown but
	// marked unchecked, and the held stock is not valued at it.
	f.recordHoldings("2026-11-16T14:10:00Z", "90.00", holding(t, "CCCC", "2", "40.00"))
	f.recordPrices("2026-11-16", priceCheck{symbol: "CCCC", held: true, outcome: "disagreed", close: "41.00"})
	body := f.page("/stock/CCCC")
	wantIn(t, body, `<span id="stock-close">$41.00</span>`,
		"The latest close has not been checked against check yet, so nothing is valued at it.",
		"Not enough price history is stored yet to draw this range.",
		"No checked closing price is stored yet, so it has no value.")
	wantNotIn(t, body, "chart-line")
}

func TestStockDetailShowsThePosition(t *testing.T) {
	body := stockFixture(t).page("/stock/AAAA")
	// 10 shares at $21.00 is $210.00 of a $300.00 portfolio with cash.
	wantIn(t, body, "70.0% of portfolio", "<dt>Market value</dt><dd>$210.00</dd>",
		`<span class="delta delta--up">&#43;$60.00, up 40.0%</span>`,
		"<dt>Shares</dt><dd>10</dd>", "<dt>Average cost</dt><dd>$15.00</dd>", "Held since Mon 2 Mar 2026.")
}

func TestStockDetailForAWatchedStock(t *testing.T) {
	f := stockFixture(t)
	body := f.page("/stock/BBBB")
	wantIn(t, body, "Not held. BBBB is on the watchlist", "Hold, add and trim are suggested only for stocks you hold.",
		"Not enough price history is stored yet to draw this range.")
	wantNotIn(t, body, "of portfolio", "Market value", "not sent yet")
	f.propose(signals.KindBuy, "BBBB", "1", "50.00")
	wantIn(t, f.page("/stock/BBBB"), "1 order for BBBB not sent yet.", `<a href="/approvals">Review</a>`)
}

func TestStockDetailShowsTheAINoteApart(t *testing.T) {
	f := stockFixture(t)
	wantIn(t, f.page("/stock/AAAA"), "AI · Does not trade", "The research feed is out of date, so only the rules' suggestion is shown.")
	f.saveFeed(at(t, "2026-11-16T12:00:00Z"),
		note("AAAA", "A made-up <b>note</b>.", src("https://example.com/a", "A made-up story")...),
		candidate("BBBB", "A made-up case.", src("https://example.org/b", "Another made-up story")...))
	held := f.page("/stock/AAAA")
	wantIn(t, held, `<section class="card ai-card" aria-labelledby="ai-note">`, "AI · Does not trade",
		"A made-up &lt;b&gt;note&lt;/b&gt;.", "A made-up story", "example.com")
	wantNotIn(t, held, "<b>note</b>")
	wantIn(t, f.page("/stock/BBBB"), "A made-up case.", "example.org")
	f.saveFeed(at(t, "2026-11-16T13:00:00Z"), note("ZZZZ", "A made-up note on another stock.", src("https://example.com/z", "Z")...))
	wantIn(t, f.page("/stock/BBBB"), "The latest research feed has no note on BBBB.")
}

func TestStockDetailSitsUnderPortfolio(t *testing.T) {
	body := stockFixture(t).page("/stock/AAAA")
	wantIn(t, body, `<a class="back-link" id="back" href="/portfolio">`, `<span class="mode-pill mode-pill--paper">PAPER</span>`)
	nav := navOf(t, "/stock/AAAA", body)
	cur := currentRE.FindAllStringSubmatch(nav, -1)
	if len(cur) != 1 || cur[0][1] != "/portfolio" {
		t.Errorf("the current tab is %v, want only /portfolio", cur)
	}
	if links := navLinkRE.FindAllStringSubmatch(nav, -1); len(links) != len(tabs) {
		t.Errorf("the page has %d tabs, want %d", len(links), len(tabs))
	}
}

func TestStockDetailWithNoPricesYet(t *testing.T) {
	f := newFixtureWith(t, config.ModePaper, func(_ *fixture, cfg *Config) {
		cfg.Strategy = &config.Strategy{Watchlist: []string{"DDDD"}}
	})
	body := f.page("/stock/DDDD")
	wantIn(t, body, "No prices yet.", "They come with the next evening run.")
	wantNotIn(t, body, "chart-ranges")
}

// TestStockDetailShowsEachBooksPart is task 007's Stock Detail check: AAAA is
// split between a strategy and the unassigned book, and Your position lists
// each part under the total.
func TestStockDetailShowsEachBooksPart(t *testing.T) {
	f := stockFixture(t)
	ctx := context.Background()
	tx, err := f.store.Writer().BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	bk, err := holdings.ReadBook(ctx, tx)
	if err != nil {
		t.Fatal(err)
	}
	if err := bk.Assign("made-up-steady", "AAAA", money.MustParseQuantity("6")); err != nil {
		t.Fatal(err)
	}
	if err := bk.WriteMoves(ctx, tx); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	body := f.page("/stock/AAAA")
	// The total is unchanged: 10 shares at $21.00.
	wantIn(t, body, "<dt>Market value</dt><dd>$210.00</dd>", "<dt>Shares</dt><dd>10</dd>",
		`<ul class="rows" aria-label="By strategy">`,
		`made-up-steady<span class="row-meta">6 sh at $15.00 · $126.00</span></span><span class="delta delta--up">&#43;$36.00, up 40.0%</span>`,
		`Unassigned<span class="row-meta">4 sh at $15.00 · $84.00</span></span><span class="delta delta--up">&#43;$24.00, up 40.0%</span>`)
	if strings.Index(body, "made-up-steady<span") > strings.Index(body, "Unassigned<span") {
		t.Error("the unassigned book is not listed last")
	}
}

// A fund carries its asset-class tag on Stock Detail, My Stocks and the
// watchlist; a stock carries none.
func TestFundsAreTaggedByAssetClass(t *testing.T) {
	f := newFixtureWith(t, config.ModePaper, func(_ *fixture, cfg *Config) {
		cfg.Strategy = &config.Strategy{Watchlist: []string{"BBBB"},
			AssetClasses: map[string]config.AssetClass{"AAAA": config.ClassBondETF, "BBBB": config.ClassETF}}
	})
	f.recordHoldings("2026-11-16T14:00:00Z", "90.00", holding(t, "AAAA", "10", "15.00"), holding(t, "CCCC", "1", "5.00"))
	tag := func(c string) string { return `<span class="tag tag--class">` + c + `</span>` }
	wantIn(t, f.page("/stock/AAAA"), "<h1>AAAA "+tag("Bond ETF")+"</h1>")
	wantIn(t, f.page("/stock/BBBB"), "<h1>BBBB "+tag("ETF")+"</h1>")
	wantIn(t, f.page("/stock/CCCC"), "<h1>CCCC</h1>")
	body := f.page("/portfolio")
	wantIn(t, body, "AAAA "+tag("Bond ETF"), "BBBB "+tag("ETF"))
	wantNotIn(t, body, "CCCC <span class=\"tag tag--class\">")
}

// A stock's page lists its own orders, whatever strategy they were for, and no
// other stock's.
func TestStockDetailListsItsOwnOrders(t *testing.T) {
	f := stockFixture(t)
	wantIn(t, f.page("/stock/AAAA"), `id="orders">Recent orders</h2>`, "No orders yet.")
	f.propose(signals.KindBuy, "AAAA", "2", "21.10")
	f.propose(signals.KindBuy, "ZZZZ", "1", "77.00")
	body := f.page("/stock/AAAA")
	wantIn(t, body, `<strong>Buy · steady</strong><span class="row-meta">$42.20 · Tue 17 Nov 2026</span>`, ">Waiting</span>")
	wantNotIn(t, body, "$77.00", "No orders yet.")
}
