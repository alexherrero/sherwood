package proposal

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/alexherrero/sherwood/internal/clock"
	"github.com/alexherrero/sherwood/internal/money"
	"github.com/alexherrero/sherwood/internal/orders"
	"github.com/alexherrero/sherwood/internal/prices"
	"github.com/alexherrero/sherwood/internal/signals"
)

// checkedRun is a run's prices on which both sources agreed. Every price is
// made up.
func checkedRun(runAt time.Time, pairs ...string) *prices.RunPrices {
	r := &prices.RunPrices{Strategy: "test-breakout", Date: clock.DateOf(runAt), At: runAt,
		PrimarySource: "primary", CheckSource: "cross"}
	for i := 0; i < len(pairs); i += 2 {
		p := money.MustParsePrice(pairs[i+1])
		r.Checks = append(r.Checks, prices.RunCheck{Symbol: pairs[i], Status: prices.RunAgreed, Primary: &p, Check: &p})
	}
	return r
}

// runAt is a run at 10:00 ET on Monday 12 January 2026, whose orders go out
// at the strategy's next run, 16:00 ET.
func (h *harness) runAt(t *testing.T, pairs ...string) Run {
	t.Helper()
	runAt, sendAt := at(t, sessionDate, 10, 0), at(t, sessionDate, 16, 0)
	rp := checkedRun(runAt, pairs...)
	bars := map[string][]prices.Bar{}
	for _, sym := range []string{"AAA", "BBB", "DDD", "EEE"} {
		b, err := prices.History(context.Background(), h.store.Reader(), "primary", sym, date(t, "2026-01-01"), date(t, signalDate))
		if err != nil {
			t.Fatal(err)
		}
		bars[sym] = b
	}
	plan, err := signals.EvaluateRun(signals.RunInputs{Strategy: h.strategy, Name: "test-breakout", Date: date(t, sessionDate),
		At: runAt, Prices: rp, Bars: bars, Holdings: h.day.Holdings.Holdings})
	if err != nil {
		t.Fatal(err)
	}
	return Run{Strategy: "test-breakout", Date: date(t, sessionDate), At: runAt, SendAt: sendAt, Plan: plan, Prices: rp,
		Holdings: h.day.Holdings, Cash: h.day.Cash}
}

// A run's orders go out at the strategy's next run: a buy above the run
// price by the margin, a sell as a limit sell below it, a protective sell as
// a stop; each key names the run.
func TestARunProposesOrdersForTheNextRun(t *testing.T) {
	h := newHarness(t)
	h.clock.Set(at(t, sessionDate, 10, 1))
	ctx := context.Background()
	// BBB falls through its 90.00 stop and DDD first breaks out, to 10.50
	// (AAA and EEE broke out the day before, so they give nothing new).
	run := h.runAt(t, "AAA", "11.50", "BBB", "89.00", "DDD", "10.50", "EEE", "9.40")
	res, err := h.p.ProposeRun(ctx, run)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		sessionDate + " BBB stop_sell stop approved 3 90.00",
		// The add would make DDD more than a tenth of the book; the risk
		// check's preview blocks it.
		sessionDate + " DDD add day_limit_buy blocked 9 10.61",
	}
	list := h.orders(t)
	if got := orderText(list); !reflect.DeepEqual(got, want) {
		t.Fatalf("orders:\n got %q\nwant %q\nresult %+v", got, want, res)
	}
	for _, o := range list {
		if o.SendAt == nil || !o.SendAt.Equal(run.SendAt) {
			t.Errorf("%s goes out at %v, want %v", o.Symbol, o.SendAt, run.SendAt)
		}
		if want := signals.RunKey("test-breakout", o.Symbol, o.Side, o.Kind, date(t, sessionDate), run.At); o.Key != want {
			t.Errorf("%s key %s, want the run's key", o.Symbol, o.Key)
		}
		if !strings.Contains(o.Verdict, "goes out at its strategy's run at "+sessionDate+" 16:00 ET") && o.Kind != signals.KindStopSell {
			t.Errorf("%s verdict %q", o.Symbol, o.Verdict)
		}
	}
	if !strings.Contains(list[1].Reason, "limit 10.61 is the run price of 10.50 plus 1") {
		t.Errorf("DDD reason %q", list[1].Reason)
	}

	// The same run again finds its orders.
	again, err := h.p.ProposeRun(ctx, h.runAt(t, "AAA", "11.50", "BBB", "89.00", "DDD", "10.50", "EEE", "9.40"))
	if err != nil || again.Existing != 2 {
		t.Errorf("second proposal %+v, %v", again, err)
	}

}

// A sell made at a run is a limit sell below the run's checked price.
func TestARunsSellIsALimitSell(t *testing.T) {
	h := newHarness(t)
	h.clock.Set(at(t, sessionDate, 10, 1))
	// DDD first falls through its two-day low, to 9.80, above its stop.
	if _, err := h.p.ProposeRun(context.Background(), h.runAt(t, "AAA", "11.00", "BBB", "95.00", "DDD", "9.80", "EEE", "9.50")); err != nil {
		t.Fatal(err)
	}
	list := h.orders(t)
	if got := orderText(list); !reflect.DeepEqual(got, []string{sessionDate + " DDD sell limit_sell awaiting_approval 5 9.70"}) {
		t.Fatalf("orders %q", got)
	}
	if !strings.Contains(list[0].Reason, "limit 9.70 is the run price of 9.80 less 1") {
		t.Errorf("reason %q", list[0].Reason)
	}

	// The daily expiry leaves a scheduled order alone; it is declined once
	// its send run comes unapproved.
	ctx := context.Background()
	if n, err := h.p.Expire(ctx, date(t, "2026-01-31")); err != nil || n != 0 {
		t.Errorf("Expire = %d, %v", n, err)
	}
	if n, err := h.p.ExpireRun(ctx, "test-breakout", at(t, sessionDate, 15, 59)); err != nil || n != 0 {
		t.Errorf("ExpireRun before the send run = %d, %v", n, err)
	}
	h.clock.Set(at(t, sessionDate, 16, 0))
	if n, err := h.p.ExpireRun(ctx, "test-breakout", at(t, sessionDate, 16, 0)); err != nil || n != 1 {
		t.Fatalf("ExpireRun = %d, %v; want 1", n, err)
	}
	if o := h.orders(t)[0]; o.State != orders.Declined || !strings.Contains(o.Reason+h.lastReason(t, o.ID), "16:00 ET") {
		t.Errorf("DDD is %s", o.State)
	}
}

// lastReason is an order's newest history reason.
func (h *harness) lastReason(t *testing.T, id int64) string {
	t.Helper()
	hist, err := orders.History(context.Background(), h.store.Reader(), id)
	if err != nil {
		t.Fatal(err)
	}
	return hist[len(hist)-1].Reason
}

// A run caught up after its send run has come proposes nothing, so no
// order lands in a later run's window.
func TestARunCaughtUpLateProposesNothing(t *testing.T) {
	h := newHarness(t)
	h.clock.Set(at(t, sessionDate, 16, 5))
	res, err := h.p.ProposeRun(context.Background(), h.runAt(t, "AAA", "11.50", "BBB", "89.00", "DDD", "10.50", "EEE", "9.40"))
	if err != nil {
		t.Fatal(err)
	}
	if len(h.orders(t)) != 0 || len(res.Skipped) != 2 || !strings.Contains(res.Skipped[0], "has already come") {
		t.Errorf("orders %v, skipped %q", orderText(h.orders(t)), res.Skipped)
	}
}

// A scheduled strategy's after-close signals make no 09:35 orders: its
// orders come from its own runs.
func TestTheDailyProposalSkipsScheduledStrategies(t *testing.T) {
	h := newHarness(t)
	h.strategy.Strategies[0].Runs = []clock.TimeOfDay{clock.At(10, 0), clock.At(16, 0)}
	if res := h.propose(t, h.day); len(h.orders(t)) != 0 || res.Waiting+res.Protective != 0 {
		t.Errorf("orders %v", orderText(h.orders(t)))
	}
}
