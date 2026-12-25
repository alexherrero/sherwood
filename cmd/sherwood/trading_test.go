package main

import (
	"context"
	"database/sql"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alexherrero/sherwood/internal/clock"
	"github.com/alexherrero/sherwood/internal/config"
	"github.com/alexherrero/sherwood/internal/halt"
	"github.com/alexherrero/sherwood/internal/holdings"
	"github.com/alexherrero/sherwood/internal/holdings/holdingstest"
	"github.com/alexherrero/sherwood/internal/logging/loggingtest"
	"github.com/alexherrero/sherwood/internal/money"
	"github.com/alexherrero/sherwood/internal/notify/notifytest"
	"github.com/alexherrero/sherwood/internal/orders"
	"github.com/alexherrero/sherwood/internal/scheduler"
	"github.com/alexherrero/sherwood/internal/signals"
	"github.com/alexherrero/sherwood/internal/store"
)

// Every symbol, price and amount below is made up.

func TestTheSendJobSkipsAPassedSessionAndRunsToday(t *testing.T) {
	ctx := context.Background()
	now := at(t, "2026-11-24", 9, 0)
	s, err := store.Open(ctx, filepath.Join(t.TempDir(), "sherwood.db"), now)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	log, out := loggingtest.New(t)
	clk := clock.NewFake(now)
	sw, err := halt.New(halt.Config{Store: s, Clock: clk, Notifier: &notifytest.Fake{}, Logger: log})
	if err != nil {
		t.Fatal(err)
	}
	sched, err := scheduler.New(scheduler.Config{Store: s, Clock: clk, Calendar: clock.NYSE(), Logger: log, CatchUpDays: 2})
	if err != nil {
		t.Fatal(err)
	}
	tr, err := registerTrading(ctx, env{clock: clk}, sched, config.ModePaper, acStrategy(t), s, sw, log, nil, "")
	if err != nil || tr.paper == nil || tr.exec == nil {
		t.Fatalf("registerTrading = %+v, %v", tr, err)
	}
	clk.Set(at(t, "2026-11-24", 9, 35))
	if err := sched.RunDue(ctx); err != nil {
		t.Fatal(err)
	}
	h := &acHarness{store: s}
	got := h.strings(t, `SELECT trading_date || ' ' || outcome || ' ' || detail FROM job_runs WHERE job_name = ? ORDER BY id`, sendJob)
	want := []string{
		"2026-11-23 skipped this session has passed, so nothing was sent",
		"2026-11-24 succeeded ",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("send runs:\n got %q\nwant %q", got, want)
	}
	if !strings.Contains(out.String(), "0 sent, 0 of the session's approved automatically, 0 blocked by the risk check") {
		t.Errorf("no summary logged:\n%s", out.String())
	}
	got = h.strings(t, `SELECT trading_date || ' ' || outcome || ' ' || detail FROM job_runs WHERE job_name = ? ORDER BY id`, reconcileJob)
	want = []string{
		"2026-11-23 skipped this morning has passed; the next reconciliation compares the records as they are then",
		"2026-11-24 succeeded ",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("reconcile runs:\n got %q\nwant %q", got, want)
	}
	if !strings.Contains(out.String(), "reconciled with the broker") {
		t.Errorf("no reconciliation logged:\n%s", out.String())
	}
}

func TestTheAfterCloseSettlesPaperFillsBeforeTheRules(t *testing.T) {
	ctx := context.Background()
	h := newAC(t, at(t, "2026-11-23", 9, 0), 1)
	if _, _, err := holdings.Record(ctx, h.store, holdings.Snapshot{Source: holdings.SourceImport,
		AsOf: at(t, "2026-11-20", 16, 0), Cash: money.MustParseMoney("1000.00")}); err != nil {
		t.Fatal(err)
	}
	holdingstest.Own(t, h.store, "test-breakout")
	// A buy of BBB sent at 09:35, resting until the close; BBB opens at
	// 10.00, below its limit.
	limit := money.MustParsePrice("10.50")
	var buy orders.Order
	err := orders.Update(ctx, h.store, func(tx *sql.Tx) error {
		o, _, err := orders.Create(ctx, tx, orders.New{Strategy: "test-breakout", Symbol: "BBB",
			Date: day(t, "2026-11-23"), Kind: signals.KindBuy, Quantity: money.MustParseQuantity("3"), Price: &limit,
			Reason: "breakout: made up", StrategyHash: acStrategy(t).Hash}, orders.Proposer, at(t, "2026-11-23", 9, 0))
		for _, to := range []orders.State{orders.AwaitingApproval, orders.Approved, orders.Submitted, orders.Accepted} {
			if err != nil {
				return err
			}
			o, err = orders.Move(ctx, tx, o.ID, orders.Change{To: to, Actor: orders.Execution, Reason: "test",
				At: at(t, "2026-11-23", 9, 35)})
		}
		buy = o
		return err
	})
	if err != nil {
		t.Fatal(err)
	}

	h.runAt(t, at(t, "2026-11-23", 16, 30))
	got, err := orders.Get(ctx, h.store.Reader(), buy.ID)
	if err != nil || got.State != orders.Filled {
		t.Fatalf("buy is %s, %v, want filled", got.State, err)
	}
	// The successful attempt ends with a reconciliation, which agrees.
	if !strings.Contains(h.logs.String(), "reconciled with the broker") {
		t.Errorf("no reconciliation after the close:\n%s", h.logs.String())
	}
	if st, err := halt.Active(ctx, h.store.Reader()); err != nil || st.On() {
		t.Errorf("halts = %+v, %v; want none", st, err)
	}
	set, err := holdings.Current(ctx, h.store.Reader())
	if err != nil {
		t.Fatal(err)
	}
	bbb, ok := set.Find("BBB")
	if !ok || bbb.Quantity.String() != "3" || set.Source != holdings.SourceFills {
		t.Fatalf("holdings %+v, want 3 BBB from fills", set)
	}
	// The rules saw the new holding: it has a suggestion, with the fixed
	// stop 10% under its cost of 10.00.
	stops := h.strings(t, `SELECT symbol || ' ' || stop FROM holding_suggestions WHERE trading_date = '2026-11-23'`)
	if strings.Join(stops, ",") != "BBB 9.00" {
		t.Errorf("suggestions %q, want BBB with a stop of 9.00", stops)
	}
	for _, line := range []string{`"msg":"paper order filled"`, `"amount":"1000.00"`} {
		if !strings.Contains(h.logs.String(), line) {
			t.Errorf("log lacks %s:\n%s", line, h.logs.String())
		}
	}
}

// A half day's run is tried again after a coin traded, and fails once the
// fills are recorded. The next attempt has nothing left to settle, and still
// sees the stock just bought, so it gets its protective stop.
func TestARunTriedAgainAfterItsSettlementSeesTheNewHolding(t *testing.T) {
	const friday = "2026-11-27" // stocks close at 13:00
	ctx := context.Background()
	h := newAC(t, at(t, friday, 9, 0), 1)
	if _, _, err := holdings.Record(ctx, h.store, holdings.Snapshot{Source: holdings.SourcePaper,
		AsOf: at(t, "2026-11-25", 16, 0), Cash: money.MustParseMoney("1000.00")}); err != nil {
		t.Fatal(err)
	}
	holdingstest.Own(t, h.store, "test-breakout")
	limit := money.MustParsePrice("10.50")
	err := orders.Update(ctx, h.store, func(tx *sql.Tx) error {
		o, _, err := orders.Create(ctx, tx, orders.New{Strategy: "test-breakout", Symbol: "BBB", Date: day(t, friday),
			Kind: signals.KindBuy, Quantity: money.MustParseQuantity("3"), Price: &limit, Reason: "breakout: made up",
			StrategyHash: h.strategy.Hash}, orders.Proposer, at(t, friday, 9, 0))
		for _, to := range []orders.State{orders.AwaitingApproval, orders.Approved, orders.Submitted, orders.Accepted} {
			if err != nil {
				return err
			}
			o, err = orders.Move(ctx, tx, o.ID, orders.Change{To: to, Actor: orders.Execution, Reason: "test", At: at(t, friday, 9, 35)})
		}
		if err != nil {
			return err
		}
		// The coin's record, later than the time the run reads holdings as of.
		bk, err := holdings.ReadBook(ctx, tx)
		if err != nil {
			return err
		}
		bk.Buy("test-breakout", "CRYPTO:BTC", money.MustParseQuantity("0.001"), money.MustParsePrice("50000.00"), day(t, friday))
		_, _, err = bk.Write(ctx, tx, holdings.SourceFills, at(t, friday, 17, 0))
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	exec := func(q string) {
		t.Helper()
		if _, err := h.store.Writer().Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	exec(`CREATE TRIGGER fail_once BEFORE INSERT ON holding_suggestions BEGIN SELECT RAISE(ABORT, 'made up'); END`)
	h.clock.Set(at(t, friday, 17, 30))
	h.runAt(t, at(t, friday, 17, 30))
	exec(`DROP TRIGGER fail_once`)
	h.runAt(t, at(t, friday, 18, 0))

	if got := h.strings(t, `SELECT job_name || ' ' || outcome FROM job_runs WHERE job_name LIKE 'after-close%' ORDER BY id`); strings.Join(got, ",") != "after-close failed,after-close-retry-1 succeeded" {
		t.Fatalf("runs %q", got)
	}
	if n := h.strings(t, `SELECT count(*) FROM fills`); n[0] != "1" {
		t.Errorf("%s fills, want 1", n[0])
	}
	if got := h.strings(t, `SELECT symbol || ' ' || stop FROM holding_suggestions WHERE symbol = 'BBB'`); strings.Join(got, ",") != "BBB 9.00" {
		t.Errorf("suggestions %q, want BBB with a stop of 9.00", got)
	}
}
