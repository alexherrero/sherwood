package execution

import (
	"context"
	"database/sql"
	"strings"
	"testing"
	"time"

	"github.com/alexherrero/sherwood/internal/holdings"
	"github.com/alexherrero/sherwood/internal/money"
	"github.com/alexherrero/sherwood/internal/orders"
	"github.com/alexherrero/sherwood/internal/signals"
)

// Every symbol, strategy, price and amount here is made up.

// holdBooks records total shares of sym, then gives each strategy in split
// its shares; whatever is left stays unassigned.
func (h *harness) holdBooks(t *testing.T, sym, total string, split map[string]string) {
	t.Helper()
	ctx := context.Background()
	if _, _, err := holdings.Record(ctx, h.store, holdings.Snapshot{Source: holdings.SourceImport, AsOf: prevShut,
		Cash: money.MustParseMoney("10000.00"), Holdings: []holdings.Holding{{Symbol: sym, Quantity: q(total),
			AverageCost: money.MustParseMoney("10.00"), Opened: prevShut}}}); err != nil {
		t.Fatal(err)
	}
	err := orders.Update(ctx, h.store, func(tx *sql.Tx) error {
		bk, err := holdings.ReadBook(ctx, tx)
		if err != nil {
			return err
		}
		for strategy, n := range split {
			if err := bk.Assign(strategy, sym, q(n)); err != nil {
				return err
			}
		}
		_, _, err = bk.Write(ctx, tx, holdings.SourceFills, prevShut.Add(time.Second))
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

// calls lists the broker calls after the account read, as "method shares".
func (h *harness) calls() string {
	var out []string
	for _, c := range h.fake.Calls()[1:] {
		out = append(out, string(c.Method)+" "+c.Order.Quantity.String())
	}
	return strings.Join(out, ", ")
}

// stopsByBook maps each resting stop's strategy to "shares at price".
func (h *harness) stopsByBook(t *testing.T) map[string]string {
	t.Helper()
	out := map[string]string{}
	for _, s := range h.openStops(t) {
		if _, dup := out[s.Strategy]; dup {
			t.Errorf("%s has two resting stops on %s", s.Strategy, s.Symbol)
		}
		out[s.Strategy] = s.Quantity.String() + " at " + s.Price.String()
	}
	return out
}

func TestEachBookGetsItsOwnStop(t *testing.T) {
	h := newHarness(t, passAll{})
	h.holdBooks(t, "AAA", "10", map[string]string{"test-trend": "6", "other-made-up": "4"})
	h.suggestAs(t, "test-trend", "AAA", "9.00")
	h.suggestAs(t, "other-made-up", "AAA", "9.50")

	h.send(t)
	coverage(t, h, "AAA", q("10"), nil)
	got := h.stopsByBook(t)
	if got["test-trend"] != "6 at 9.00" || got["other-made-up"] != "4 at 9.50" || len(got) != 2 {
		t.Errorf("resting stops %v, want test-trend 6 at 9.00 and other-made-up 4 at 9.50", got)
	}
}

func TestATrimResizesOnlyTheTrimmingBooksStop(t *testing.T) {
	h := newHarness(t, passAll{})
	h.holdBooks(t, "AAA", "10", map[string]string{"test-trend": "6", "other-made-up": "4"})
	mine := h.restingAs(t, "test-trend", "AAA", "6", "9.00")
	theirs := h.restingAs(t, "other-made-up", "AAA", "4", "9.50")
	h.orderAs(t, "test-trend", signals.KindTrim, "AAA", "2", nil, session, orders.AwaitingApproval, orders.Approved)

	h.send(t)
	coverage(t, h, "AAA", q("10"), []orders.Order{mine, theirs})
	if got := h.calls(); got != "cancel 0, place 4, place 2" {
		t.Errorf("broker calls %q, want test-trend's stop cancelled, 4 shares stopped, then 2 sold", got)
	}
	if h.get(t, mine.ID).State != orders.Cancelled || h.get(t, theirs.ID).State != orders.Accepted {
		t.Errorf("test-trend's old stop is %s and other-made-up's %s, want cancelled and accepted",
			h.get(t, mine.ID).State, h.get(t, theirs.ID).State)
	}
	if got := h.stopsByBook(t); got["test-trend"] != "4 at 9.00" || got["other-made-up"] != "4 at 9.50" {
		t.Errorf("resting stops %v, want test-trend 4 at 9.00 and other-made-up's 4 at 9.50 untouched", got)
	}
}

func TestAnExitCallsOffOnlyTheExitingBooksStop(t *testing.T) {
	h := newHarness(t, passAll{})
	h.holdBooks(t, "AAA", "10", map[string]string{"test-trend": "6", "other-made-up": "4"})
	mine := h.restingAs(t, "test-trend", "AAA", "6", "9.00")
	theirs := h.restingAs(t, "other-made-up", "AAA", "4", "9.50")
	h.orderAs(t, "other-made-up", signals.KindSell, "AAA", "4", nil, session, orders.AwaitingApproval, orders.Approved)

	h.send(t)
	coverage(t, h, "AAA", q("10"), []orders.Order{mine, theirs})
	if got := h.calls(); got != "cancel 0, place 4" {
		t.Errorf("broker calls %q, want other-made-up's stop cancelled, then its 4 sold", got)
	}
	if got := h.stopsByBook(t); got["test-trend"] != "6 at 9.00" || len(got) != 1 {
		t.Errorf("resting stops %v, want only test-trend's 6 at 9.00", got)
	}
	if h.get(t, mine.ID).State != orders.Accepted {
		t.Error("test-trend's stop was touched")
	}
}

func TestARaisedStopReplacesOnlyItsBooksStop(t *testing.T) {
	h := newHarness(t, passAll{})
	h.holdBooks(t, "AAA", "10", map[string]string{"test-trend": "6", "other-made-up": "4"})
	mine := h.restingAs(t, "test-trend", "AAA", "6", "9.00")
	theirs := h.restingAs(t, "other-made-up", "AAA", "4", "9.50")
	h.suggestAs(t, "test-trend", "AAA", "9.40")
	h.suggestAs(t, "other-made-up", "AAA", "9.10") // lower: never moves the stop down

	h.send(t)
	coverage(t, h, "AAA", q("10"), []orders.Order{mine, theirs})
	if got := h.calls(); got != "cancel 0, place 6" {
		t.Errorf("broker calls %q, want only test-trend's stop replaced", got)
	}
	if got := h.stopsByBook(t); got["test-trend"] != "6 at 9.40" || got["other-made-up"] != "4 at 9.50" {
		t.Errorf("resting stops %v, want test-trend 6 at 9.40 and other-made-up 4 at 9.50", got)
	}
}

// A stop placed before the books existed carries one strategy's name for
// every share. Once the shares are unassigned it is called off first, then
// the unassigned book gets its own stop at no lower a price.
func TestAStopFromBeforeTheBooksPassesToTheUnassignedBook(t *testing.T) {
	h := newHarness(t, passAll{})
	h.holdBooks(t, "AAA", "10", nil)
	old := h.resting(t, "AAA", "10", "9.00")

	h.send(t)
	coverage(t, h, "AAA", q("10"), []orders.Order{old})
	if got := h.calls(); got != "cancel 0, place 10" {
		t.Errorf("broker calls %q, want the old stop cancelled, then 10 shares stopped", got)
	}
	if got := h.stopsByBook(t); got[holdings.Unassigned] != "10 at 9.00" || len(got) != 1 {
		t.Errorf("resting stops %v, want the unassigned book's 10 at 9.00", got)
	}
}

func TestAStopFromBeforeTheBooksSplitsWhenSomeSharesAreAssigned(t *testing.T) {
	h := newHarness(t, passAll{})
	h.holdBooks(t, "AAA", "10", map[string]string{"test-trend": "6"})
	old := h.resting(t, "AAA", "10", "9.00")
	h.suggestAs(t, "test-trend", "AAA", "9.20")

	h.send(t)
	coverage(t, h, "AAA", q("10"), []orders.Order{old})
	if got := h.calls(); got != "cancel 0, place 6, place 4" {
		t.Errorf("broker calls %q, want the old stop cancelled, then 6 and 4 shares stopped", got)
	}
	if got := h.stopsByBook(t); got["test-trend"] != "6 at 9.20" || got[holdings.Unassigned] != "4 at 9.00" {
		t.Errorf("resting stops %v, want test-trend 6 at 9.20 and unassigned 4 at 9.00", got)
	}
}
