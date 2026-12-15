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

// A coin has no resting stop at the broker. At a run whose checked price is
// at or below the holding's stop, the stop rules make a protective sell: a
// limit sell the buy limit margin under the run price, approved without
// you and sent at that same run, on a Saturday as on any day. The paper
// broker fills it at the next run's price, in the coin's fractional
// quantity, with the fee table's fee. Every price and amount is made up.
func TestACoinsStopIsCheckedAtEachRunAndSellsAtOnce(t *testing.T) {
	sat := at(t, "2026-11-28", 9, 25)
	strategy := cryptoStrategy(t)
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
	// The crypto close job's check of Friday's UTC day: the close the paper
	// account is valued at.
	for d := day(t, "2026-11-20"); !d.After(day(t, "2026-11-27")); d = d.AddDate(0, 0, 1) {
		b := pricestest.Bar("CRYPTO:BTC", d.Format(clock.DateLayout), "50000.00", "50000.00", "50000.00", "50000.00", 10)
		h.primary.Add(b)
		h.check.Add(b)
	}
	f := &prices.Fetcher{Primary: h.primary, Check: h.check, Clock: clock.NewFake(sat.Add(-time.Hour)),
		Calendar: clock.NYSE(), Store: h.store, Log: log, HistoryDays: 5}
	if _, err := f.FetchCryptoDay(context.Background(), day(t, "2026-11-27"), prices.Stocks{Watched: []string{"CRYPTO:BTC"}},
		strategy.Limits.PriceCrossCheckTolerance); err != nil {
		t.Fatal(err)
	}
	if _, _, err := holdings.Record(context.Background(), h.store, holdings.Snapshot{Source: holdings.SourceImport,
		AsOf: sat.Add(-2 * time.Hour), Cash: money.MustParseMoney("1000.00"),
		Holdings: []holdings.Holding{{Symbol: "CRYPTO:BTC", Quantity: money.MustParseQuantity("0.00234567"),
			AverageCost: money.MustParseMoney("50000.00"), Opened: day(t, "2026-11-20")}}}); err != nil {
		t.Fatal(err)
	}
	holdingstest.Own(t, h.store, "test-coin")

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
