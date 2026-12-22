package main

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/alexherrero/sherwood/internal/clock"
	"github.com/alexherrero/sherwood/internal/config"
	"github.com/alexherrero/sherwood/internal/execution"
	"github.com/alexherrero/sherwood/internal/holdings"
	"github.com/alexherrero/sherwood/internal/holdings/holdingstest"
	"github.com/alexherrero/sherwood/internal/logging/loggingtest"
	"github.com/alexherrero/sherwood/internal/money"
	"github.com/alexherrero/sherwood/internal/prices"
	"github.com/alexherrero/sherwood/internal/prices/pricestest"
	"github.com/alexherrero/sherwood/internal/risk"
)

// cryptoStrategy is the example file's limits with one strategy that holds
// BTC, runs every day at 09:25 and 15:55 ET, and stops out 10% under cost.
func cryptoStrategy(t *testing.T) *config.Strategy {
	t.Helper()
	head, _, ok := strings.Cut(readRepoFile(t, "strategy.example.yaml"), "\nwatchlist:\n")
	if !ok {
		t.Fatal("the example file has no watchlist block")
	}
	s, err := config.ParseStrategy([]byte(head + `
watchlist:
  - AAA
sectors:
  AAA: sector-a
strategies:
  - name: test-coin
    capital: "500.00"
    stocks: [CRYPTO:BTC]
    runs: ["09:25", "15:55"]
    days: every_day
    paper_only: true
    limits:
      max_holdings: 20
      max_stock_share: 0.50
    rules:
      - type: breakout
        settings:
          days: 2
          exit_days: 2
      - type: fixed_stop
        settings:
          distance: 0.10
      - type: size_fixed_amount
        settings:
          amount: "100.00"
`))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// newCrypto is a runs harness for strategy's test-coin, an hour before the
// Saturday run at sat: Friday's BTC close is checked at 50000.00, and
// test-coin owns 1000.00 of cash and held.
func newCrypto(t *testing.T, strategy *config.Strategy, sat time.Time, held ...holdings.Holding) *runsHarness {
	t.Helper()
	h := &runsHarness{acHarness: newACWith(t, sat.Add(-time.Hour), 1, strategy),
		pq: pricestest.NewQuoter("primary"), cq: pricestest.NewQuoter("cross")}
	log, out := loggingtest.New(t)
	h.runLogs = out
	ex, err := execution.New(execution.Config{Store: h.store, Clock: h.clock, Calendar: clock.NYSE(), Adapter: h.paper,
		Checker: risk.Standard{}, Switch: h.halts, Strategy: strategy, Logger: log})
	if err != nil {
		t.Fatal(err)
	}
	a := &afterClose{store: h.store, clock: h.clock, calendar: clock.NYSE(), log: log, strategy: strategy,
		halts: h.halts, alerts: h.alerts, paper: h.paper, exec: ex,
		primary: quoting{h.primary, h.pq}, check: quoting{h.check, h.cq}}
	if err := a.registerRuns(h.sched); err != nil {
		t.Fatal(err)
	}
	// Friday's close is the close the paper account is valued at.
	for d := day(t, "2026-11-20"); !d.After(day(t, "2026-11-27")); d = d.AddDate(0, 0, 1) {
		h.cryptoClose(t, strategy, d.Format(clock.DateLayout), "50000.00")
	}
	if _, _, err := holdings.Record(context.Background(), h.store, holdings.Snapshot{Source: holdings.SourceImport,
		AsOf: sat.Add(-2 * time.Hour), Cash: money.MustParseMoney("1000.00"),
		Holdings: held}); err != nil {
		t.Fatal(err)
	}
	holdingstest.Own(t, h.store, "test-coin")
	return h
}

// cryptoClose is the crypto close job's check of BTC's close on the UTC day
// date, which both sources give as price.
func (h *runsHarness) cryptoClose(t *testing.T, strategy *config.Strategy, date, price string) {
	t.Helper()
	b := pricestest.Bar("CRYPTO:BTC", date, price, price, price, price, 10)
	h.primary.Add(b)
	h.check.Add(b)
	log, _ := loggingtest.New(t)
	f := &prices.Fetcher{Primary: h.primary, Check: h.check, Clock: h.clock,
		Calendar: clock.NYSE(), Store: h.store, Log: log, HistoryDays: 5}
	if _, err := f.FetchCryptoDay(context.Background(), day(t, date), prices.Stocks{Watched: []string{"CRYPTO:BTC"}},
		strategy.Limits.PriceCrossCheckTolerance); err != nil {
		t.Fatal(err)
	}
}

// A coin has no resting stop at the broker. At a run whose checked price is
// at or below the holding's stop, the stop rules make a protective sell: a
// limit sell the buy limit margin under the run price, approved without
// you and sent at that same run, on a Saturday as on any day. The paper
// broker fills it at the next run's price, in the coin's fractional
// quantity, with the fee table's fee. Every price and amount is made up.
func TestACoinsStopIsCheckedAtEachRunAndSellsAtOnce(t *testing.T) {
	sat := at(t, "2026-11-28", 9, 25)
	h := newCrypto(t, cryptoStrategy(t), sat, holdings.Holding{Symbol: "CRYPTO:BTC", Quantity: money.MustParseQuantity("0.00234567"),
		AverageCost: money.MustParseMoney("50000.00"), Opened: day(t, "2026-11-20")})

	// 09:25 Saturday: BTC's run price of 40000.00 is under the 45000.00 stop.
	h.quote(sat, "CRYPTO:BTC", "40000.00")
	h.runAt(t, sat)
	want := []string{"2026-11-28 CRYPTO:BTC stop_sell limit_sell accepted 2026-11-28T14:25:00.000000000Z"}
	if got := h.orderLines(t); !reflect.DeepEqual(got, want) {
		t.Fatalf("orders after the Saturday run %q, want %q\n%s\n%s\n%v", got, want, h.runLogs.String(), h.logs.String(), h.runs(t))
	}
	// 40000.00 less the example's 1% margin.
	if got := h.strings(t, `SELECT price || ' ' || quantity FROM orders WHERE id = 1`); got[0] != "39600.00 0.00234567" {
		t.Errorf("the protective sell is %s", got[0])
	}
	if got := h.strings(t, `SELECT count(*) FROM order_history WHERE order_id = 1 AND to_state = 'awaiting_approval'`); got[0] != "0" {
		t.Error("the protective sell waited for approval")
	}

	// 15:55: the paper broker fills it at the run price, above its limit,
	// charged at the first tier's standard 0.95%.
	h.quote(at(t, "2026-11-28", 15, 55), "CRYPTO:BTC", "40100.00")
	h.runAt(t, at(t, "2026-11-28", 15, 55))
	// 0.00234567 × 40100.00 = 94.061367; 0.95% of it is 0.89358..., so 0.89.
	if got := h.strings(t, `SELECT o.state || ' ' || f.price || ' ' || f.quantity || ' ' || f.fee
		FROM orders o JOIN fills f ON f.order_id = o.id WHERE o.id = 1`); len(got) != 1 || got[0] != "filled 40100.00 0.00234567 0.89" {
		t.Errorf("the protective sell at the next run: %q\n%s", got, h.runLogs.String())
	}
	// Friday's 15:55 run, missed before the test's start, is skipped: the
	// Saturday run had come. Every run is on the calendar date.
	if got := h.runJobs(t); !reflect.DeepEqual(got, []string{
		"strategy-run:test-coin@15:55 2026-11-27 skipped",
		"strategy-run:test-coin@09:25 2026-11-28 succeeded",
		"strategy-run:test-coin@15:55 2026-11-28 succeeded",
	}) {
		t.Errorf("runs %q", got)
	}
}

// A coin can never be on the watchlist, so a strategy buys it from its own
// list: the 15:50 run's buy passes the risk check, waits for approval, passes
// it again when the 15:55 run sends it, and fills at 16:00. The next morning
// it is sold, and that afternoon bought again: the rule against buying and
// selling in one day is for stocks. Every price and amount is made up.
func TestACoinIsBoughtSoldAndBoughtAgainOvernight(t *testing.T) {
	head, _, ok := strings.Cut(readRepoFile(t, "strategy.example.yaml"), "\nwatchlist:\n")
	if !ok {
		t.Fatal("the example file has no watchlist block")
	}
	strategy, err := config.ParseStrategy([]byte(head + `
watchlist: [AAA]
sectors: {AAA: sector-a}
strategies:
  - name: test-coin
    capital: "1000.00"
    stocks: [CRYPTO:BTC]
    runs: ["09:20", "09:25", "09:30", "15:50", "15:55", "16:00"]
    days: every_day
    paper_only: true
    limits: {max_holdings: 1, max_stock_share: 0.50, max_sector_share: 1}
    rules:
      - type: overnight_hold
        settings: {buy_at: "15:50", sell_at: "09:20"}
      - type: size_fixed_amount
        settings: {amount: "100.00"}
`))
	if err != nil {
		t.Fatal(err)
	}
	h := newCrypto(t, strategy, at(t, "2026-11-28", 15, 50))
	run := func(date string, hour, minute int, price string) {
		t.Helper()
		when := at(t, date, hour, minute)
		h.quote(when, "CRYPTO:BTC", price)
		h.runAt(t, when)
	}
	check := func(step string, want ...string) {
		t.Helper()
		got := h.strings(t, `SELECT trading_date || ' ' || kind || ' ' || state FROM orders ORDER BY id`)
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("%s: orders %q, want %q\n%q", step, got, want, h.strings(t, `SELECT ifnull(reason, '') FROM order_history ORDER BY id`))
		}
	}

	run("2026-11-28", 15, 50, "50000.00")
	check("Saturday 15:50", "2026-11-28 buy awaiting_approval")
	approve(t, h.acHarness, 1)
	run("2026-11-28", 15, 55, "50050.00")
	check("Saturday 15:55", "2026-11-28 buy accepted")
	run("2026-11-28", 16, 0, "50100.00")
	check("Saturday 16:00", "2026-11-28 buy filled")
	// The crypto close job checks Saturday's UTC day that evening.
	h.clock.Set(at(t, "2026-11-28", 20, 15))
	h.cryptoClose(t, strategy, "2026-11-28", "50100.00")

	run("2026-11-29", 9, 20, "50200.00")
	check("Sunday 09:20", "2026-11-28 buy filled", "2026-11-29 sell awaiting_approval")
	approve(t, h.acHarness, 2)
	run("2026-11-29", 9, 25, "50200.00")
	run("2026-11-29", 9, 30, "50200.00")
	check("Sunday 09:30", "2026-11-28 buy filled", "2026-11-29 sell filled")

	run("2026-11-29", 15, 50, "50300.00")
	check("Sunday 15:50", "2026-11-28 buy filled", "2026-11-29 sell filled", "2026-11-29 buy awaiting_approval")
	approve(t, h.acHarness, 3)
	run("2026-11-29", 15, 55, "50300.00")
	run("2026-11-29", 16, 0, "50300.00")
	check("Sunday 16:00", "2026-11-28 buy filled", "2026-11-29 sell filled", "2026-11-29 buy filled")
}
