package web

import (
	"context"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/alexherrero/sherwood/internal/clock"
	"github.com/alexherrero/sherwood/internal/config"
	"github.com/alexherrero/sherwood/internal/halt"
	"github.com/alexherrero/sherwood/internal/holdings"
	"github.com/alexherrero/sherwood/internal/money"
	"github.com/alexherrero/sherwood/internal/store"
)

// Every symbol, amount and job name below is made up.

// page fetches a view and returns its body, failing on anything but 200.
func (f *fixture) page(path string) string {
	f.t.Helper()
	w := f.do(req{method: http.MethodGet, path: path})
	if w.Code != http.StatusOK {
		f.t.Fatalf("GET %s = %d: %s", path, w.Code, w.Body.String())
	}
	return w.Body.String()
}

func wantIn(t *testing.T, body string, wants ...string) {
	t.Helper()
	for _, w := range wants {
		if !strings.Contains(body, w) {
			t.Errorf("the page is missing %q", w)
		}
	}
}

func wantNotIn(t *testing.T, body string, unwanted ...string) {
	t.Helper()
	for _, w := range unwanted {
		if strings.Contains(body, w) {
			t.Errorf("the page has %q", w)
		}
	}
}

func at(t *testing.T, s string) time.Time {
	t.Helper()
	v, err := time.Parse(time.RFC3339, s)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

// recordJob writes a job_runs row as the scheduler would. An empty finished
// leaves the run running.
func (f *fixture) recordJob(name, date, outcome, started, finished, detail string) {
	f.t.Helper()
	var fin any
	if finished != "" {
		fin = store.FormatTime(at(f.t, finished))
	}
	if _, err := f.store.Writer().ExecContext(context.Background(),
		`INSERT INTO job_runs (job_name, trading_date, input_hash, started_at, finished_at, outcome, detail)
		 VALUES (?, ?, 'hash', ?, ?, ?, ?)`,
		name, date, store.FormatTime(at(f.t, started)), fin, outcome, detail); err != nil {
		f.t.Fatal(err)
	}
}

// priceCheck is one stock in a recorded price check.
type priceCheck struct {
	symbol  string
	held    bool
	outcome string // agreed, disagreed or missing
	close   string // the primary source's close; "" stores no bar
}

// recordPrices writes a trading date's bars and cross-check the way the
// price fetcher stores them. The day is usable unless a stock is missing.
func (f *fixture) recordPrices(date string, checks ...priceCheck) {
	f.t.Helper()
	ctx := context.Background()
	tx, err := f.store.Writer().BeginTx(ctx, nil)
	if err != nil {
		f.t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	usable, detail := 1, ""
	for _, c := range checks {
		if c.outcome == "missing" {
			usable, detail = 0, "a source gave no bar"
		}
	}
	now := store.FormatTime(at(f.t, startOfTest))
	exec := func(q string, args ...any) {
		f.t.Helper()
		if _, err := tx.ExecContext(ctx, q, args...); err != nil {
			f.t.Fatal(err)
		}
	}
	exec(`INSERT INTO price_days (trading_date, primary_source, check_source, tolerance, usable, detail, checked_at)
	      VALUES (?, 'primary', 'check', '0.01', ?, ?, ?)`, date, usable, detail, now)
	for _, c := range checks {
		if c.close != "" {
			for _, src := range []string{"primary", "check"} {
				exec(`INSERT INTO price_bars (symbol, trading_date, source, open, high, low, close, volume, fetched_at)
				      VALUES (?, ?, ?, ?, ?, ?, ?, 1000, ?)`, c.symbol, date, src, c.close, c.close, c.close, c.close, now)
			}
		}
		halt, d := 0, ""
		if c.outcome != "agreed" {
			d = "the sources differ by 5%"
		}
		if c.held && c.outcome == "disagreed" {
			halt = 1
		}
		held := 0
		if c.held {
			held = 1
		}
		exec(`INSERT INTO price_checks (trading_date, symbol, held, outcome, halt, detail) VALUES (?, ?, ?, ?, ?, ?)`,
			date, c.symbol, held, c.outcome, halt, d)
	}
	if err := tx.Commit(); err != nil {
		f.t.Fatal(err)
	}
}

func holding(t *testing.T, symbol, quantity, averageCost string) holdings.Holding {
	t.Helper()
	q, err := money.ParseQuantity(quantity)
	if err != nil {
		t.Fatal(err)
	}
	c, err := money.ParseMoney(averageCost)
	if err != nil {
		t.Fatal(err)
	}
	return holdings.Holding{Symbol: symbol, Quantity: q, AverageCost: c,
		Opened: time.Date(2026, 3, 2, 0, 0, 0, 0, clock.Eastern)}
}

// recordHoldings writes an imported set and its cash.
func (f *fixture) recordHoldings(asOf, cash string, hs ...holdings.Holding) {
	f.t.Helper()
	if _, _, err := holdings.Record(context.Background(), f.store, holdings.Snapshot{
		Source: holdings.SourceImport, AsOf: at(f.t, asOf), Holdings: hs, Cash: money.MustParseMoney(cash),
	}); err != nil {
		f.t.Fatal(err)
	}
}

// --- Home ---

func TestHomeBannerSaysTheModeInWords(t *testing.T) {
	// Paper mode needs no banner: the header's PAPER pill says it.
	paper := newFixtureMode(t, config.ModePaper).page("/")
	wantIn(t, paper, `<span class="mode-pill mode-pill--paper">PAPER</span>`)
	wantNotIn(t, paper, "Live trading", "mode-banner")

	live := newFixtureWith(t, config.ModeLive, func(_ *fixture, cfg *Config) { cfg.LiveTrading = true }).page("/")
	wantIn(t, live,
		`<section class="mode-banner mode-banner--live" aria-label="Trading mode">`,
		`<span class="mode-tag">Live</span>`,
		"Live trading: orders are placed with the broker and use real money.")
	wantNotIn(t, live, "mode-banner--paper", "Live trading is off")

	// Live mode without the live adapter says why nothing is sent.
	off := newFixtureMode(t, config.ModeLive).page("/")
	wantIn(t, off, `<span class="mode-tag">Live</span>`,
		"Live trading is off: nothing is sent to the broker until all four of the live-mode conditions hold.",
		"Live mode has not been confirmed in the app for this strategy file.", "There is no paper record yet.")
	wantNotIn(t, off, "orders are placed with the broker and use real money")
}

func TestHomeWithNothingRecorded(t *testing.T) {
	body := newFixture(t).page("/")
	wantIn(t, body,
		"Prices not checked yet",
		`<h2 class="card-title" id="stop-switch">Stop switch</h2>`,
		`<span class="badge badge--passed">Off</span>`,
		`<form class="card-body stack" method="post" action="/stop-switch/on">`,
		`<button type="submit" class="button button--destructive button--full">Stop all trading</button>`,
		"After each evening run, sherwood records what every strategy's book is worth.")
	wantNotIn(t, body, "notice--halt", "/stop-switch/reset", "Last reset", `role="status"`, "compare-chart")
}

// Home warns of the latest after-close run only when it failed; the full
// list of jobs is on Activity's Jobs filter (activity_test.go).
func TestHomeWarnsOfAFailedAfterCloseRun(t *testing.T) {
	f := newFixture(t)
	f.recordJob("after-close", "2026-11-12", "succeeded", "2026-11-12T21:30:00Z", "2026-11-12T21:31:00Z", "an older run")
	f.recordJob("after-close-retry-1", "2026-11-13", "failed", "2026-11-13T23:00:00Z", "2026-11-13T23:00:05Z", "the price source timed out")
	f.recordJob("after-close", "2026-11-13", "skipped", "2026-11-13T21:30:00Z", "2026-11-13T21:30:05Z", "made-up skip")
	f.recordJob("morning-job", "2026-11-16", "running", "2026-11-16T14:00:00Z", "", "")
	body := f.page("/")
	wantIn(t, body,
		"<strong>The last after-close run, for Fri 13 Nov 2026, failed.</strong>",
		"the price source timed out", `<a href="/activity?show=jobs">See the jobs</a>`)
	wantNotIn(t, body, "an older run", "made-up skip", "morning-job")

	ok := newFixture(t)
	ok.recordJob("after-close", "2026-11-13", "succeeded", "2026-11-13T21:30:00Z", "2026-11-13T21:31:00Z", "all good")
	wantNotIn(t, ok.page("/"), "The last after-close run", "all good")
}

func TestHomeShowsAHaltAndItsCause(t *testing.T) {
	f := newFixture(t)
	// A disagreement in the price record is not itself the halt: the
	// after-close job throws the switch for it, with the evidence.
	f.recordPrices("2026-11-13",
		priceCheck{symbol: "AAAA", held: true, outcome: "agreed", close: "10.00"},
		priceCheck{symbol: "BBBB", held: true, outcome: "disagreed", close: "20.00"})
	body := f.page("/")
	wantIn(t, body, "Prices checked for Fri 13 Nov 2026")
	wantNotIn(t, body, "notice--halt", "BBBB")

	if _, _, err := f.stop.Throw(context.Background(), halt.PriceDisagreement,
		"Price check for 2026-11-13: the sources disagree on BBBB, a stock you hold (the sources differ by 5%)."); err != nil {
		t.Fatal(err)
	}
	body = f.page("/")
	wantIn(t, body,
		`<section class="notice notice--halt" aria-label="Halt">`,
		"Trading is halted.",
		"Rules still run and record their signals",
		`<span class="row-label">The price sources disagree on a stock you hold<span class="row-meta">Mon 16 Nov 2026, 10:00 am ET</span>`,
		"the sources disagree on BBBB, a stock you hold (the sources differ by 5%).",
		`<span class="badge badge--blocked">On: trading halted</span>`,
		`<form class="card-body stack" method="post" action="/stop-switch/reset">`,
		`<input type="hidden" name="through" value="1">`,
		`<textarea class="field-input" id="reset-reason" name="reason" rows="3" maxlength="500" required></textarea>`)
	wantNotIn(t, body, "Nothing is halted.", "/stop-switch/on", "Stop all trading</button>")
}

// --- Portfolio ---

func TestPortfolioBeforeAnyImport(t *testing.T) {
	body := newFixture(t).page("/portfolio")
	wantIn(t, body, "Holdings not imported yet.", "Nothing has been recorded so far.")
	wantNotIn(t, body, "Summary", "Over the limit")
}

func TestPortfolioValuesHoldingsFromStoredCloses(t *testing.T) {
	f := newFixture(t)
	f.recordHoldings("2026-11-16T14:00:00Z", "2500.00",
		holding(t, "AAAA", "10", "12.50"),
		holding(t, "BBBB", "0.333333", "300.03"),
		holding(t, "CCCC", "1234", "1000.005"))
	f.recordPrices("2026-11-12",
		priceCheck{symbol: "AAAA", held: true, outcome: "agreed", close: "14.00"},
		priceCheck{symbol: "BBBB", held: true, outcome: "agreed", close: "300.03"},
		priceCheck{symbol: "CCCC", held: true, outcome: "agreed", close: "900.00"})
	f.recordPrices("2026-11-13",
		priceCheck{symbol: "AAAA", held: true, outcome: "agreed", close: "15.00"},
		priceCheck{symbol: "BBBB", held: true, outcome: "agreed", close: "300.03"},
		priceCheck{symbol: "CCCC", held: true, outcome: "agreed", close: "900.00"})
	// Task 006 moved each holding's detail to its Stock Detail page; the
	// same figures are asserted there, and Portfolio keeps one row each.
	body := f.page("/portfolio")
	wantIn(t, body,
		"Holdings · 3</h2>",
		"Holdings as of Mon 16 Nov 2026, 9:00 am ET, imported from the broker.",
		// Totals: exact sums, rounded to the cent only for display.
		"invested $1,234,231.18",
		"Holdings $1,110,850.01,",
		`<span class="gain-pill delta delta--down"><span aria-hidden="true">▼ </span>−$123,381.17, down 10.0%</span>`,
		"Cash $2,500.00",
		`<p class="summary-total" id="total" data-live>$1,113,350.01<span class="row-meta">Total with cash</span></p>`,
		// The rows: AAAA's value at its newest close, the fractional BBBB
		// valued exactly (0.333333 × 300.03), and CCCC's average cost as stored.
		`$150.00<span class="stock-row-pct delta--up">&#43;20.0%</span>`,
		`<span class="row-meta">0.333333 sh · $300.03</span>`,
		`$100.01<span class="stock-row-pct delta--flat">0.0%</span>`,
		`<span class="row-meta">1234 sh · $1,000.005</span>`,
		`<span class="stock-row-pct delta--down">−10.0%</span>`)
	wantNotIn(t, body, "$14.00", "Not shown", "Over the limit", "Holdings not imported yet.")
	if i, j := strings.Index(body, ">AAAA"), strings.Index(body, ">CCCC"); i < 0 || j < i {
		t.Error("the holdings are not in symbol order")
	}
	aaaa := f.page("/stock/AAAA")
	wantIn(t, aaaa,
		// AAAA uses the newest close, not the older one.
		`<span id="stock-close">$15.00</span>`, "Close of Fri 13 Nov 2026",
		"<dt>Market value</dt><dd>$150.00</dd>", `<span class="delta delta--up">&#43;$25.00, up 20.0%</span>`,
		"Held since Mon 2 Mar 2026.", "The rules have not run for AAAA yet.",
		"The research feed is out of date, so only the rules' suggestion is shown.")
	wantIn(t, f.page("/stock/BBBB"), "<dt>Shares</dt><dd>0.333333</dd>", "<dt>Market value</dt><dd>$100.01</dd>",
		`<span class="delta delta--flat">$0.00, no change</span>`)
	wantIn(t, f.page("/stock/CCCC"), "<dt>Average cost</dt><dd>$1,000.005</dd>",
		`<span class="delta delta--down">−$123,406.17, down 10.0%</span>`)
}

func TestPortfolioSaysWhenNoCheckedCloseIsStored(t *testing.T) {
	f := newFixture(t)
	f.recordHoldings("2026-11-16T14:00:00Z", "100.00",
		holding(t, "AAAA", "10", "12.50"),
		holding(t, "DDDD", "5", "40.00"),
		holding(t, "EEEE", "2", "50.00"))
	f.recordPrices("2026-11-12",
		priceCheck{symbol: "AAAA", held: true, outcome: "agreed", close: "14.00"},
		priceCheck{symbol: "EEEE", held: true, outcome: "agreed", close: "55.00"})
	// On the next day EEEE's sources disagree, so its stored bar is not
	// usable, and a day with a missing stock is not usable at all.
	f.recordPrices("2026-11-13",
		priceCheck{symbol: "AAAA", held: true, outcome: "agreed", close: "15.00"},
		priceCheck{symbol: "EEEE", held: true, outcome: "disagreed", close: "99.00"})
	f.recordPrices("2026-11-16",
		priceCheck{symbol: "AAAA", held: true, outcome: "agreed", close: "77.00"},
		priceCheck{symbol: "DDDD", held: true, outcome: "missing"})
	body := f.page("/portfolio")
	wantIn(t, body,
		// DDDD has never had a usable close.
		`<span class="stock-row-value stock-row-missing">No checked price yet</span>`,
		`Not shown, because 1 holding has no checked closing price stored yet and a total would be wrong.`,
		// AAAA's newest usable close is the 13th (10 × $15.00); the 16th
		// was incomplete. EEEE keeps its last agreed close (2 × $55.00).
		`$150.00<span class="stock-row-pct delta--up">&#43;20.0%</span>`,
		`$110.00<span class="stock-row-pct delta--up">&#43;10.0%</span>`)
	wantNotIn(t, body, "$77.00", "$99.00", "Total with cash", "Value at the latest close")
	wantIn(t, f.page("/stock/DDDD"), "No prices yet.", "No checked closing price is stored yet, so it has no value.")
	wantIn(t, f.page("/stock/AAAA"), `<span id="stock-close">$15.00</span>`, "Close of Fri 13 Nov 2026")
	eeee := f.page("/stock/EEEE")
	wantIn(t, eeee, `<span id="stock-close">$55.00</span>`, "Close of Thu 12 Nov 2026",
		`<span class="delta delta--up">&#43;$10.00, up 10.0%</span>`)
	wantNotIn(t, eeee, "$99.00")
}

func TestPortfolioWithoutACashReading(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	tx, err := f.store.Writer().BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := holdings.Replace(ctx, tx, holdings.SourceFills, at(t, "2026-11-16T14:00:00Z"),
		[]holdings.Holding{holding(t, "AAAA", "1", "10.00")}); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	f.recordPrices("2026-11-13", priceCheck{symbol: "AAAA", held: true, outcome: "agreed", close: "11.00"})
	body := f.page("/portfolio")
	wantIn(t, body,
		"Holdings · 1</h2>",
		"worked out from sherwood&#39;s own fills",
		"No cash reading has been recorded yet.",
		`<p class="summary-total" id="total" data-live>$11.00<span class="row-meta">Value at the latest close</span></p>`)
	wantNotIn(t, body, "Total with cash")
}

func TestPortfolioWithAnEmptyRecordedSet(t *testing.T) {
	f := newFixture(t)
	f.recordHoldings("2026-11-16T14:00:00Z", "-5.25")
	body := f.page("/portfolio")
	wantIn(t, body, "No stocks held.", "Holdings · 0</h2>", "Cash −$5.25")
	wantNotIn(t, body, "Holdings not imported yet.")
}

func TestPortfolioWarnsInWordsWhenOverTheLimit(t *testing.T) {
	f := newFixture(t)
	var hs []holdings.Holding
	for i := range holdings.Limit + 1 {
		hs = append(hs, holding(t, fmt.Sprintf("S%03d", i), "1", "1.00"))
	}
	f.recordHoldings("2026-11-16T14:00:00Z", "0.00", hs...)
	body := f.page("/portfolio")
	wantIn(t, body,
		`<section class="notice notice--warning" aria-label="Over the limit">`,
		"Over the limit of 500 holdings.",
		"The current holdings list 501 stocks, more than the limit of 500. All 501 are shown below.")
	for _, h := range hs {
		wantIn(t, body, `<a class="stock-row" href="/stock/`+h.Symbol+`">`)
	}

	// At the limit there is no warning.
	g := newFixture(t)
	g.recordHoldings("2026-11-16T14:00:00Z", "0.00", hs[:holdings.Limit]...)
	wantNotIn(t, g.page("/portfolio"), "Over the limit")
}

// --- Formatting ---

func TestMoneyFormatting(t *testing.T) {
	for in, want := range map[string]string{
		"0":           "$0.00",
		"5":           "$5.00",
		"999.99":      "$999.99",
		"1000":        "$1,000.00",
		"-1234567.5":  "−$1,234,567.50",
		"12345.6789":  "$12,345.6789",
		"-0.004":      "−$0.004",
		"100000000.1": "$100,000,000.10",
	} {
		if got := dollars(money.MustParseMoney(in)); got != want {
			t.Errorf("dollars(%s) = %q, want %q", in, got, want)
		}
	}
	if got := cents(money.MustParseMoney("12345.675")); got != "$12,345.68" {
		t.Errorf("cents rounds to %q", got)
	}
	if got := cents(money.MustParseMoney("-0.004")); got != "$0.00" {
		t.Errorf("a negative amount that rounds to zero shows as %q", got)
	}
	for _, c := range []struct{ value, cost, text, class string }{
		{"110", "100", "+$10.00, up 10.0%", "delta--up"},
		{"90", "100", "−$10.00, down 10.0%", "delta--down"},
		{"100.004", "100", "$0.00, no change", "delta--flat"},
		{"5", "0", "+$5.00, up", "delta--up"},
		{"100.1", "300", "−$199.90, down 66.6%", "delta--down"},
	} {
		got := gainOf(money.MustParseMoney(c.value), money.MustParseMoney(c.cost))
		if got.Text != c.text || got.Class != c.class {
			t.Errorf("gainOf(%s, %s) = %+v, want %q %q", c.value, c.cost, got, c.text, c.class)
		}
	}
}

// TestTheViewsUseNoFloats checks that nothing between the store and the page
// converts money to a float: no float types, and no float conversions.
func TestTheViewsUseNoFloats(t *testing.T) {
	banned := map[string]bool{
		"float32": true, "float64": true,
		"ParseFloat": true, "FormatFloat": true, "AppendFloat": true,
		"Float64": true, "InexactFloat64": true, "NewFromFloat": true, "NewFromFloat32": true,
	}
	fset := token.NewFileSet()
	for _, name := range []string{"format.go", "today.go", "portfolio.go", "chart.go", "stock.go", "compare.go", "bookpage.go", "strategiespage.go", "chartread.go", "dayvalues.go"} {
		file, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(file, func(n ast.Node) bool {
			if id, ok := n.(*ast.Ident); ok && banned[id.Name] {
				t.Errorf("%s uses %s", fset.Position(id.Pos()), id.Name)
			}
			if lit, ok := n.(*ast.BasicLit); ok && lit.Kind == token.FLOAT {
				t.Errorf("%s has a float literal %s", fset.Position(lit.Pos()), lit.Value)
			}
			return true
		})
	}
}
