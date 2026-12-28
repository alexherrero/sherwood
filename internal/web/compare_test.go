package web

import (
	"bytes"
	"context"
	"database/sql"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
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
	f.bookValueRun("after-close", strategy, date, value, peak, skipped)
}

// bookValueRun is bookValue for the named run.
func (f *fixture) bookValueRun(run, strategy, date, value, peak, skipped string) {
	f.t.Helper()
	var cash, held, v, pk any
	if skipped == "" {
		cash, held, v, pk = value, "0.00", value, peak
	}
	if _, err := f.store.Writer().Exec(`INSERT INTO book_values (strategy, trading_date, run, at, cash, holdings_value, value, peak, skipped)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`, strategy, date, run, store.FormatTime(f.clock.Now()), cash, held, v, pk, skipped); err != nil {
		f.t.Fatal(err)
	}
}

// filledAs makes strategy's order of kind k for symbol and fills it at
// price, recording cost for a sell.
func (f *fixture) filledAs(strategy string, k signals.Kind, symbol, price, cost string) {
	f.t.Helper()
	f.filledOn(session, strategy, k, symbol, price, cost)
}

// filledOn is filledAs with the trading date of the order and its fill.
func (f *fixture) filledOn(on, strategy string, k signals.Kind, symbol, price, cost string) {
	f.t.Helper()
	ctx := context.Background()
	n := orders.New{Strategy: strategy, Symbol: symbol, Date: date(f.t, on), Kind: k,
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
		nf := orders.NewFill{Date: date(f.t, on), Quantity: money.MustParseQuantity("1"), Price: money.MustParsePrice(price),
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

func TestHomeListsTheStrategiesBeforeAnyValueIsRecorded(t *testing.T) {
	f, _ := newTradingFixture(t)
	body := f.page("/")
	wantIn(t, body, "The chart starts with the first one.", `id="strategy-example-trend">example-trend`,
		`id="strategy-example-pullback">example-pullback`,
		"No value recorded yet: the first comes after the next evening run.", "0 of 10 holdings", "0 of 5 holdings")
	wantNotIn(t, body, "<svg class=\"chart-svg\"", "compare-chart")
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

	body := f.page("/")
	section := func(name string) string {
		t.Helper()
		i := strings.Index(body, `id="strategy-`+name+`"`)
		if i < 0 {
			t.Fatalf("no row for %s in:\n%s", name, body)
		}
		rest := body[i:]
		if j := strings.Index(rest, "</li>"); j > 0 {
			rest = rest[:j]
		}
		return rest
	}
	trend := section("example-trend")
	// Over three months, from the 1 October value: 1100 against 1200.
	wantIn(t, trend, "$1,100.00", `<span class="stock-row-pct delta delta--down"><span aria-hidden="true">▼ </span>−8.3%`,
		"0 of 10 holdings")
	wantIn(t, body, `<a class="stock-row strategy-row" href="/strategies/example-trend">`)
	pullback := section("example-pullback")
	wantIn(t, pullback, `<span class="tag tag--paused">Paused</span>`,
		"Not valued at the Mon 16 Nov 2026 close: no checked close for KO.", "0 of 5 holdings")
	wantNotIn(t, pullback, "stock-row-pct")
	wantIn(t, body, `<span class="stock-row-symbol">Unassigned</span>`, "$250.00")

	// Each strategy's own page keeps its fuller figures. Since the start:
	// 1100 against 1000. The worst drop: 900 against 1200.
	page := f.page("/strategies/example-trend")
	wantIn(t, page, `<span class="delta delta--up"><span aria-hidden="true">▲ </span>&#43;10.0%</span>`, "<dd>−25.0%</dd>",
		"<dd>3</dd>", `<dd>50% <span class="row-meta">1 of 2 sells</span></dd>`)

	// The chart: the whole account's line, then a line each, named at its
	// end, hidden from screen readers and said in words beneath. The
	// account on 1 October is 1200 + 500, on 2 November 900 + 550, and on
	// 16 November it is not known: example-pullback was not valued.
	wantIn(t, body, `<svg class="chart-svg" viewBox="0 0 1000 320" aria-hidden="true" focusable="false">`,
		`<g class="chart-series--total">`, `<g class="chart-series--1">`, `<g class="chart-series--2">`,
		`</svg>Account</span>`, `<svg class="swatch chart-series--1"`, `<svg class="swatch chart-series--2"`,
		"<figcaption class=\"visually-hidden\">Chart of the whole account&#39;s and each strategy&#39;s value over the past three months, as a change from the start: the whole account −14.7% to Mon 2 Nov 2026; example-trend −8.3% to Mon 16 Nov 2026; example-pullback &#43;10.0% to Mon 2 Nov 2026.</figcaption>",
		`<a href="/?range=3m" aria-current="true">3M</a>`, `<a href="/?range=1d">1D</a>`, `<a href="/?range=3d">3D</a>`, `<a href="/?range=5d">5D</a>`)
	inOrder(t, body, `<g class="chart-series--total">`, `<g class="chart-series--1">`)
	// The account's own change stands above its line.
	wantIn(t, body, `Past 3 months <span class="delta delta--down"><span aria-hidden="true">▼ </span>−14.7%</span>`)

	// All goes back to the first value; an unknown range is three months.
	wantIn(t, f.page("/?range=all"), `▲ </span>&#43;10.0%<span class="visually-hidden"> over the whole record</span>`)
	wantIn(t, f.page("/?range=made-up"), `aria-current="true">3M</a>`)
}

func TestTheAccountLineAddsEveryBook(t *testing.T) {
	d := func(s string) time.Time { return date(t, s) }
	m := money.MustParseMoney
	rows := []strategyRow{
		// A coin book valued on a Saturday as well.
		{Name: "coins", series: []point{{d("2026-11-13"), m("100.00")}, {d("2026-11-14"), m("110.00")}, {d("2026-11-16"), m("120.00")}}},
		// A stock book with no record on the Saturday, and one skipped.
		{Name: "stocks", series: []point{{d("2026-11-13"), m("200.00")}, {d("2026-11-16"), m("210.00")}},
			skips: []time.Time{d("2026-11-17")}},
		// A book that starts later adds nothing before it.
		{Name: "late", series: []point{{d("2026-11-16"), m("50.00")}}},
	}
	got := totalSeries(rows)
	want := []struct{ date, value string }{{"2026-11-13", "300"}, {"2026-11-14", "310"}, {"2026-11-16", "380"}}
	if len(got) != len(want) {
		t.Fatalf("totals %v, want %v", got, want)
	}
	for i, w := range want {
		if !got[i].date.Equal(d(w.date)) || !got[i].value.Decimal().Equal(m(w.value).Decimal()) {
			t.Errorf("total %d = %s on %s, want %s on %s", i, got[i].value, day(got[i].date), w.value, w.date)
		}
	}
	// A later value after the skip makes the total known again.
	rows[1].series = append(rows[1].series, point{d("2026-11-18"), m("220.00")})
	if got := totalSeries(rows); len(got) != 4 || !got[3].value.Decimal().Equal(m("390.00").Decimal()) {
		t.Errorf("totals after the book is valued again: %v", got)
	}
}

func TestTheLinesChartNeedsTwoDates(t *testing.T) {
	d0 := date(t, "2026-11-16")
	if _, ok := drawLines([]lineSeries{{Name: "a", points: []linePoint{{date: d0, bp: 0}}}}, nil, day); ok {
		t.Error("drew a chart with no dates")
	}
	d1 := date(t, "2026-11-17")
	c, ok := drawLines([]lineSeries{
		{Name: "a", points: []linePoint{{date: d0, bp: 0}, {date: d1, bp: 500}}},
		{Name: "b", points: []linePoint{{date: d0, bp: 0}, {date: d1, bp: 480}}},
	}, []time.Time{d0, d1}, day)
	if !ok || len(c.Lines) != 2 {
		t.Fatalf("chart %+v, %v", c, ok)
	}
	if c.Lines[0].Path != "M0,304L984,16" || c.Zero != 304 {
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

func TestAStrategysPageSitsUnderStrategiesInHoldings(t *testing.T) {
	tf, _ := newTradingFixture(t)
	wantIn(t, navOf(t, strategiesPath+"/example-trend", tf.page(strategiesPath+"/example-trend")), `<a href="/portfolio" aria-current="page">`)
	wantIn(t, tf.page(strategiesPath+"/example-trend"), `<a class="back-link" id="back" href="/strategies">`, `<span class="back-name">Strategies</span>`)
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
	body := f.page("/")
	wantIn(t, body, "$1,000.00")
	wantNotIn(t, body, "stock-row-pct")
	wantIn(t, f.page(strategiesPath+"/example-trend"), "<dd>Not available</dd>", "<dd>1</dd>", `<dd>0% <span class="row-meta">0 of 1 sell</span></dd>`)
}

// assignTo moves qty of the unassigned shares of symbol to strategy's book.
func (f *fixture) assignTo(strategy, symbol, qty string) {
	f.t.Helper()
	f.changeBook(func(ctx context.Context, tx *sql.Tx, bk *holdings.Book) error {
		if err := bk.Assign(strategy, symbol, money.MustParseQuantity(qty)); err != nil {
			return err
		}
		return bk.WriteMoves(ctx, tx)
	})
}

// changeBook runs change on the newest holdings and cash in one transaction.
func (f *fixture) changeBook(change func(context.Context, *sql.Tx, *holdings.Book) error) {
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
	if err := change(ctx, tx, bk); err != nil {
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
		"Holdings · 1</h2>", "6 sh", "Showing example-trend only.", `href="/strategies/example-trend"`)
	wantNotIn(t, one, "10 sh", `id="watchlist"`, `<a href="/portfolio" aria-current="true">All</a>`)

	unknown := f.page("/portfolio?book=%3Cb%3Enope")
	wantIn(t, unknown, "No strategy named &lt;b&gt;nope.", "Showing the whole portfolio instead.",
		`<a href="/portfolio" aria-current="true">All</a>`, "10 sh")
}

// A later run on the same date decides that date: valued then skipped is
// not known, skipped then valued is.
func TestTheAccountLineFollowsTheNewestRunOfADate(t *testing.T) {
	d := func(s string) time.Time { return date(t, s) }
	m := money.MustParseMoney
	rows := []strategyRow{
		{Name: "a", series: []point{{d("2026-11-13"), m("100.00")}, {d("2026-11-16"), m("110.00")}}, skips: []time.Time{d("2026-11-16")}},
		{Name: "b", series: []point{{d("2026-11-13"), m("100.00")}, {d("2026-11-16"), m("100.00")}}},
	}
	if got := totalSeries(rows); len(got) != 1 {
		t.Errorf("a's newest 16 Nov record is skipped, so 16 Nov has no total; got %d totals", len(got))
	}

	f, _ := newTradingFixture(t)
	f.bookValue("example-trend", "2026-11-13", "100.00", "100.00", "")
	f.bookValue("example-trend", "2026-11-16", "", "", "no checked close for KO")
	f.bookValueRun("after-close-retry-1", "example-trend", "2026-11-16", "110.00", "110.00", "")
	f.bookValue("example-pullback", "2026-11-13", "100.00", "100.00", "")
	f.bookValue("example-pullback", "2026-11-16", "100.00", "100.00", "")
	f.bookValueRun("after-close-retry-1", "example-pullback", "2026-11-16", "", "", "no checked close for KO")
	tx, err := f.store.Reader().Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	got, _, err := f.srv.strategyRows(context.Background(), tx, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range got {
		want := 0
		if row.Name == "example-pullback" {
			want = 1
		}
		if len(row.skips) != want {
			t.Errorf("%s skips %v, want %d", row.Name, row.skips, want)
		}
	}
}

// A strategy name with a slash or a space still links to its own page.
func TestAStrategysLinksEscapeItsName(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("..", "..", "strategy.example.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	sf, err := config.ParseStrategy(bytes.ReplaceAll(b, []byte("example-pullback"), []byte("50/50 pullback")))
	if err != nil {
		t.Fatal(err)
	}
	f := newFixtureWith(t, config.ModePaper, func(_ *fixture, cfg *Config) { cfg.Strategy = sf })
	for _, page := range []string{"/strategies", "/"} {
		m := regexp.MustCompile(`href="(/strategies/50[^"]*)"`).FindStringSubmatch(f.page(page))
		if m == nil {
			t.Fatalf("%s: no link to the strategy page", page)
		}
		if w := f.do(req{method: http.MethodGet, path: m[1]}); w.Code != http.StatusOK {
			t.Errorf("%s links to %q, which answers %d", page, m[1], w.Code)
		}
	}
}

// A strategy out of the file is still listed while its record is worth
// something, and leaves once every value of it has been set to nothing.
func TestAStrategyWhoseRecordWasHandedOnIsNotListed(t *testing.T) {
	f := newFixture(t)
	f.bookValue("unassigned", "2026-11-13", "100.00", "100.00", "")
	f.bookValue("unassigned", "2026-11-16", "100.00", "100.00", "")
	f.bookValue("test-gone", "2026-11-13", "50.00", "50.00", "")
	f.bookValue("test-gone", "2026-11-16", "", "", "no checked close for AAA")
	f.bookValueRun("crypto-close", "test-gone", "2026-11-16", "40.00", "50.00", "")
	for _, path := range []string{"/", strategiesPath} {
		wantIn(t, f.page(path), "test-gone", "Not in the file")
	}
	wantIn(t, f.page("/"), "the whole account −6.7%")

	f.bookValueRun("replaced", "test-gone", "2026-11-13", "0.00", "0.00", "")
	wantIn(t, f.page(strategiesPath), "test-gone") // one day of it is still worth something
	f.bookValueRun("replaced", "test-gone", "2026-11-16", "0.00", "0.00", "")
	for _, path := range []string{"/", strategiesPath} {
		wantNotIn(t, f.page(path), "test-gone")
	}
	wantIn(t, f.page("/"), "the whole account 0.0%")
}
