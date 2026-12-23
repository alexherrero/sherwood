package execution

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/alexherrero/sherwood/internal/money"
	"github.com/alexherrero/sherwood/internal/orders"
	"github.com/alexherrero/sherwood/internal/risk"
	"github.com/alexherrero/sherwood/internal/signals"
)

// overridden is a buy you approved over the given checks' limits.
func (h *harness) overridden(t *testing.T, k signals.Kind, sym, shares string, price *money.Price, checks ...string) orders.Order {
	t.Helper()
	o := h.waiting(t, k, sym, shares, price)
	if err := orders.Update(context.Background(), h.store, func(tx *sql.Tx) error {
		var err error
		o, err = orders.Move(context.Background(), tx, o.ID, orders.Change{To: orders.Approved, Actor: orders.Operator,
			Reason: "made up", At: h.clock.Now(), Overrides: checks})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return o
}

// An order sent over the day's count goes as well as the three that fit, not
// in place of one of them, though it goes first.
func TestAnOverriddenOrderGoesOnTopOfTheLimit(t *testing.T) {
	h := newHarness(t, risk.Standard{})
	h.hold(t, nil)
	h.automatic(t, "paper", true)
	extra := h.overridden(t, signals.KindBuy, "AAA", "1", p("10.10"), risk.CheckOrderCount)
	h.waiting(t, signals.KindBuy, "BBB", "1", p("20.20"))
	h.waiting(t, signals.KindAdd, "AAA", "1", p("10.10"))
	h.approved(t, signals.KindAdd, "BBB", "1", p("20.20"))

	res := h.send(t)
	if len(res.Sent) != 4 || len(res.Blocked) != 0 || res.Sent[0].ID != extra.ID {
		t.Fatalf("result %+v", res)
	}
}

// The override covers what it names. Anything else still stops the order.
func TestAnOverrideCoversOnlyWhatItNames(t *testing.T) {
	h := newHarness(t, risk.Standard{})
	h.hold(t, nil)
	other := h.overridden(t, signals.KindBuy, "AAA", "1", p("99.00"), risk.CheckOrderCount)
	both := h.overridden(t, signals.KindBuy, "BBB", "1", p("99.00"), risk.CheckOrderCount, risk.CheckLimitPrice)
	cash := h.overridden(t, signals.KindAdd, "BBB", "2000", p("20.20"), risk.CheckOrderValue, risk.CheckStockShare,
		risk.CheckSectorShare, risk.CheckCash)
	h.send(t)
	for id, want := range map[int64]orders.State{other.ID: orders.Blocked, both.ID: orders.Accepted, cash.ID: orders.Blocked} {
		if got := h.get(t, id); got.State != want {
			t.Errorf("order %d is %s, want %s:\n%s", id, got.State, want, got.Verdict)
		}
	}
}

// Declined after all, it does not go.
func TestAnOverriddenOrderCanBeDeclined(t *testing.T) {
	h := newHarness(t, risk.Standard{})
	h.hold(t, nil)
	o := h.overridden(t, signals.KindBuy, "AAA", "1", p("10.10"), risk.CheckOrderCount)
	if err := orders.Update(context.Background(), h.store, func(tx *sql.Tx) error {
		_, err := orders.Move(context.Background(), tx, o.ID, orders.Change{To: orders.Declined, Actor: orders.Operator,
			Reason: "made up", At: h.clock.Now().Add(time.Second)})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if res := h.send(t); len(res.Sent) != 0 {
		t.Errorf("sent %+v", res.Sent)
	}
}
