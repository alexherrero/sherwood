package web

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alexherrero/sherwood/internal/config"
	"github.com/alexherrero/sherwood/internal/money"
	"github.com/alexherrero/sherwood/internal/orders"
	"github.com/alexherrero/sherwood/internal/risk"
	"github.com/alexherrero/sherwood/internal/signals"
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
		`<a href="/stock/CRYPTO:BTC?range=5d">5D</a>`)
	if got := chartPoints(t, body); got != 3 {
		t.Errorf("the chart has %d points, want the 3 daily closes", got)
	}

	wantIn(t, f.page("/"), `id="strategy-test-coin">test-coin `+tag)
	wantNotIn(t, f.page("/"), `id="strategy-example-trend">example-trend `+tag)
	wantIn(t, f.page(strategiesPath+"/test-coin"), "<h1>test-coin "+tag)

	// A coin no strategy trades has no page.
	if w := f.do(req{method: "GET", path: "/stock/CRYPTO:ETH"}); w.Code != 404 {
		t.Errorf("GET /stock/CRYPTO:ETH = %d, want 404", w.Code)
	}
}

// coinOrder makes one of test-coin's orders at created, for the run due at
// made, going out at send, and moves it through path.
func (f *fixture) coinOrder(kind signals.Kind, price string, made, created, send time.Time, path ...orders.State) orders.Order {
	f.t.Helper()
	ctx := context.Background()
	p := money.MustParsePrice(price)
	var o orders.Order
	if err := orders.Update(ctx, f.store, func(tx *sql.Tx) error {
		var err error
		o, _, err = orders.Create(ctx, tx, orders.New{Strategy: "test-coin", Symbol: "CRYPTO:BTC", Date: send, Kind: kind,
			Quantity: money.MustParseQuantity("0.002"), Price: &p, Reason: "Made-up rule", StrategyHash: strings.Repeat("a", 64),
			Run: &made, SendAt: &send}, orders.Proposer, created)
		for _, to := range path {
			if err != nil {
				return err
			}
			o, err = orders.Move(ctx, tx, o.ID, orders.Change{To: to, Actor: orders.Risk, At: created, Reason: "Test."})
		}
		return err
	}); err != nil {
		f.t.Fatal(err)
	}
	return o
}

func (f *fixture) coinFill(id int64, price string, when time.Time) {
	f.t.Helper()
	if err := orders.Update(context.Background(), f.store, func(tx *sql.Tx) error {
		_, _, err := orders.RecordFill(context.Background(), tx, id, orders.NewFill{Date: when, Quantity: money.MustParseQuantity("0.002"),
			Price: money.MustParsePrice(price), Reason: "Test.", Actor: orders.Broker, At: when})
		return err
	}); err != nil {
		f.t.Fatal(err)
	}
}

// The approval card of a coin's order measures the daily loss as the run that
// made it did: from the calendar day before that run, even once a later close
// is in, with what was bought since that close at the price paid. A coin its
// stop has sold counts as a protective sell.
func TestACoinsApprovalIsMeasuredFromTheDayBeforeItsRun(t *testing.T) {
	f := newFixtureWith(t, config.ModePaper, func(_ *fixture, cfg *Config) { cfg.Strategy = coinStrategy(t) })
	for _, d := range []struct{ date, close string }{
		{"2026-11-13", "50000.00"}, {"2026-11-14", "51000.00"}, {"2026-11-15", "52000.00"}, {"2026-11-16", "53000.00"},
	} {
		f.recordCoinClose(d.date, "CRYPTO:BTC", d.close)
	}
	// Bought just before and just after Saturday's close, at 19:00 ET.
	sent := []orders.State{orders.AwaitingApproval, orders.Approved, orders.Submitted, orders.Accepted}
	early := f.coinOrder(signals.KindBuy, "52000.00", at(t, "2026-11-14T15:50:00-05:00"), at(t, "2026-11-14T15:50:00-05:00"), at(t, "2026-11-14T15:55:00-05:00"), sent...)
	f.coinFill(early.ID, "50500.00", at(t, "2026-11-14T18:59:00-05:00"))
	late := f.coinOrder(signals.KindAdd, "52000.00", at(t, "2026-11-14T15:50:00-05:00"), at(t, "2026-11-14T15:50:00-05:00"), at(t, "2026-11-14T15:55:00-05:00"), sent...)
	f.coinFill(late.ID, "51500.00", at(t, "2026-11-14T19:00:00-05:00"))
	// Sunday's last run comes late, after midnight. Its price fell through the
	// stop on one lot, and that sell, Sunday's, fills on Monday.
	due, ran := at(t, "2026-11-15T16:00:00-05:00"), at(t, "2026-11-16T00:30:00-05:00")
	if _, err := f.store.Writer().Exec(`INSERT INTO run_prices (strategy, trading_date, run_at, symbol, primary_source, primary_price,
		check_source, check_price, status, detail, held, recorded_at)
		VALUES ('test-coin', '2026-11-15', ?, 'CRYPTO:BTC', 'primary', '50500.00', 'check', '50500.00', 'agreed', '', 1, ?)`,
		store.FormatTime(due), store.FormatTime(ran)); err != nil {
		t.Fatal(err)
	}
	stop := f.coinOrder(signals.KindStopSell, "50000.00", due, ran, due, orders.Approved, orders.Submitted, orders.Accepted)
	f.coinFill(stop.ID, "50100.00", at(t, "2026-11-16T00:35:00-05:00"))
	f.coinOrder(signals.KindSell, "50000.00", due, ran, at(t, "2026-11-16T09:20:00-05:00"), orders.AwaitingApproval)
	f.setNow(t, "2026-11-16 00:40")
	f.page("/approvals")
	_, snap := f.checker.last(t)
	if got := snap.PriorCloses["CRYPTO:BTC"].String(); got != "51000.00" {
		t.Errorf("the prior close is %s, want Saturday's 51000.00", got)
	}
	got := snap.Books["test-coin"].Bought["CRYPTO:BTC"]
	if len(got) != 1 || got[0].Quantity.String() != "0.002" || got[0].Price.String() != "51500.00" {
		t.Errorf("bought since: %+v, want the lot filled after the close", got)
	}
	if len(snap.DayOrders) != 1 || snap.DayOrders[0].Kind != risk.ProtectiveSell {
		t.Errorf("day orders %+v, want the stop's sell", snap.DayOrders)
	}
}
