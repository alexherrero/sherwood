package web

import (
	"context"
	"database/sql"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/alexherrero/sherwood/internal/config"
	"github.com/alexherrero/sherwood/internal/holdings"
	"github.com/alexherrero/sherwood/internal/money"
	"github.com/alexherrero/sherwood/internal/orders"
	"github.com/alexherrero/sherwood/internal/signals"
	"github.com/alexherrero/sherwood/internal/store"
)

// Every strategy, symbol and amount here is made up.

// bookValue records a book's value on a date, or skips it with a reason
// when value is "".
func (f *fixture) bookValue(strategy, date, value, peak, skipped string) {
	f.t.Helper()
	var cash, held, v, pk any
	if skipped == "" {
		cash, held, v, pk = value, "0.00", value, peak
	}
	if _, err := f.store.Writer().Exec(`INSERT INTO book_values (strategy, trading_date, run, at, cash, holdings_value, value, peak, skipped)
		VALUES (?, ?, 'after-close', ?, ?, ?, ?, ?, ?)`, strategy, date, store.FormatTime(f.clock.Now()), cash, held, v, pk, skipped); err != nil {
		f.t.Fatal(err)
	}
}

// filledAs makes strategy's order of kind k for symbol and fills it at
// price, recording cost for a sell.
func (f *fixture) filledAs(strategy string, k signals.Kind, symbol, price, cost string) {
	f.t.Helper()
	ctx := context.Background()
	n := orders.New{Strategy: strategy, Symbol: symbol, Date: date(f.t, session), Kind: k,
		Quantity: money.MustParseQuantity("1"), Reason: "Made-up rule.", StrategyHash: strings.Repeat("a", 64)}
	if k == signals.KindBuy {
		p := money.MustParsePrice(price)
		n.Price = &p
	}
	now := f.clock.Now()
	err := orders.Update(ctx, f.store, func(tx *sql.Tx) error {
		o, _, err := orders.Create(ctx, tx, n, orders.Proposer, now)
		if err != nil {
			return err
		}
		for _, st := range []orders.State{orders.AwaitingApproval, orders.Approved, orders.Submitted, orders.Accepted} {
			if o, err = orders.Move(ctx, tx, o.ID, orders.Change{To: st, Actor: orders.Execution, At: now, Reason: "Moved for the test."}); err != nil {
				return err
			}
		}
		nf := orders.NewFill{Date: date(f.t, session), Quantity: money.MustParseQuantity("1"), Price: money.MustParsePrice(price),
			Reason: "Made-up fill.", Actor: orders.Broker, At: now}
		if cost != "" {
			c := money.MustParseMoney(cost)
			nf.Cost = &c
		}
		_, _, err = orders.RecordFill(ctx, tx, o.ID, nf)
		return err
	})
	if err != nil {
		f.t.Fatal(err)
	}
}

func TestStrategiesBeforeAnyValueIsRecorded(t *testing.T) {
	f, _ := newTradingFixture(t)
	body := f.page(strategiesPath)
	wantIn(t, body, "<h1>Strategies</h1>", "No values recorded yet.", "example-trend", "example-pullback",
		"No value recorded yet: the first comes after the next evening run.", "None yet", "No closed trades", "0 of 10", "0 of 5")
	wantNotIn(t, body, "<svg class=\"chart-svg\"")
}

func TestStrategiesShowsEachStrategysFigures(t *testing.T) {
	f, _ := newTradingFixture(t)
	f.bookValue("example-trend", "2026-08-03", "1000.00", "1000.00", "")
	f.bookValue("example-trend", "2026-10-01", "1200.00", "1200.00", "")
	f.bookValue("example-pullback", "2026-10-01", "500.00", "500.00", "")
	f.bookValue("example-trend", "2026-11-02", "900.00", "1200.00", "")
	f.bookValue("example-pullback", "2026-11-02", "550.00", "550.00", "")
	f.bookValue("example-trend", "2026-11-16", "1100.00", "1200.00", "")
	f.bookValue("example-pullback", "2026-11-16", "", "", "no checked close for KO")
	f.bookValue("unassigned", "2026-11-16", "250.00", "250.00", "")
	f.filledAs("example-trend", signals.KindBuy, "AAPL", "10.00", "")
	f.filledAs("example-trend", signals.KindTrim, "AAPL", "12.00", "10.00")
	f.filledAs("example-trend", signals.KindTrim, "MSFT", "9.00", "10.00")
	if _, err := f.store.Writer().Exec(`INSERT INTO strategy_pauses (strategy, action, at, source, reason) VALUES ('example-pullback', 'pause', ?, 'nas', 'Made-up fall.')`,
		store.FormatTime(f.clock.Now())); err != nil {
		t.Fatal(err)
	}

	body := f.page(strategiesPath)
	section := func(name string) string {
		t.Helper()
		i := strings.Index(body, `aria-labelledby="strategy-`+name+`"`)
		if i < 0 {
			t.Fatalf("no card for %s in:\n%s", name, body)
		}
		rest := body[i:]
		if j := strings.Index(rest, "</section>"); j > 0 {
			rest = rest[:j]
		}
		return rest
	}
	trend := section("example-trend")
	// Over three months, from the 1 October value: 1100 against 1200. Since
	// the start: 1100 against 1000. The worst drop: 900 against 1200.
	wantIn(t, trend, "$1,100.00", `<span class="gain-pill delta delta--down"><span aria-hidden="true">▼ </span>−8.3%`,
		`<span class="delta delta--up"><span aria-hidden="true">▲ </span>&#43;10.0%</span>`, "<dd>−25.0%</dd>",
		"<dd>0 of 10</dd>", "<dd>3</dd>", `<dd>50%<span class="row-meta">1 of 2 sells</span></dd>`, `href="/strategies/example-trend"`)
	pullback := section("example-pullback")
	wantIn(t, pullback, `<span class="tag tag--paused">Paused</span>`,
		"Not valued at the Mon 16 Nov 2026 close: no checked close for KO.", "<dd>0.0%</dd>", "<dd>0 of 5</dd>",
		"None yet")
	wantNotIn(t, pullback, "gain-pill")
	wantIn(t, body, `<section class="strategy-unassigned" aria-label="Unassigned">`, "$250.00")

	// The chart: a line each, named at its end, hidden from screen readers
	// and said in words beneath.
	wantIn(t, body, `<svg class="chart-svg" viewBox="0 0 1000 320" aria-hidden="true" focusable="false">`,
		`<g class="chart-series--1">`, `<g class="chart-series--2">`,
		`>example-trend</text>`, `>example-pullback</text>`,
		"<figcaption class=\"chart-text\">Chart of each strategy&#39;s value over the past three months, as a change from the start: example-trend −8.3% to Mon 16 Nov 2026; example-pullback &#43;10.0% to Mon 2 Nov 2026.</figcaption>",
		`<a href="/strategies"`+` aria-current="true">3M</a>`)

	// All goes back to the first value; an unknown range is three months.
	wantIn(t, f.page(strategiesPath+"?range=all"), `▲ </span>&#43;10.0%<span class="visually-hidden"> over the whole record</span>`)
	wantIn(t, f.page(strategiesPath+"?range=made-up"), `aria-current="true">3M</a>`)
}

func TestTheLinesChartNeedsTwoDates(t *testing.T) {
	d0 := date(t, "2026-11-16")
	if _, ok := drawLines([]lineSeries{{Name: "a", points: []linePoint{{date: d0, bp: 0}}}}, nil); ok {
		t.Error("drew a chart with no dates")
	}
	d1 := date(t, "2026-11-17")
	c, ok := drawLines([]lineSeries{
		{Name: "a", points: []linePoint{{date: d0, bp: 0}, {date: d1, bp: 500}}},
		{Name: "b", points: []linePoint{{date: d0, bp: 0}, {date: d1, bp: 480}}},
	}, []time.Time{d0, d1})
	if !ok || len(c.Lines) != 2 {
		t.Fatalf("chart %+v, %v", c, ok)
	}
	// The two names end close together, so the second is moved clear of the
	// first.
	if gap := c.Lines[1].LabelY - c.Lines[0].LabelY; gap < markLabelHeight-markLabelGap && -gap < markLabelHeight-markLabelGap {
		t.Errorf("names %d apart, want at least %d", gap, markLabelHeight-markLabelGap)
	}
	if c.Lines[0].Path != "M0,304L720,16" || c.Zero != 304 {
		t.Errorf("line a %q, zero at %d", c.Lines[0].Path, c.Zero)
	}
}

func TestTheWinRateRoundsToTheNearestPercent(t *testing.T) {
	for _, c := range []struct {
		wins, sells int
		rate, of    string
	}{{0, 0, "None yet", "No closed trades"}, {6, 9, "67%", "6 of 9 sells"}, {1, 3, "33%", "1 of 3 sells"},
		{1, 8, "13%", "1 of 8 sells"}, {1, 1, "100%", "1 of 1 sell"}} {
		if rate, of := winWords(c.wins, c.sells); rate != c.rate || of != c.of {
			t.Errorf("winWords(%d, %d) = %q, %q; want %q, %q", c.wins, c.sells, rate, of, c.rate, c.of)
		}
	}
}

func TestPortfolioLinksToStrategies(t *testing.T) {
	f := newFixture(t)
	f.recordHoldings("2026-11-16T14:00:00Z", "100.00")
	wantIn(t, f.page("/portfolio"), `<a href="/strategies">Compare strategies<span aria-hidden="true"> ›</span></a>`)
}

func TestThePaperRecordLinksToStrategies(t *testing.T) {
	f := newLiveFixture(t, config.ModePaper, 5, nil)
	wantIn(t, f.page("/settings"), `<a href="/strategies">Compare the strategies' records<span aria-hidden="true"> ›</span></a>`)
}

// One recorded value measures no time, so no return is shown; a sell
// filled in two parts counts once, by all its fills against all its cost.
func TestOneValueShowsNoReturnAndAPartFilledSellCountsOnce(t *testing.T) {
	f, _ := newTradingFixture(t)
	f.bookValue("example-trend", "2026-11-16", "1000.00", "1000.00", "")
	ctx := context.Background()
	now := f.clock.Now()
	n := orders.New{Strategy: "example-trend", Symbol: "AAPL", Date: date(t, session), Kind: signals.KindTrim,
		Quantity: money.MustParseQuantity("2"), Reason: "Made-up rule.", StrategyHash: strings.Repeat("a", 64)}
	err := orders.Update(ctx, f.store, func(tx *sql.Tx) error {
		o, _, err := orders.Create(ctx, tx, n, orders.Proposer, now)
		if err != nil {
			return err
		}
		for _, st := range []orders.State{orders.AwaitingApproval, orders.Approved, orders.Submitted, orders.Accepted} {
			if o, err = orders.Move(ctx, tx, o.ID, orders.Change{To: st, Actor: orders.Execution, At: now, Reason: "Moved for the test."}); err != nil {
				return err
			}
		}
		cost := money.MustParseMoney("10.00")
		// 12.00 + 7.00 for two shares that cost 20.00: a loss, though the
		// first part alone sold above its cost.
		for _, price := range []string{"12.00", "7.00"} {
			if _, _, err := orders.RecordFill(ctx, tx, o.ID, orders.NewFill{Date: date(t, session), Quantity: money.MustParseQuantity("1"),
				Price: money.MustParsePrice(price), Reason: "Made-up part fill.", Actor: orders.Broker, At: now, Cost: &cost}); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	body := f.page(strategiesPath)
	wantIn(t, body, "$1,000.00", "<dd>Not available</dd>", "<dd>1</dd>", `<dd>0%<span class="row-meta">0 of 1 sell</span></dd>`)
	wantNotIn(t, body, "gain-pill")
}

func TestTooManyNamesStayOnTheChart(t *testing.T) {
	lines := make([]lineView, 14)
	for i := range lines {
		lines[i].LabelY = 300
	}
	spreadLabels(lines, chartHeight)
	for i, l := range lines {
		if l.LabelY < markLabelHeight-markLabelGap || l.LabelY > chartHeight-markLabelGap {
			t.Errorf("name %d at %d, off the chart", i, l.LabelY)
		}
	}
}

// assignTo moves qty of the unassigned shares of symbol to strategy's book.
func (f *fixture) assignTo(strategy, symbol, qty string) {
	f.t.Helper()
	ctx := context.Background()
	tx, err := f.store.Writer().BeginTx(ctx, nil)
	if err != nil {
		f.t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	bk, err := holdings.ReadBook(ctx, tx)
	if err != nil {
		f.t.Fatal(err)
	}
	if err := bk.Assign(strategy, symbol, money.MustParseQuantity(qty)); err != nil {
		f.t.Fatal(err)
	}
	if err := bk.WriteMoves(ctx, tx); err != nil {
		f.t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		f.t.Fatal(err)
	}
}

// splitBooks holds 10 AAAA, 6 of them example-trend's, and a filled buy of
// BBBB for example-trend.
func splitBooks(t *testing.T) *fixture {
	f, _ := newTradingFixture(t)
	f.recordHoldings("2026-11-16T14:00:00Z", "100.00", holding(t, "AAAA", "10", "10.00"))
	f.assignTo("example-trend", "AAAA", "6")
	f.filledAs("example-trend", signals.KindBuy, "BBBB", "20.00", "")
	return f
}

func TestAStrategysPageShowsItsBook(t *testing.T) {
	f := splitBooks(t)
	f.bookValue("example-trend", "2026-11-13", "1000.00", "1000.00", "")
	f.bookValue("example-trend", "2026-11-16", "1100.00", "1100.00", "")
	body := f.page(strategiesPath + "/example-trend")
	wantIn(t, body, "<title>example-trend", "<h1>example-trend</h1>", "$1,100.00",
		"Chart of the book&#39;s value over the past three months: $1,000.00 on Fri 13 Nov 2026, $1,100.00 on Mon 16 Nov 2026,",
		"Holdings · 1 of 10 max", "AAAA", "6 sh", `href="/portfolio?book=example-trend"`,
		`id="limits"`, `id="orders"`, "Buy BBBB")
	wantNotIn(t, body, "4 sh")

	un := f.page(strategiesPath + "/unassigned")
	wantIn(t, un, "<h1>Unassigned</h1>", "4 sh")
	wantNotIn(t, un, `id="limits"`, `id="orders"`, "6 sh")

	if w := f.do(req{method: http.MethodGet, path: strategiesPath + "/no-such-strategy"}); w.Code != http.StatusNotFound {
		t.Errorf("an unknown strategy's page = %d, want 404", w.Code)
	}
}

func TestMyStocksFiltersByStrategy(t *testing.T) {
	f := splitBooks(t)
	all := f.page("/portfolio")
	wantIn(t, all, `<nav class="segments book-filter" aria-label="Strategy">`, `<a href="/portfolio" aria-current="true">All</a>`,
		`<a href="/portfolio?book=example-trend">example-trend</a>`, `<a href="/portfolio?book=unassigned">Unassigned</a>`,
		"10 sh", `id="watchlist"`)

	one := f.page("/portfolio?book=example-trend")
	wantIn(t, one, `<a href="/portfolio?book=example-trend" aria-current="true">example-trend</a>`,
		"Holdings · 1 of 10 max", "6 sh", "Only example-trend's shares and cash are shown.", `href="/strategies/example-trend"`)
	wantNotIn(t, one, "10 sh", `id="watchlist"`, `<a href="/portfolio" aria-current="true">All</a>`)

	unknown := f.page("/portfolio?book=%3Cb%3Enope")
	wantIn(t, unknown, "No strategy named &lt;b&gt;nope.", "Showing the whole portfolio instead.",
		`<a href="/portfolio" aria-current="true">All</a>`, "10 sh")
}
