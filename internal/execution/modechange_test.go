package execution

import (
	"context"
	"testing"
	"time"

	"github.com/alexherrero/sherwood/internal/config"
	"github.com/alexherrero/sherwood/internal/limits"
	"github.com/alexherrero/sherwood/internal/orders"
	"github.com/alexherrero/sherwood/internal/signals"
)

func (h *harness) outdated(t *testing.T, mode config.Mode) []orders.Order {
	t.Helper()
	out, err := DeclineOutdated(context.Background(), h.store, h.strategy, mode, h.clock.Now())
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func (h *harness) recordMode(t *testing.T, mode config.Mode) {
	t.Helper()
	if _, err := limits.RecordMode(context.Background(), h.store, mode, h.clock.Now()); err != nil {
		t.Fatal(err)
	}
}

// A start that stopped before it recorded the new mode declines, at the next
// one, whatever was made in between.
func TestTheChangeIsSeenUntilTheModeIsRecorded(t *testing.T) {
	h := newHarness(t, passAll{})
	h.recordMode(t, config.ModePaper)
	h.approved(t, signals.KindBuy, "AAA", "1", p("10.00"))
	if got := h.outdated(t, config.ModeLive); len(got) != 1 {
		t.Fatalf("declined %d orders, want 1", len(got))
	}
	h.approved(t, signals.KindBuy, "BBB", "1", p("20.00"))
	if got := h.outdated(t, config.ModeLive); len(got) != 1 {
		t.Errorf("declined %d orders on the second try, want 1", len(got))
	}
	h.recordMode(t, config.ModeLive)
	if got := h.outdated(t, config.ModeLive); len(got) != 0 {
		t.Errorf("declined %d orders once it was recorded, want none", len(got))
	}
}

// The mode may have been changed by an earlier version, which declined nothing:
// an order older than the recorded mode goes, and a newer one stays.
func TestAnOrderOlderThanTheRecordedModeGoes(t *testing.T) {
	h := newHarness(t, passAll{})
	h.recordMode(t, config.ModePaper)
	old := h.approved(t, signals.KindBuy, "AAA", "1", p("10.00"))
	h.clock.Set(h.clock.Now().Add(time.Minute))
	h.recordMode(t, config.ModeLive)
	h.approved(t, signals.KindBuy, "BBB", "1", p("20.00"))
	if got := h.outdated(t, config.ModeLive); len(got) != 1 || got[0].ID != old.ID {
		t.Errorf("declined %+v, want only order %d", got, old.ID)
	}
}

// The first start of a version that records paper_only has nothing to compare
// with, so in live mode an order made under another strategy file goes.
func TestBeforePaperOnlyIsRecordedTheFileDecides(t *testing.T) {
	h := newHarness(t, passAll{})
	h.recordMode(t, config.ModeLive)
	same := h.approved(t, signals.KindBuy, "AAA", "1", p("10.00"))
	hash := h.strategy.Hash
	h.strategy.Hash = config.HashBytes([]byte("another file"))
	other := h.approved(t, signals.KindBuy, "BBB", "1", p("20.00"))
	h.strategy.Hash = hash
	if got := h.outdated(t, config.ModeLive); len(got) != 1 || got[0].ID != other.ID {
		t.Errorf("declined %+v, want only order %d", got, other.ID)
	}
	if got := h.get(t, same.ID); got.State != orders.Approved {
		t.Errorf("the order made under this file is %s", got.State)
	}
}

// Only the strategy whose paper_only changed loses its orders, and one that
// left the strategy file while on paper counts as changed: without the file's
// word its orders would go to the live broker.
func TestOnlyTheStrategyThatMovedLosesItsOrders(t *testing.T) {
	h := newHarness(t, passAll{})
	h.recordMode(t, config.ModeLive)
	left := h.strategy.Strategies[0]
	left.Name, left.PaperOnly = "test-left", true
	h.strategy.Strategies = append(h.strategy.Strategies, left)
	h.outdated(t, config.ModeLive) // records both
	stays := h.approved(t, signals.KindBuy, "AAA", "1", p("10.00"))
	goes := h.orderAs(t, "test-left", signals.KindBuy, "BBB", "1", p("20.00"), session, orders.AwaitingApproval, orders.Approved)

	h.strategy.Strategies = h.strategy.Strategies[:1]
	if got := h.outdated(t, config.ModeLive); len(got) != 1 || got[0].ID != goes.ID {
		t.Errorf("declined %+v, want only order %d", got, goes.ID)
	}
	if got := h.get(t, stays.ID); got.State != orders.Approved {
		t.Errorf("the other strategy's order is %s", got.State)
	}
}
