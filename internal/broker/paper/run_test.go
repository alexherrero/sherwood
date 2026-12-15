package paper

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/alexherrero/sherwood/internal/clock"
	"github.com/alexherrero/sherwood/internal/holdings"
	"github.com/alexherrero/sherwood/internal/money"
	"github.com/alexherrero/sherwood/internal/orders"
	"github.com/alexherrero/sherwood/internal/signals"
)

// sentAt makes example-test's order made at the run made, sent at the run
// send and accepted. Every price is made up.
func (h *harness) sentAt(t *testing.T, k signals.Kind, sym, shares string, price *money.Price, made, send time.Time) orders.Order {
	t.Helper()
	var o orders.Order
	err := orders.Update(context.Background(), h.store, func(tx *sql.Tx) error {
		var err error
		o, _, err = orders.Create(context.Background(), tx, orders.New{Strategy: "example-test", Symbol: sym,
			Date: clock.MustHours(clock.Stocks).TradingDateOf(send), Kind: k, Quantity: q(shares), Price: price,
			Reason: "test: made-up reason", StrategyHash: hash, Run: &made, SendAt: &send}, orders.Proposer, before)
		for _, to := range []orders.State{orders.AwaitingApproval, orders.Approved, orders.Submitted, orders.Accepted} {
			if err != nil {
				return err
			}
			o, err = orders.Move(context.Background(), tx, o.ID, orders.Change{To: to, Actor: orders.Execution,
				Reason: "test", At: before})
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return o
}

// An order sent at a run fills against the next run's checked price, by the
// buy and sell-limit rules the daily bars use; one that misses expires.
// The daily settlement leaves them alone.
func TestARunsOrdersFillAtTheNextRunsPrice(t *testing.T) {
	h := newHarness(t)
	h.hold(t, "1000.00", map[string]string{"AAA": "5"})
	ctx := context.Background()
	made := time.Date(2026, 3, 3, 10, 0, 0, 0, clock.Eastern)
	send := time.Date(2026, 3, 3, 16, 0, 0, 0, clock.Eastern)
	next := time.Date(2026, 3, 4, 10, 0, 0, 0, clock.Eastern)
	buy := h.sentAt(t, signals.KindBuy, "BBB", "2", p("20.20"), made, send)
	sell := h.sentAt(t, signals.KindTrim, "AAA", "2", p("9.90"), made, send)
	miss := h.sentAt(t, signals.KindBuy, "CCC", "1", p("5.00"), made, send)
	if sell.Type != orders.LimitSell {
		t.Fatalf("the trim is a %s", sell.Type)
	}

	// The day's settlement works none of them.
	res := h.settle(t, bar("AAA", "10.00", "11.00", "9.00", "10.00"), bar("BBB", "19.00", "21.00", "18.00", "20.00"),
		bar("CCC", "4.00", "6.00", "3.00", "5.00"))
	if len(res.Fills)+len(res.Expired)+len(res.Unfilled) != 0 {
		t.Fatalf("the daily settlement worked a run's orders: %+v", res)
	}

	h.clock.Set(next)
	run, err := h.pb.SettleRun(ctx, "example-test", next, map[string]money.Price{
		"AAA": *p("10.05"), "BBB": *p("20.10"), "CCC": *p("5.50")})
	if err != nil {
		t.Fatal(err)
	}
	if len(run.Fills) != 2 || len(run.Expired) != 1 || run.Expired[0].ID != miss.ID {
		t.Fatalf("fills %d, expired %v", len(run.Fills), run.Expired)
	}
	for _, f := range run.Fills {
		want := map[int64]string{buy.ID: "20.10", sell.ID: "10.05"}[f.Order.ID]
		if f.Fill.Price.String() != want || f.Order.State != orders.Filled {
			t.Errorf("order %d filled at %s (%s), want %s", f.Order.ID, f.Fill.Price, f.Order.State, want)
		}
	}
	if got := h.order(t, miss.ID).State; got != orders.Expired {
		t.Errorf("the missed buy is %s", got)
	}
	set, err := holdings.Current(ctx, h.store.Reader())
	if err != nil {
		t.Fatal(err)
	}
	have := map[string]string{}
	for _, x := range set.Holdings {
		have[x.Symbol] = x.Quantity.String()
	}
	if have["AAA"] != "3" || have["BBB"] != "2" {
		t.Errorf("holdings after the run %v", have)
	}

	// Settling the run again changes nothing.
	again, err := h.pb.SettleRun(ctx, "example-test", next, map[string]money.Price{"AAA": *p("10.05"), "BBB": *p("20.10")})
	if err != nil || len(again.Fills)+len(again.Expired) != 0 {
		t.Errorf("second settlement %+v, %v", again, err)
	}
}
