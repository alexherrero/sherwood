package main

import (
	"context"
	"database/sql"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/alexherrero/sherwood/internal/clock"
	"github.com/alexherrero/sherwood/internal/config"
	"github.com/alexherrero/sherwood/internal/execution"
	"github.com/alexherrero/sherwood/internal/halt"
	"github.com/alexherrero/sherwood/internal/holdings"
	"github.com/alexherrero/sherwood/internal/holdings/holdingstest"
	"github.com/alexherrero/sherwood/internal/logging/loggingtest"
	"github.com/alexherrero/sherwood/internal/money"
	"github.com/alexherrero/sherwood/internal/orders"
	"github.com/alexherrero/sherwood/internal/prices"
	"github.com/alexherrero/sherwood/internal/prices/pricestest"
	"github.com/alexherrero/sherwood/internal/risk"
)

// quoting is a fake price source that gives daily bars and current prices.
type quoting struct {
	*pricestest.Source
	q *pricestest.Quoter
}

func (s quoting) Quote(ctx context.Context, sym string) (prices.Quote, error) {
	return s.q.Quote(ctx, sym)
}

// runsHarness is the after-close harness with test-breakout running at
// 10:00 and 16:00 ET on its own schedule, both fake sources giving current
// prices. Every price and amount is made up.
type runsHarness struct {
	*acHarness
	pq, cq  *pricestest.Quoter
	runLogs *loggingtest.Output
}

func newRuns(t *testing.T, now time.Time, catchUpDays int) *runsHarness {
	t.Helper()
	strategy := acStrategyWith(t, "    runs: [\"10:00\", \"16:00\"]\n")
	h := &runsHarness{acHarness: newACWith(t, now, catchUpDays, strategy),
		pq: pricestest.NewQuoter("primary"), cq: pricestest.NewQuoter("cross")}
	log, out := loggingtest.New(t)
	h.runLogs = out
	// The daily bars the runs read: the after-close job's fetch of the
	// trading days before.
	f := &prices.Fetcher{Primary: h.primary, Check: h.check, Clock: clock.NewFake(at(t, "2026-11-23", 17, 0)),
		Calendar: clock.NYSE(), Store: h.store, Log: log, HistoryDays: 25}
	if _, err := f.FetchDay(context.Background(), day(t, "2026-11-23"), prices.Stocks{Watched: acSymbols},
		strategy.Limits.PriceCrossCheckTolerance); err != nil {
		t.Fatal(err)
	}
	ex, err := execution.New(execution.Config{Store: h.store, Clock: h.clock, Calendar: clock.NYSE(), Adapter: h.paper,
		Checker: risk.Standard{}, Switch: h.halts, Strategy: strategy, Logger: log})
	if err != nil {
		t.Fatal(err)
	}
	a := &afterClose{store: h.store, clock: h.clock, calendar: clock.NYSE(), log: log, strategy: strategy, mode: config.ModePaper,
		halts: h.halts, alerts: h.alerts, paper: h.paper, exec: ex,
		primary: quoting{h.primary, h.pq}, check: quoting{h.check, h.cq}}
	if err := a.registerRuns(h.sched); err != nil {
		t.Fatal(err)
	}
	return h
}

// quote sets both sources' current price of each symbol, a minute before
// the run at at.
func (h *runsHarness) quote(at time.Time, pairs ...string) {
	for i := 0; i+1 < len(pairs); i += 2 {
		sym, price := pairs[i], pairs[i+1]
		h.pq.Set(sym, price, at.Add(-time.Minute))
		h.cq.Set(sym, price, at.Add(-time.Minute))
	}
}

// fund records made-up cash, all of it test-breakout's, before the 24th's
// first run.
func (h *runsHarness) fund(t *testing.T, held ...holdings.Holding) {
	t.Helper()
	if _, _, err := holdings.Record(context.Background(), h.store, holdings.Snapshot{Source: holdings.SourceImport,
		AsOf: at(t, "2026-11-24", 8, 0), Holdings: held, Cash: money.MustParseMoney("1000.00")}); err != nil {
		t.Fatal(err)
	}
	holdingstest.Own(t, h.store, "test-breakout")
}

func (h *runsHarness) runJobs(t *testing.T) []string {
	return h.strings(t, `SELECT job_name || ' ' || trading_date || ' ' || outcome FROM job_runs
		WHERE job_name LIKE 'strategy-run:%' ORDER BY id`)
}

// orderLines is "date symbol kind type state send" per order, oldest first.
func (h *runsHarness) orderLines(t *testing.T) []string {
	return h.strings(t, `SELECT trading_date || ' ' || symbol || ' ' || kind || ' ' || order_type || ' ' || state || ' ' ||
		ifnull(send_at, '-') FROM orders ORDER BY id`)
}

// A scheduled strategy runs at its own times: each run checks its prices,
// is recorded like the after-close job, and makes orders that go out at
// the next run, where the paper broker fills them against that run's price.
// The after-close job no longer evaluates it.
func TestAScheduledStrategyRunsAndSendsOnItsOwnHours(t *testing.T) {
	h := newRuns(t, at(t, "2026-11-24", 9, 0), 1)
	h.fund(t)

	// 10:00: AAA's run price breaks out above its daily highs.
	h.quote(at(t, "2026-11-24", 10, 0), "AAA", "11.00", "BBB", "10.00")
	h.runAt(t, at(t, "2026-11-24", 10, 0))
	if got, want := h.orderLines(t), []string{"2026-11-24 AAA buy day_limit_buy awaiting_approval 2026-11-24T21:00:00.000000000Z"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("orders after 10:00 %q, want %q\n%s", got, want, h.runLogs.String())
	}
	runs := h.runs(t)
	last := runs[len(runs)-1]
	if last.job != "strategy-run:test-breakout@10:00" || last.outcome != "succeeded" || len(last.hash) != 64 {
		t.Errorf("run recorded as %+v", last)
	}
	if got := h.strings(t, `SELECT symbol || ' ' || status FROM run_prices ORDER BY symbol`); !reflect.DeepEqual(got, []string{"AAA agreed", "BBB agreed"}) {
		t.Errorf("run prices %q", got)
	}

	// You approve it; at 16:00 it goes out, after the close: extended hours.
	approve(t, h.acHarness, 1)
	h.quote(at(t, "2026-11-24", 16, 0), "AAA", "11.05", "BBB", "10.00")
	h.runAt(t, at(t, "2026-11-24", 16, 0))
	if got := h.strings(t, `SELECT state FROM orders WHERE id = 1`); got[0] != "accepted" {
		t.Fatalf("the approved buy is %s at 16:00\n%s", got[0], h.runLogs.String())
	}

	// The after-close job runs for the date but evaluates only strategies
	// without runs: no signal of its own for test-breakout.
	h.runAt(t, at(t, "2026-11-24", 16, 30))
	if got := h.strings(t, `SELECT count(*) FROM signals WHERE trading_date = '2026-11-24'`); got[0] != "1" {
		t.Errorf("%s signals for the 24th, want the 10:00 run's one", got[0])
	}

	// 10:00 on the 25th: the paper broker fills the buy at the run price,
	// at or below its 11.11 limit.
	h.quote(at(t, "2026-11-25", 10, 0), "AAA", "11.02", "BBB", "10.00")
	h.runAt(t, at(t, "2026-11-25", 10, 0))
	if got := h.strings(t, `SELECT state || ' ' || (SELECT price FROM fills WHERE order_id = 1) FROM orders WHERE id = 1`); got[0] != "filled 11.02" {
		t.Errorf("the buy is %q at the next run, want filled at 11.02", got[0])
	}
	if got := h.runJobs(t); !reflect.DeepEqual(got, []string{
		"strategy-run:test-breakout@10:00 2026-11-24 succeeded",
		"strategy-run:test-breakout@16:00 2026-11-24 succeeded",
		"strategy-run:test-breakout@10:00 2026-11-25 succeeded",
	}) {
		t.Errorf("runs %q", got)
	}
}

// approve approves order id as you would.
func approve(t *testing.T, h *acHarness, id int64) {
	t.Helper()
	err := orders.Update(context.Background(), h.store, func(tx *sql.Tx) error {
		_, err := orders.Move(context.Background(), tx, id, orders.Change{To: orders.Approved, Actor: orders.Operator,
			Reason: "test approval", At: h.clock.Now()})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

// After downtime the runs catch up in order, but only the latest due run
// works: the earlier ones are skipped because a later run has come, so no
// order is made for a window that has passed.
func TestScheduledRunsCatchUpWithoutSendingIntoALaterWindow(t *testing.T) {
	h := newRuns(t, at(t, "2026-11-24", 9, 0), 2)
	h.fund(t)
	h.quote(at(t, "2026-11-25", 12, 0), "AAA", "11.00", "BBB", "10.00")
	h.runAt(t, at(t, "2026-11-25", 12, 0))
	if got, want := h.runJobs(t), []string{
		"strategy-run:test-breakout@10:00 2026-11-24 skipped",
		"strategy-run:test-breakout@16:00 2026-11-24 skipped",
		"strategy-run:test-breakout@10:00 2026-11-25 succeeded",
	}; !reflect.DeepEqual(got, want) {
		t.Fatalf("runs %q, want %q", got, want)
	}
	if got := h.strings(t, `SELECT detail FROM job_runs WHERE job_name = 'strategy-run:test-breakout@10:00' AND trading_date = '2026-11-24'`); !strings.Contains(got[0], "a later run of test-breakout") {
		t.Errorf("skip detail %q", got[0])
	}
	// Every order made goes out at the 25th's 16:00 run, still ahead.
	for _, line := range h.orderLines(t) {
		if !strings.HasSuffix(line, "2026-11-25T21:00:00.000000000Z") {
			t.Errorf("order %q goes out outside the next run", line)
		}
	}
}

// A held stock whose sources disagree at a run halts trading with cause
// price_disagreement, and gets no signals.
func TestARunHaltsOnADisagreementOverAHeldStock(t *testing.T) {
	h := newRuns(t, at(t, "2026-11-24", 9, 0), 1)
	h.fund(t, holdings.Holding{Symbol: "BBB", Quantity: money.MustParseQuantity("5"),
		AverageCost: money.MustParseMoney("10.00"), Opened: day(t, "2026-11-02")})
	runAt := at(t, "2026-11-24", 10, 0)
	h.quote(runAt, "AAA", "10.00")
	h.pq.Set("BBB", "10.00", runAt.Add(-time.Minute))
	h.cq.Set("BBB", "11.00", runAt.Add(-time.Minute))
	h.runAt(t, runAt)
	st, err := halt.Active(context.Background(), h.store.Reader())
	if err != nil {
		t.Fatal(err)
	}
	if !st.Has(halt.PriceDisagreement) {
		t.Fatalf("no price_disagreement halt\n%s", h.runLogs.String())
	}
	if got := h.strings(t, `SELECT symbol || ' ' || status FROM run_prices WHERE symbol = 'BBB'`); got[0] != "BBB disagreed" {
		t.Errorf("BBB's run price %q", got[0])
	}
}
