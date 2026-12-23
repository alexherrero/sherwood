package execution

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/alexherrero/sherwood/internal/broker/brokertest"
	"github.com/alexherrero/sherwood/internal/config"
	"github.com/alexherrero/sherwood/internal/halt"
	"github.com/alexherrero/sherwood/internal/limits"
	"github.com/alexherrero/sherwood/internal/money"
	"github.com/alexherrero/sherwood/internal/orders"
	"github.com/alexherrero/sherwood/internal/risk"
	"github.com/alexherrero/sherwood/internal/signals"
)

// waiting is an order for the session that you have not decided on.
func (h *harness) waiting(t *testing.T, k signals.Kind, sym, shares string, price *money.Price) orders.Order {
	t.Helper()
	return h.order(t, k, sym, shares, price, session, orders.AwaitingApproval)
}

func (h *harness) automatic(t *testing.T, mode config.Mode, on bool) {
	t.Helper()
	if _, err := limits.SetAutomatic(context.Background(), h.store, mode, on, h.clock.Now()); err != nil {
		t.Fatal(err)
	}
}

func (h *harness) history(t *testing.T, id int64) string {
	t.Helper()
	hist, err := orders.History(context.Background(), h.store.Reader(), id)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range hist {
		out = append(out, string(e.Actor)+":"+string(e.To))
	}
	return strings.Join(out, " ")
}

func placedCount(f *brokertest.Fake) int {
	n := 0
	for _, c := range f.Calls() {
		if c.Method == brokertest.Place {
			n++
		}
	}
	return n
}

// What you have not declined goes out at the send, sells before buys, and
// what you declined never does.
func TestAnOrderYouHaveNotDeclinedGoesOut(t *testing.T) {
	h := newHarness(t, passAll{})
	h.hold(t, map[string]string{"BBB": "5"})
	buy := h.waiting(t, signals.KindBuy, "AAA", "2", p("10.10"))
	sell := h.waiting(t, signals.KindSell, "BBB", "5", nil)
	declined := h.order(t, signals.KindBuy, "BBB", "1", p("20.20"), session, orders.AwaitingApproval, orders.Declined)

	res := h.send(t)
	if len(res.Sent) != 2 || res.Automatic != 2 || res.Sent[0].ID != sell.ID {
		t.Fatalf("result %+v", res)
	}
	want := "proposer:proposed operator:awaiting_approval automatic:approved execution:submitted broker:accepted"
	if got := h.history(t, buy.ID); got != want {
		t.Errorf("history %q, want %q", got, want)
	}
	if got := h.get(t, declined.ID).State; got != orders.Declined {
		t.Errorf("the declined order is %s", got)
	}
	if n := placedCount(h.fake); n != 2 {
		t.Errorf("%d orders placed, want 2", n)
	}
}

// Nothing goes without a tap when any of these holds; an order you did
// approve goes as it always has, except while the switch is on.
func TestNothingGoesWithoutATapUnlessItIsSafe(t *testing.T) {
	for _, tc := range []struct {
		name     string
		set      func(*harness)
		approved orders.State
	}{
		{"the setting is off", func(h *harness) { h.automatic(t, config.ModePaper, false) }, orders.Accepted},
		{"the send is late", func(h *harness) { h.clock.Set(sendTime.Add(16 * time.Minute)) }, orders.Accepted},
		{"the setting cannot be read", func(h *harness) {
			if _, err := h.store.Writer().Exec(`INSERT INTO settings_changes (changed_at, setting, new_value, source)
				VALUES ('2026-99-99T99:99:99.000000000Z', ?, 'on', 'phone')`, limits.AutomaticPaper); err != nil {
				t.Fatal(err)
			}
		}, orders.Accepted},
		{"the stop switch is on", func(h *harness) {
			if _, _, err := h.sw.Throw(context.Background(), halt.Operator, "made up"); err != nil {
				t.Fatal(err)
			}
		}, orders.Approved},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, passAll{})
			h.hold(t, nil)
			w := h.waiting(t, signals.KindBuy, "AAA", "2", p("10.10"))
			ok := h.approved(t, signals.KindBuy, "BBB", "1", p("20.20"))
			h.clock.Set(sendTime)
			tc.set(h)
			res, err := h.ex.Send(context.Background(), session)
			if err != nil {
				t.Fatal(err)
			}
			if got := h.get(t, w.ID).State; got != orders.AwaitingApproval {
				t.Errorf("the waiting order is %s", got)
			}
			if got := h.get(t, ok.ID).State; got != tc.approved {
				t.Errorf("the approved order is %s, want %s", got, tc.approved)
			}
			if res.Automatic != 0 || len(res.Waiting) != 1 {
				t.Errorf("result %+v", res)
			}
		})
	}
}

// oneADay passes one order a day, as max_orders_per_day: 1 would.
type oneADay struct{}

func (oneADay) Check(_ risk.Order, s risk.Snapshot) risk.Verdict {
	return risk.Verdict{Results: []risk.Result{{Check: risk.CheckOrderCount, Passed: len(s.DayOrders) == 0, Detail: "made up"}}}
}

// Your own buy keeps its place in the day's limits: the ones that go without
// a tap come after it, whatever order they were made in.
func TestYourOwnBuyComesBeforeTheAutomaticOnes(t *testing.T) {
	h := newHarness(t, oneADay{})
	h.hold(t, nil)
	auto := h.waiting(t, signals.KindBuy, "AAA", "2", p("10.10"))
	yours := h.approved(t, signals.KindBuy, "BBB", "1", p("20.20"))
	h.send(t)
	if got := h.get(t, yours.ID).State; got != orders.Accepted {
		t.Errorf("your buy is %s", got)
	}
	if got := h.get(t, auto.ID).State; got != orders.Blocked {
		t.Errorf("the automatic buy is %s, want blocked by the daily limit", got)
	}
}

// Two sells of one stock never add up past the strategy's own shares, even
// though each passes the risk check alone.
func TestAutomaticSellsNeverPassTheStrategysOwnShares(t *testing.T) {
	h := newHarness(t, passAll{})
	h.hold(t, map[string]string{"AAA": "5"})
	first := h.approved(t, signals.KindTrim, "AAA", "3", nil)
	second := h.waiting(t, signals.KindSell, "AAA", "5", nil)
	h.send(t)
	if got := h.get(t, first.ID).State; got != orders.Accepted {
		t.Errorf("the trim is %s", got)
	}
	got := h.get(t, second.ID)
	if got.State != orders.Blocked || !strings.Contains(got.Verdict, "sell more than it holds") {
		t.Errorf("the second sell is %s: %s", got.State, got.Verdict)
	}
}

// A failed send halts and leaves the orders after it waiting: each order is
// approved only as its own send comes.
func TestAFailureLeavesTheRestWaiting(t *testing.T) {
	h := newHarness(t, passAll{})
	h.hold(t, nil)
	h.waiting(t, signals.KindBuy, "AAA", "2", p("10.10"))
	next := h.waiting(t, signals.KindBuy, "BBB", "1", p("20.20"))
	h.fake.Fail(brokertest.Place, errors.New("made-up connection reset"))
	h.clock.Set(sendTime)
	if _, err := h.ex.Send(context.Background(), session); !errors.Is(err, ErrHalted) {
		t.Fatalf("Send = %v, want ErrHalted", err)
	}
	if got := h.get(t, next.ID).State; got != orders.AwaitingApproval {
		t.Errorf("the next order is %s", got)
	}
}

// Live orders wait for a tap until you turn live automatic orders on, even
// though paper ones go.
func TestLiveOrdersWaitUntilTurnedOn(t *testing.T) {
	h := newHarness(t, passAll{})
	h.ex.live = true
	h.hold(t, nil)
	if _, err := limits.RecordMode(context.Background(), h.store, config.ModeLive, h.clock.Now()); err != nil {
		t.Fatal(err)
	}
	w := h.waiting(t, signals.KindBuy, "AAA", "2", p("10.10"))
	h.send(t)
	if got := h.get(t, w.ID).State; got != orders.AwaitingApproval {
		t.Fatalf("a live order went out without a tap: %s", got)
	}
	h.automatic(t, config.ModeLive, true)
	h.send(t)
	if got := h.get(t, w.ID).State; got != orders.Accepted {
		t.Errorf("with live automatic orders on it is %s", got)
	}
}

// At a strategy's run only the orders due at that run go, and a coin's sell
// that waits is called off when its stop takes the coins.
func TestARunTakesOnlyItsOwnWaitingOrders(t *testing.T) {
	h := newHarness(t, passAll{})
	h.hold(t, map[string]string{"AAA": "5"})
	made, evening, next := et(session, 10, 0), et(session, 16, 0), et(session, 19, 0)
	h.clock.Set(made)
	due := h.scheduledWaiting(t, signals.KindBuy, "BBB", "1", p("20.20"), made, evening)
	later := h.scheduledWaiting(t, signals.KindBuy, "AAA", "1", p("10.10"), made, next)
	sell := h.scheduledWaiting(t, signals.KindSell, "AAA", "5", p("9.90"), made, evening)
	h.clock.Set(evening)
	if n, err := CallOffSells(context.Background(), h.store, h.sw, h.clock, h.ex.log, "test-trend", evening, []string{"AAA"}); err != nil || len(n) != 1 {
		t.Fatalf("CallOffSells = %v, %v", n, err)
	}
	if _, err := h.ex.SendRun(context.Background(), "test-trend", evening,
		map[string]money.Price{"AAA": *p("10.00"), "BBB": *p("20.00")}); err != nil {
		t.Fatal(err)
	}
	for id, want := range map[int64]orders.State{due.ID: orders.Accepted, later.ID: orders.AwaitingApproval, sell.ID: orders.Declined} {
		if got := h.get(t, id); got.State != want {
			t.Errorf("%s %s is %s, want %s", got.Kind, got.Symbol, got.State, want)
		}
	}
}

// A sell goes before your buy, but one you did not approve never takes your
// buy's place in the day's limits.
func TestAnAutomaticSellNeverTakesYourBuysPlace(t *testing.T) {
	h := newHarness(t, oneADay{})
	h.hold(t, map[string]string{"BBB": "5"})
	auto := h.waiting(t, signals.KindTrim, "BBB", "2", nil)
	yours := h.approved(t, signals.KindBuy, "AAA", "1", p("10.10"))
	h.send(t)
	if got := h.get(t, yours.ID).State; got != orders.Accepted {
		t.Errorf("your buy is %s", got)
	}
	if got := h.get(t, auto.ID).State; got != orders.Blocked {
		t.Errorf("the automatic sell is %s, want blocked", got)
	}
}

// An order a send approved but failed to send is still not one you approved:
// a later send takes it only when it would take a waiting one.
func TestAnAutomaticApprovalDoesNotOutliveItsSend(t *testing.T) {
	for _, tc := range []struct {
		name string
		set  func(*harness)
		want orders.State
	}{
		{"soon after", func(h *harness) { h.clock.Set(sendTime.Add(time.Minute)) }, orders.Accepted},
		{"late", func(h *harness) { h.clock.Set(sendTime.Add(4 * time.Hour)) }, orders.Approved},
		{"turned off", func(h *harness) { h.automatic(t, config.ModePaper, false) }, orders.Approved},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, passAll{})
			h.hold(t, nil)
			o := h.waiting(t, signals.KindBuy, "AAA", "2", p("10.10"))
			h.clock.Set(sendTime)
			err := orders.Update(context.Background(), h.store, func(tx *sql.Tx) error {
				_, err := orders.Move(context.Background(), tx, o.ID, orders.Change{To: orders.Approved,
					Actor: orders.Automatic, At: h.clock.Now(), Reason: automaticReason})
				return err
			})
			if err != nil {
				t.Fatal(err)
			}
			tc.set(h)
			if _, err := h.ex.Send(context.Background(), session); err != nil {
				t.Fatal(err)
			}
			if got := h.get(t, o.ID).State; got != tc.want {
				t.Errorf("the order is %s, want %s", got, tc.want)
			}
		})
	}
}

// refuses refuses one stock and otherwise passes one order a day.
type refuses struct{ symbol string }

func (c refuses) Check(o risk.Order, s risk.Snapshot) risk.Verdict {
	if o.Symbol == c.symbol {
		return risk.Verdict{Results: []risk.Result{{Check: risk.CheckCash, Detail: "made up"}}}
	}
	return oneADay{}.Check(o, s)
}

// A buy you approved that would be refused anyway holds no place, so it does
// not keep an exit from going.
func TestARefusedBuyDoesNotBlockAnExit(t *testing.T) {
	h := newHarness(t, refuses{"AAA"})
	h.hold(t, map[string]string{"BBB": "5"})
	exit := h.waiting(t, signals.KindSell, "BBB", "5", nil)
	buy := h.approved(t, signals.KindBuy, "AAA", "1", p("10.10"))
	h.send(t)
	if got := h.get(t, exit.ID).State; got != orders.Accepted {
		t.Errorf("the exit is %s", got)
	}
	if got := h.get(t, buy.ID).State; got != orders.Blocked {
		t.Errorf("the buy is %s, want blocked", got)
	}
}

// Your buy for a later send keeps its place too.
func TestAnAutomaticSellCountsYourLaterBuy(t *testing.T) {
	h := newHarness(t, oneADay{})
	h.hold(t, map[string]string{"BBB": "5"})
	sell := h.waiting(t, signals.KindTrim, "BBB", "2", nil)
	made := h.clock.Now()
	buy := h.scheduledWaiting(t, signals.KindBuy, "AAA", "1", p("10.10"), made, et(session, 16, 0))
	err := orders.Update(context.Background(), h.store, func(tx *sql.Tx) error {
		_, err := orders.Move(context.Background(), tx, buy.ID, orders.Change{To: orders.Approved,
			Actor: orders.Operator, At: made, Reason: "Approved for the test."})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	h.send(t)
	if got := h.get(t, sell.ID).State; got != orders.Blocked {
		t.Errorf("the sell is %s, want blocked by the buy to come", got)
	}
}
