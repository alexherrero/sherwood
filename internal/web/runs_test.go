package web

import (
	"context"
	"database/sql"
	"strings"
	"testing"
	"time"

	"github.com/alexherrero/sherwood/internal/clock"
	"github.com/alexherrero/sherwood/internal/money"
	"github.com/alexherrero/sherwood/internal/orders"
	"github.com/alexherrero/sherwood/internal/signals"
)

// proposeAtRun makes a buy made at steady's run at 10:00 ET on the session,
// going out at its 16:00 run, waiting for approval. Every price is made up.
func (f *fixture) proposeAtRun(symbol, qty, price string) orders.Order {
	f.t.Helper()
	ctx := context.Background()
	run := date(f.t, session).Add(10 * time.Hour)
	send := date(f.t, session).Add(16 * time.Hour)
	p := money.MustParsePrice(price)
	n := orders.New{Strategy: "steady", Symbol: symbol, Date: date(f.t, session), Kind: signals.KindBuy,
		Quantity: money.MustParseQuantity(qty), Price: &p, Reason: "Made-up rule: " + symbol + " broke out at the run",
		StrategyHash: strings.Repeat("a", 64), Run: &run, SendAt: &send}
	var o orders.Order
	err := orders.Update(ctx, f.store, func(tx *sql.Tx) error {
		var err error
		if o, _, err = orders.Create(ctx, tx, n, orders.Proposer, f.clock.Now()); err != nil {
			return err
		}
		o, err = orders.Move(ctx, tx, o.ID, orders.Change{To: orders.AwaitingApproval, Actor: orders.Risk,
			At: f.clock.Now(), Reason: "The risk check passed.", Verdict: "Passed: Order value. Stored at proposal."})
		return err
	})
	if err != nil {
		f.t.Fatal(err)
	}
	return o
}

// A buy made at a strategy's run shows when it goes out, and can be
// approved until that run.
func TestApprovalsShowWhenARunsBuyGoesOut(t *testing.T) {
	f := newFixture(t)
	o := f.proposeAtRun("AAA", "10", "12.00")
	f.propose(signals.KindBuy, "BBB", "10", "12.00") // a 09:35 buy beside it
	// They go at different times, so each order gives its own.
	early := f.page("/approvals")
	const label = `<span class="row-label">Goes out</span><span class="row-value">`
	wantIn(t, early, "2 orders go out", label+"4:00 pm ET on Tue 17 Nov", label+"9:35 am ET on Tue 17 Nov")
	wantIn(t, f.page("/"), "At different times")

	f.setNow(t, session+" 11:00")
	body := f.page("/approvals")
	wantIn(t, body, "1 order goes out", `<p class="batch-meta">4:00 pm ET on Tue 17 Nov`, ">Too late</span>")
	if ro, _ := f.checker.last(t); ro.Symbol == "AAA" && (ro.SendAt == nil || !ro.SendAt.Equal(*o.SendAt)) {
		t.Errorf("the check was not told the send run: %+v", ro)
	}

	// Approving after 09:35 is fine for it: it goes out at 16:00.
	wantApprovals(t, f.act(approvePath, o.ID, fromAddr(phoneAddr)), "approved")
	if got := f.order(o.ID); got.State != orders.Approved {
		t.Fatalf("the run's buy is %s", got.State)
	}

	// Once its run has come, a waiting one is too late.
	late := f.proposeAtRun("CCC", "1", "12.00")
	f.setNow(t, session+" 16:00")
	body = f.page("/approvals")
	if !strings.Contains(body, "Too late</span>") {
		i := strings.Index(body, "Too late")
		t.Fatalf("late notice: %s", body[max(i, 0):min(max(i, 0)+400, len(body))])
	}
	wantApprovals(t, f.act(approvePath, late.ID, fromAddr(phoneAddr)), "late")
}

// Home's next-job line names a strategy's own run.
func TestHomeNamesAStrategysRun(t *testing.T) {
	f := homeWith(t, fixedNext{name: "strategy-run:steady@16:00", at: time.Date(2026, 11, 16, 16, 0, 0, 0, clock.Eastern)})
	wantIn(t, f.page("/"), "Next: Run steady: check prices, send its orders and run its rules, 4:00 pm ET")
}
