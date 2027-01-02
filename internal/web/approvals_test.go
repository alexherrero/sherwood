package web

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alexherrero/sherwood/internal/clock"
	"github.com/alexherrero/sherwood/internal/config"
	"github.com/alexherrero/sherwood/internal/execution"
	"github.com/alexherrero/sherwood/internal/halt"
	"github.com/alexherrero/sherwood/internal/limits"
	"github.com/alexherrero/sherwood/internal/logging/loggingtest"
	"github.com/alexherrero/sherwood/internal/money"
	"github.com/alexherrero/sherwood/internal/notify"
	"github.com/alexherrero/sherwood/internal/orders"
	"github.com/alexherrero/sherwood/internal/proposal"
	"github.com/alexherrero/sherwood/internal/risk"
	"github.com/alexherrero/sherwood/internal/signals"
)

// Every symbol, price, strategy and address here is made up. The fixture's
// clock starts at 10:00 ET on Mon 16 Nov 2026, so an order for Tue 17 Nov can
// still be approved until 09:35 ET that morning.

// fakeChecker is a risk check that passes, or refuses when refuse is set or
// the strategy already has perDay orders that day, and remembers what it was
// asked.
type fakeChecker struct {
	mu     sync.Mutex
	refuse bool
	perDay int
	orders []risk.Order
	snaps  []risk.Snapshot
}

func (c *fakeChecker) Check(o risk.Order, s risk.Snapshot) risk.Verdict {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.orders = append(c.orders, o)
	c.snaps = append(c.snaps, s)
	v := risk.Verdict{Results: []risk.Result{
		{Check: risk.CheckOrderValue, Passed: true, Detail: "The order is worth less than the most one order may be."},
		{Check: risk.CheckCash, Passed: !c.refuse, Detail: "Cash covers it, made up for the test."},
	}}
	if c.perDay > 0 {
		n := 0
		for _, d := range s.DayOrders {
			if d.Strategy == o.Strategy {
				n++
			}
		}
		v.Results = append(v.Results, risk.Result{Check: risk.CheckOrderCount, Passed: n < c.perDay,
			Detail: "The day's orders are at the limit, made up for the test."})
	}
	if s.SwitchOff {
		return v
	}
	v.Results = append(v.Results, risk.Result{Check: risk.CheckSwitch, Detail: "The stop switch is on, made up for the test."})
	return v
}

func (c *fakeChecker) setPerDay(n int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.perDay = n
}

func (c *fakeChecker) setRefuse(v bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.refuse = v
}

func (c *fakeChecker) last(t *testing.T) (risk.Order, risk.Snapshot) {
	t.Helper()
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.snaps) == 0 {
		t.Fatal("the risk check was never run")
	}
	return c.orders[len(c.orders)-1], c.snaps[len(c.snaps)-1]
}

func (c *fakeChecker) calls() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.snaps)
}

const session = "2026-11-17"

func date(t *testing.T, s string) time.Time {
	t.Helper()
	d, err := time.ParseInLocation(clock.DateLayout, s, clock.Eastern)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// propose makes an order for the session and moves it as the proposal does:
// to awaiting_approval for a buy or ordinary sell, or approved for a stop.
// Then it makes any further moves given.
func (f *fixture) propose(kind signals.Kind, symbol, qty, price string, then ...orders.State) orders.Order {
	f.t.Helper()
	ctx := context.Background()
	n := orders.New{Strategy: "steady", Symbol: symbol, Date: date(f.t, session), Kind: kind,
		Quantity: money.MustParseQuantity(qty), Reason: "Made-up rule: " + symbol + " crossed its made-up line",
		StrategyHash: strings.Repeat("a", 64)}
	if price != "" {
		p := money.MustParsePrice(price)
		n.Price = &p
	}
	now := f.clock.Now()
	var o orders.Order
	err := orders.Update(ctx, f.store, func(tx *sql.Tx) error {
		var err error
		if o, _, err = orders.Create(ctx, tx, n, orders.Proposer, now); err != nil {
			return err
		}
		to := orders.AwaitingApproval
		if kind == signals.KindStopSell {
			to = orders.Approved
		}
		if o, err = orders.Move(ctx, tx, o.ID, orders.Change{To: to, Actor: orders.Risk, At: now,
			Reason: "The risk check passed.", Verdict: "Passed: Order value. Stored at proposal.\nPassed: Cash only. Stored cash line."}); err != nil {
			return err
		}
		for _, st := range then {
			if o, err = orders.Move(ctx, tx, o.ID, orders.Change{To: st, Actor: orders.Execution, At: now,
				Reason: "Moved for the test."}); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		f.t.Fatal(err)
	}
	return o
}

func (f *fixture) order(id int64) orders.Order {
	f.t.Helper()
	o, err := orders.Get(context.Background(), f.store.Reader(), id)
	if err != nil {
		f.t.Fatal(err)
	}
	return o
}

func (f *fixture) lastEvent(id int64) orders.Event {
	f.t.Helper()
	h, err := orders.History(context.Background(), f.store.Reader(), id)
	if err != nil {
		f.t.Fatal(err)
	}
	return h[len(h)-1]
}

// act posts an approval action for an order.
func (f *fixture) act(path string, id int64, headers map[string][]string) *httptest.ResponseRecorder {
	f.t.Helper()
	c, token := f.session()
	return f.postSwitch(path, token, c, headers, orderField, strconv.FormatInt(id, 10))
}

// wantApprovals checks for a 303 back to Approvals with the given result, at
// the order the action named, if it named one.
func wantApprovals(t *testing.T, w *httptest.ResponseRecorder, result string) {
	t.Helper()
	to, at, one := strings.Cut(w.Header().Get("Location"), "&at=")
	if id, anchor, _ := strings.Cut(at, "#order-"); one && (id == "" || id != anchor) {
		t.Fatalf("Location %q goes back to one order and shows another", w.Header().Get("Location"))
	}
	if w.Code != http.StatusSeeOther || to != "/approvals?result="+result {
		t.Fatalf("status %d, Location %q; want 303 to /approvals?result=%s\n%s",
			w.Code, w.Header().Get("Location"), result, w.Body)
	}
}

func (f *fixture) setNow(t *testing.T, eastern string) {
	t.Helper()
	at, err := time.ParseInLocation("2006-01-02 15:04", eastern, clock.Eastern)
	if err != nil {
		t.Fatal(err)
	}
	f.clock.Set(at)
}

func TestOrdersShowsEachOrderStillToGo(t *testing.T) {
	f := newFixture(t)
	f.recordHoldings("2026-11-16T14:00:00Z", "5000.00", holding(t, "BBB", "5", "18.00"))
	f.assignTo("steady", "BBB", "5")
	buy := f.propose(signals.KindBuy, "AAA", "10", "123.45")
	f.propose(signals.KindTrim, "BBB", "4", "")
	f.propose(signals.KindStopSell, "CCC", "7", "50.00") // a stop is not yours to decide: no row

	body := f.phonePage("/approvals")
	id := strconv.FormatInt(buy.ID, 10)
	wantIn(t, body,
		"<h1>Orders</h1>", "2 orders go out</h2>", "9:35 am ET on Tue 17 Nov, unless you decline.", "$1,234.50 of buys",
		`id="order-`+id+`"`, "AAA", "BBB", "Buy · $1,234.50", "At most $123.45 a share", "Whatever it opens at",
		"<p>Made-up rule: AAA crossed its made-up line.</p>",
		`<span class="row-label">Goes out</span><span class="row-value">9:35 am ET on Tue 17 Nov</span>`,
		// The check, run now.
		`Cash only<span class="row-meta">Cash covers it, made up for the test.</span>`,
		`action="/approvals/approve-all"`, "Approve all 2", `action="/approvals/decline"`,
		`name="order" value="`+id+`"`, `name="csrf_token"`)
	// The verdict stored at proposal is Activity's to show.
	wantNotIn(t, body, "Stored at proposal.")
	wantIn(t, f.page("/activity?show=orders"), "Order value. Stored at proposal.")
	// They go by themselves, so none asks for an approval of its own.
	wantNotIn(t, body, "CCC", "Not built yet.", "Won't go", `action="/approvals/approve"`)

	// The sell is checked first, as the send takes it, and the buy with the
	// sell counted.
	o, snap := f.checker.last(t)
	if !snap.Preview || !o.Session.Equal(date(t, session)) || o.Kind != risk.Buy || o.Symbol != "AAA" {
		t.Errorf("the last row's check was asked %+v with preview %v", o, snap.Preview)
	}
	if len(snap.DayOrders) != 1 || snap.DayOrders[0].Symbol != "BBB" {
		t.Errorf("the buy was checked against %+v, want the trim before it", snap.DayOrders)
	}
	if !snap.SwitchOff || !snap.BrokerHealthy {
		t.Errorf("snapshot switch off %v, broker healthy %v", snap.SwitchOff, snap.BrokerHealthy)
	}
}

func TestOrdersWithNothingToSend(t *testing.T) {
	f := newFixture(t)
	wantIn(t, f.page("/approvals"), "No orders right now.")
	wantNotIn(t, f.page("/"), "home-waiting")
}

// An order the check refuses says why without a tap, and Approve all leaves it
// out.
func TestARefusedOrderSaysWhyInTheOpen(t *testing.T) {
	f := newFixture(t)
	f.propose(signals.KindBuy, "AAA", "10", "12.00")
	f.checker.setRefuse(true)
	body := f.phonePage("/approvals")
	wantIn(t, body, "No orders are going out", "Won't go", "Refused by 1 of 2 risk checks")
	wantNotIn(t, body, "Approve all")
	row := body[strings.Index(body, `<li class="order order--refused"`):]
	inOrder(t, row, "</details>\n</div>\n</details>\n", `<p class="order-warning">Cash covers it, made up for the test.</p>`)
}

// TestAnOrderKeepsItsDetailsClosed checks what a row shows before a tap: the
// stock, the action, the amount and Decline. The sentence on why and the
// figures are one tap away, and the rule's working and the risk check two.
func TestAnOrderKeepsItsDetailsClosed(t *testing.T) {
	f := newFixture(t)
	f.propose(signals.KindBuy, "AAA", "10", "123.45")
	body := f.phonePage("/approvals")
	if strings.Contains(body, "<details open") {
		t.Error("something opens by itself")
	}
	row := body[strings.Index(body, `<li class="order `):]
	row = row[:strings.Index(row, "</form>")]
	inOrder(t, row, "<details>", "AAA", "Buy", "$1,234.50", "</summary>", "AAA crossed its made-up line",
		"Shares", "At most $123.45", `<details class="info">`, "More info", "Passes all 2 risk checks", "Cash only",
		"</details>", "</details>", ">Decline<")
}

// Only another device is told it cannot approve, and it gets no buttons.
func TestOnlyAnotherDeviceIsToldItCannotApprove(t *testing.T) {
	f := newFixture(t)
	f.propose(signals.KindBuy, "AAA", "10", "12.00")
	const note = "Only an approval device can approve or decline."
	body := f.page("/approvals")
	wantIn(t, body, note)
	wantNotIn(t, body, `action="/approvals/`)
	wantNotIn(t, f.phonePage("/approvals"), note)
}

// setAuto turns automatic orders on or off from the phone.
func (f *fixture) setAuto(want string) {
	f.t.Helper()
	c, token := f.session()
	w := f.postSwitch(automaticPath, token, c, fromAddr(phoneAddr), automaticField, want)
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/settings?automatic="+want+"#automatic" {
		f.t.Fatalf("turning automatic orders %s = %d to %q", want, w.Code, w.Header().Get("Location"))
	}
}

// all posts Approve all with the given orders and returns the page it leads to.
func (f *fixture) all(ids ...int64) string {
	f.t.Helper()
	c, token := f.session()
	var kv []string
	for _, id := range ids {
		kv = append(kv, orderField, strconv.FormatInt(id, 10))
	}
	w := f.postSwitch(allPath, token, c, fromAddr(phoneAddr), kv...)
	if w.Code != http.StatusSeeOther {
		f.t.Fatalf("approve all = %d\n%s", w.Code, w.Body)
	}
	return f.phonePage(w.Header().Get("Location"))
}

func TestAutomaticOrdersCanBeTurnedOff(t *testing.T) {
	f := newFixture(t)
	o := f.propose(signals.KindBuy, "AAA", "10", "12.00")
	wantIn(t, f.page("/settings"), "Orders go out at their time unless you decline them.")
	wantIn(t, f.page("/"), "1 order goes out", "unless you decline")

	// Another device cannot, and a bad value changes nothing.
	c, token := f.session()
	if w := f.postSwitch(automaticPath, token, c, fromAddr(laptopAddr), automaticField, "off"); w.Code != http.StatusForbidden {
		t.Errorf("another device turned it off: %d", w.Code)
	}
	if w := f.postSwitch(automaticPath, token, c, fromAddr(phoneAddr), automaticField, "maybe"); w.Code != http.StatusBadRequest {
		t.Errorf("a bad value = %d, want 400", w.Code)
	}
	wantIn(t, f.page("/settings"), "Orders go out at their time unless you decline them.")

	f.setAuto("off")
	wantIn(t, f.page("/settings?automatic=off"), "Automatic orders are off.", "Every order waits for your approval",
		"Automatic orders on paper")
	wantIn(t, f.page("/"), "1 order needs your approval", "By 9:35 am ET on Tue 17 Nov")
	wantIn(t, f.phonePage("/approvals"), "1 order needs your approval", "By 9:35 am ET on Tue 17 Nov", "Approve all 1", `action="/approvals/approve"`, "Approve only AAA")

	f.setAuto("on")
	wantIn(t, f.phonePage("/approvals"), "1 order goes out")
	if got := f.order(o.ID); got.State != orders.AwaitingApproval {
		t.Errorf("changing the setting moved the order to %s", got.State)
	}
}

func TestApproveAllApprovesWhatThePageListed(t *testing.T) {
	f := newFixture(t)
	f.recordHoldings("2026-11-16T14:00:00Z", "5000.00", holding(t, "BBB", "5", "18.00"))
	f.assignTo("steady", "BBB", "5")
	a := f.propose(signals.KindBuy, "AAA", "10", "12.00")
	b := f.propose(signals.KindTrim, "BBB", "4", "")
	unseen := f.propose(signals.KindBuy, "CCC", "1", "9.00")

	body := f.all(a.ID, b.ID, a.ID, 999)
	wantIn(t, body, "Approved 2 orders.", "Approve all 1")
	for _, id := range []int64{a.ID, b.ID} {
		if e := f.lastEvent(id); f.order(id).State != orders.Approved || e.Actor != orders.Operator ||
			!strings.Contains(e.Reason, "with the rest") || !strings.Contains(e.Verdict, "Passed: Cash only.") {
			t.Errorf("order %d after Approve all: %s, %+v", id, f.order(id).State, e)
		}
	}
	if got := f.order(unseen.ID); got.State != orders.AwaitingApproval {
		t.Errorf("an order the page did not list is %s", got.State)
	}

	// A second tap finds them already approved, and halts nothing.
	wantIn(t, f.all(a.ID, b.ID), "That order is no longer waiting.")
	if f.switchState().On() {
		t.Error("a second tap threw the stop switch")
	}
	wantIn(t, f.all(), "That order is no longer waiting.")
}

// With a limit of one order a day, the first is approved and the second is
// left waiting, not blocked, so declining the first lets the second in.
func TestApproveAllLeavesWhatALimitRefuses(t *testing.T) {
	f := newFixture(t)
	f.checker.setPerDay(1)
	a := f.propose(signals.KindBuy, "AAA", "10", "12.00")
	b := f.propose(signals.KindBuy, "BBB", "10", "12.00")
	wantIn(t, f.phonePage("/approvals"), "1 order goes out", "1 of 2 can go", "Approve all 1")

	wantIn(t, f.all(a.ID, b.ID), "Approved 1 order.", "Not approved: BBB: The day&#39;s orders are at the limit")
	if f.order(a.ID).State != orders.Approved || f.order(b.ID).State != orders.AwaitingApproval {
		t.Fatalf("after Approve all: %s and %s", f.order(a.ID).State, f.order(b.ID).State)
	}

	w := f.act(declinePath, a.ID, fromAddr(phoneAddr))
	wantIn(t, f.phonePage(w.Header().Get("Location")), "Declined AAA. BBB now fits instead.", "1 order goes out")
	if got := f.order(a.ID); got.State != orders.Declined {
		t.Errorf("an approved order you declined is %s", got.State)
	}
}

func TestApproveAllAfterTheSendTimeApprovesNothing(t *testing.T) {
	f := newFixture(t)
	o := f.propose(signals.KindBuy, "AAA", "10", "12.00")
	f.setNow(t, session+" 09:35")
	wantIn(t, f.all(o.ID), "Nothing was approved.", "AAA: its send time has passed.")
	if got := f.order(o.ID); got.State != orders.AwaitingApproval {
		t.Errorf("a late Approve all moved the order to %s", got.State)
	}
	// Nor can an approved order be declined once the send may have it.
	f.setNow(t, "2026-11-16 10:00")
	f.all(o.ID)
	f.setNow(t, session+" 09:35")
	wantApprovals(t, f.act(declinePath, o.ID, fromAddr(phoneAddr)), "late")
	if got := f.order(o.ID); got.State != orders.Approved {
		t.Errorf("a late decline moved the order to %s", got.State)
	}
}

func TestADeclineCanBeUndoneBeforeTheSend(t *testing.T) {
	f := newFixture(t)
	o := f.propose(signals.KindBuy, "AAA", "10", "12.00")
	wantApprovals(t, f.act(declinePath, o.ID, fromAddr(phoneAddr)), "declined")
	body := f.phonePage("/approvals")
	wantIn(t, body, `class="order order--declined"`, `action="/approvals/undo"`, "No orders are going out")
	wantNotIn(t, body, "Approve all")

	wantApprovals(t, f.act(undoPath, o.ID, fromAddr(phoneAddr)), "undone")
	// It waits again; undoing approves nothing.
	if got := f.order(o.ID); got.State != orders.AwaitingApproval {
		t.Fatalf("an undone decline is %s", got.State)
	}
	wantApprovals(t, f.act(undoPath, o.ID, fromAddr(phoneAddr)), "undone") // a second tap

	f.act(declinePath, o.ID, fromAddr(phoneAddr))
	f.setNow(t, session+" 09:35")
	wantApprovals(t, f.act(undoPath, o.ID, fromAddr(phoneAddr)), "stays")
	wantNotIn(t, f.phonePage("/approvals"), "AAA")
	if got := f.order(o.ID); got.State != orders.Declined {
		t.Errorf("a decline undone after the send time is %s", got.State)
	}
	wantApprovals(t, f.act(undoPath, 999, fromAddr(phoneAddr)), "gone")
}

// A change between paper and live declines every waiting order, so a
// decline from before it cannot be taken back after it.
func TestADeclineStaysAfterAModeChange(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	if _, err := limits.RecordMode(ctx, f.store, config.ModePaper, f.clock.Now().Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	o := f.propose(signals.KindBuy, "AAA", "10", "12.00")
	f.act(declinePath, o.ID, fromAddr(phoneAddr))
	wantApprovals(t, f.act(undoPath, o.ID, fromAddr(phoneAddr)), "undone")
	f.act(declinePath, o.ID, fromAddr(phoneAddr))
	if _, err := limits.RecordMode(ctx, f.store, config.ModeLive, f.clock.Now().Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	wantApprovals(t, f.act(undoPath, o.ID, fromAddr(phoneAddr)), "stays")
	if got := f.order(o.ID); got.State != orders.Declined {
		t.Errorf("the order is %s", got.State)
	}
}

// The first record of the paper_only strategies has nothing before it to
// compare with, so a decline from before it stays too.
func TestADeclineStaysAfterPaperOnlyIsFirstRecorded(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	o := f.propose(signals.KindBuy, "AAA", "10", "12.00")
	f.act(declinePath, o.ID, fromAddr(phoneAddr))
	if err := orders.Update(ctx, f.store, func(tx *sql.Tx) error {
		return limits.RecordPaperOnly(ctx, tx, &config.Strategy{}, f.clock.Now().Add(time.Minute))
	}); err != nil {
		t.Fatal(err)
	}
	wantApprovals(t, f.act(undoPath, o.ID, fromAddr(phoneAddr)), "stays")
}

// A halt declines every waiting order, so a decline from before it cannot be
// taken back, even after the switch is reset.
func TestADeclineStaysAfterAHalt(t *testing.T) {
	f := newFixture(t)
	o := f.propose(signals.KindBuy, "AAA", "10", "12.00")
	f.act(declinePath, o.ID, fromAddr(phoneAddr))
	if _, _, err := f.stop.Throw(context.Background(), halt.Operator, "Pressed for the test."); err != nil {
		t.Fatal(err)
	}
	wantApprovals(t, f.act(undoPath, o.ID, fromAddr(phoneAddr)), "stays")
	st := f.switchState()
	if _, err := f.stop.Reset(context.Background(), halt.ResetRequest{Reason: "Looked at it.", Device: phoneAddr, Through: st.Newest()}); err != nil {
		t.Fatal(err)
	}
	wantApprovals(t, f.act(undoPath, o.ID, fromAddr(phoneAddr)), "stays")
	if got := f.order(o.ID); got.State != orders.Declined {
		t.Errorf("the order is %s", got.State)
	}
}

// With the stop switch on nothing goes, and the page says so once.
func TestOrdersSaysWhenEverythingIsHeld(t *testing.T) {
	f := newFixture(t)
	if _, _, err := f.stop.Throw(context.Background(), halt.Operator, "Pressed for the test."); err != nil {
		t.Fatal(err)
	}
	f.propose(signals.KindBuy, "AAA", "10", "12.00")
	body := f.phonePage("/approvals")
	wantIn(t, body, "No order goes out for now.", "The stop switch is on, made up for the test.", "1 order on hold", ">Decline<")
	wantNotIn(t, body, "Approve all", "1 order goes out")
	wantIn(t, f.page("/"), "1 order on hold")
}

func TestApproveRechecksAndApproves(t *testing.T) {
	f := newFixture(t)
	o := f.propose(signals.KindBuy, "AAA", "10", "12.00")
	before := f.checker.calls()
	wantApprovals(t, f.act(approvePath, o.ID, fromAddr(phoneAddr)), "approved")
	if f.checker.calls() != before+1 {
		t.Error("approving did not run the risk check again")
	}
	ro, snap := f.checker.last(t)
	if !snap.Preview || ro.Kind != risk.Buy || !ro.Price.Equal(money.MustParsePrice("12.00")) {
		t.Errorf("approval checked %+v, preview %v", ro, snap.Preview)
	}
	got := f.order(o.ID)
	e := f.lastEvent(o.ID)
	if got.State != orders.Approved || e.Actor != orders.Operator || e.From != orders.AwaitingApproval {
		t.Fatalf("after approve: state %s, last event %+v", got.State, e)
	}
	if !strings.Contains(e.Reason, phoneAddr) || !strings.Contains(e.Verdict, "Passed: Cash only.") {
		t.Errorf("the approval's history row = %+v", e)
	}
	wantIn(t, f.page("/approvals?result=approved"), "Approved.", `class="order order--approved"`, "1 order goes out")

	// Approving it again changes nothing and halts nothing.
	wantApprovals(t, f.act(approvePath, o.ID, fromAddr(phoneAddr)), "gone")
	if f.switchState().On() {
		t.Error("a second tap threw the stop switch")
	}
}

// notApproved taps Approve on an order the check refuses, and returns the page
// it leads to.
func (f *fixture) notApproved(id int64) string {
	f.t.Helper()
	w := f.act(approvePath, id, fromAddr(phoneAddr))
	if w.Code != http.StatusSeeOther || !strings.HasPrefix(w.Header().Get("Location"), "/approvals?"+noticeParam+"=") {
		f.t.Fatalf("a refused approval = %d to %q", w.Code, w.Header().Get("Location"))
	}
	if got := f.order(id).State; got != orders.AwaitingApproval {
		f.t.Errorf("a refused approval moved the order to %s", got)
	}
	return f.phonePage(w.Header().Get("Location"))
}

func TestARefusedApprovalLeavesTheOrderWaiting(t *testing.T) {
	f := newFixture(t)
	o := f.propose(signals.KindBuy, "AAA", "10", "12.00")
	f.checker.setRefuse(true)
	wantIn(t, f.notApproved(o.ID), "AAA was not approved.", "Cash covers it, made up for the test. The order still waits.")
	f.checker.setRefuse(false)
	wantApprovals(t, f.act(approvePath, o.ID, fromAddr(phoneAddr)), "approved")
}

func TestDeclineDeclines(t *testing.T) {
	f := newFixture(t)
	o := f.propose(signals.KindSell, "BBB", "4", "")
	wantApprovals(t, f.act(declinePath, o.ID, fromAddr(phoneIPv6)), "declined")
	got, e := f.order(o.ID), f.lastEvent(o.ID)
	if got.State != orders.Declined || e.Actor != orders.Operator || !strings.Contains(e.Reason, "You declined it") {
		t.Fatalf("after decline: state %s, last event %+v", got.State, e)
	}
	// A declined order cannot then be approved.
	wantApprovals(t, f.act(approvePath, o.ID, fromAddr(phoneAddr)), "gone")
	if f.order(o.ID).State != orders.Declined {
		t.Error("a declined order was approved")
	}
}

func TestApprovalActionsNeedAnApprovalDeviceAndAToken(t *testing.T) {
	f := newFixture(t)
	o := f.propose(signals.KindBuy, "AAA", "10", "12.00")
	for _, path := range []string{approvePath, declinePath, undoPath, allPath} {
		if w := f.act(path, o.ID, fromAddr(laptopAddr)); w.Code != http.StatusForbidden {
			t.Errorf("%s from another device = %d, want 403", path, w.Code)
		}
		c, _ := f.session()
		if w := f.postSwitch(path, "", c, fromAddr(phoneAddr), orderField, strconv.FormatInt(o.ID, 10)); w.Code != http.StatusForbidden {
			t.Errorf("%s without a token = %d, want 403", path, w.Code)
		}
		if w := f.do(req{method: http.MethodGet, path: path}); w.Code == http.StatusOK || w.Code == http.StatusSeeOther {
			t.Errorf("GET %s = %d", path, w.Code)
		}
	}
	if got := f.order(o.ID); got.State != orders.AwaitingApproval {
		t.Errorf("a refused action moved the order to %s", got.State)
	}
}

func TestAnApprovalAfterExpiryIsRefused(t *testing.T) {
	f := newFixture(t)
	o := f.propose(signals.KindBuy, "AAA", "10", "12.00")

	// The session's after-close declines it, as the after-close job does.
	f.setNow(t, session+" 16:30")
	logger, _ := loggingtest.New(t)
	p, err := proposal.New(proposal.Config{Store: f.store, Clock: f.clock, Calendar: clock.NYSE(),
		Strategy: &config.Strategy{Limits: config.Limits{BuyLimitMargin: config.MustDecimal("0.005")}},
		Checker:  f.checker, Switch: f.stop, Notifier: notify.Nowhere, Logger: logger,
		BrokerHealthy: func(context.Context) bool { return true }, Mode: config.ModePaper})
	if err != nil {
		t.Fatal(err)
	}
	if n, err := p.Expire(context.Background(), date(t, session)); err != nil || n != 1 {
		t.Fatalf("Expire = %d, %v", n, err)
	}

	wantApprovals(t, f.act(approvePath, o.ID, fromAddr(phoneAddr)), "expired")
	got, e := f.order(o.ID), f.lastEvent(o.ID)
	if got.State != orders.Declined || e.Actor != orders.Expiry {
		t.Fatalf("an expired order was moved: state %s, last event %+v", got.State, e)
	}
	wantIn(t, f.page("/approvals?result=expired"), "That order has expired.", "No orders right now.")
	if f.switchState().On() {
		t.Error("approving an expired order threw the stop switch")
	}
	// Orders shows what happened.
	wantIn(t, f.page("/activity?show=orders"), "Waiting to Declined, by expiry",
		"It was still waiting at the end of its trading day, 2026-11-17.")
}

func TestAnApprovalAfterTheSendIsRefused(t *testing.T) {
	f := newFixture(t)
	o := f.propose(signals.KindBuy, "AAA", "10", "12.00")
	f.setAuto("off")
	f.setNow(t, session+" 09:35")

	body := f.phonePage("/approvals")
	wantIn(t, body, "Too late", `action="/approvals/decline"`)
	wantNotIn(t, body, `action="/approvals/approve"`, "Approve all")

	wantApprovals(t, f.act(approvePath, o.ID, fromAddr(phoneAddr)), "late")
	if got := f.order(o.ID); got.State != orders.AwaitingApproval {
		t.Fatalf("a late approval moved the order to %s", got.State)
	}
	// It can still be declined.
	wantApprovals(t, f.act(declinePath, o.ID, fromAddr(phoneAddr)), "declined")
}

func TestAnApprovedOrderNeverSentExpires(t *testing.T) {
	f := newFixture(t)
	o := f.propose(signals.KindBuy, "AAA", "10", "12.00")
	wantApprovals(t, f.act(approvePath, o.ID, fromAddr(phoneAddr)), "approved")

	f.setNow(t, session+" 16:30")
	logger, _ := loggingtest.New(t)
	if _, err := execution.ExpireUnsent(context.Background(), f.store, f.stop, f.clock, logger, date(t, session)); err != nil {
		t.Fatal(err)
	}
	if got := f.order(o.ID); got.State != orders.Expired {
		t.Fatalf("state %s, want expired", got.State)
	}
	wantIn(t, f.page("/activity?show=orders"), "Waiting to Approved, by you", "Approved to Expired, by expiry")
}

func TestAnUnknownOrderIsNotChanged(t *testing.T) {
	f := newFixture(t)
	for _, id := range []string{"", "0", "-3", "abc", "999"} {
		c, token := f.session()
		wantApprovals(t, f.postSwitch(approvePath, token, c, fromAddr(phoneAddr), orderField, id), "gone")
	}
	if n := f.rows("order_history"); n != 0 {
		t.Errorf("%d history rows were written", n)
	}
}

func TestTheApprovalSnapshotReadsHoldingsCashAndTheSessionsOrders(t *testing.T) {
	f := newFixture(t)
	f.recordPrices("2026-11-13",
		priceCheck{symbol: "AAA", outcome: "agreed", close: "11.00"},
		priceCheck{symbol: "BBB", held: true, outcome: "agreed", close: "21.00"})
	f.recordPrices("2026-11-16",
		priceCheck{symbol: "AAA", outcome: "agreed", close: "12.00"},
		priceCheck{symbol: "BBB", held: true, outcome: "agreed", close: "20.00"})
	f.recordHoldings("2026-11-16T14:00:00Z", "1000.00", holding(t, "BBB", "5", "18.00"))
	approved := f.propose(signals.KindAdd, "BBB", "2", "20.10")
	wantApprovals(t, f.act(approvePath, approved.ID, fromAddr(phoneAddr)), "approved")
	f.propose(signals.KindBuy, "DDD", "1", "5.00") // waiting: does not count
	o := f.propose(signals.KindBuy, "AAA", "10", "12.00")
	if _, _, err := f.stop.Throw(context.Background(), halt.Operator, "Pressed for the test."); err != nil {
		t.Fatal(err)
	}

	f.act(approvePath, o.ID, fromAddr(phoneAddr))
	_, snap := f.checker.last(t)
	if !snap.Held["BBB"].Equal(money.MustParseQuantity("5")) || !snap.Cash.Equal(money.MustParseMoney("1000.00")) {
		t.Errorf("held %v, cash %s", snap.Held, snap.Cash)
	}
	if !snap.LastCloses["AAA"].Equal(money.MustParsePrice("12.00")) {
		t.Errorf("last closes %v", snap.LastCloses)
	}
	// Each strategy's daily loss is measured from the closes of the day
	// before.
	if !snap.PriorCloses["BBB"].Equal(money.MustParsePrice("21.00")) || !snap.PriorCloses["AAA"].Equal(money.MustParsePrice("11.00")) {
		t.Errorf("prior closes %v, want the 2026-11-13 closes", snap.PriorCloses)
	}
	if len(snap.DayOrders) != 1 || snap.DayOrders[0].Symbol != "BBB" || !snap.DayOrders[0].Open ||
		!snap.DayOrders[0].Value.Equal(money.MustParseMoney("40.20")) {
		t.Errorf("day orders %+v, want the approved BBB add only", snap.DayOrders)
	}
	if snap.SwitchOff {
		t.Error("the snapshot missed the stop switch")
	}
}

// An unpriced holding has no close in the snapshot, so a check that values a
// book holding it refuses: it fails closed.
func TestAnUnpricedHoldingHasNoClose(t *testing.T) {
	f := newFixture(t)
	f.recordHoldings("2026-11-16T14:00:00Z", "1000.00", holding(t, "BBB", "5", "18.00"))
	o := f.propose(signals.KindBuy, "AAA", "10", "12.00")
	wantApprovals(t, f.act(approvePath, o.ID, fromAddr(phoneAddr)), "approved")
	_, snap := f.checker.last(t)
	if _, ok := snap.LastCloses["BBB"]; ok || !snap.Cash.Equal(money.MustParseMoney("1000.00")) {
		t.Errorf("last closes %v, cash %s; want no close for BBB", snap.LastCloses, snap.Cash)
	}
}

func TestHomeLinksToTheOrders(t *testing.T) {
	f := newFixture(t)
	f.recordHoldings("2026-11-16T14:00:00Z", "5000.00", holding(t, "BBB", "5", "18.00"))
	f.assignTo("steady", "BBB", "5")
	f.propose(signals.KindBuy, "AAA", "10", "12.00")
	// Home's bar is one link to Orders.
	wantIn(t, f.page("/"), "1 order goes out", `<a class="card home-waiting" id="orders-bar" data-live href="/approvals">`)
	f.propose(signals.KindTrim, "BBB", "4", "")
	wantIn(t, f.page("/"), "2 orders go out")
}

func TestOrdersListsEachOrderWithItsHistoryAndFills(t *testing.T) {
	f := newFixture(t)
	wantIn(t, f.page("/activity?show=orders"), "No orders yet.")

	o := f.propose(signals.KindBuy, "AAA", "1500", "12.35", orders.Approved, orders.Submitted, orders.Accepted)
	ctx := context.Background()
	err := orders.Update(ctx, f.store, func(tx *sql.Tx) error {
		_, _, err := orders.RecordFill(ctx, tx, o.ID, orders.NewFill{Date: date(t, session),
			Quantity: money.MustParseQuantity("1000"), Price: money.MustParsePrice("12.30"),
			Reason: "Made-up fill at the open.", Actor: orders.Broker, At: f.clock.Now()})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	f.propose(signals.KindTrim, "BBB", "4", "")

	body := f.page("/activity?show=orders")
	wantIn(t, body,
		"Tue 17 Nov 2026", "AAA", "BBB", "Partly filled", ">Waiting</span>",
		"Day limit $12.35", "1500",
		"Made by the proposal: Proposed",
		"Proposed to Waiting, by the risk check",
		"Accepted by the broker to Partly filled, by the broker",
		"1000 shares at $12.30", "$12,300.00", "Made-up fill at the open.",
		"Filled", "1000 of 1500 shares, $12,300.00",
		"Order value. Stored at proposal.")
	wantNotIn(t, body, "Not built yet.")
}

// The page works through the orders as the send does: approved orders count
// against each other in turn, and a sell that waits gives way to your buy.
func TestThePagePlansAsTheSendDoes(t *testing.T) {
	f := newFixture(t)
	first := f.propose(signals.KindBuy, "AAA", "1", "12.00", orders.Approved)
	second := f.propose(signals.KindBuy, "CCC", "1", "12.00", orders.Approved)
	f.checker.setPerDay(1)
	page := f.phonePage("/approvals")
	wantIn(t, page, fmt.Sprintf(`order--approved" id="order-%d"`, first.ID), fmt.Sprintf(`order--refused" id="order-%d"`, second.ID))

	g := newFixture(t)
	g.recordHoldings("2026-11-16T14:00:00Z", "5000.00", holding(t, "BBB", "5", "20.00"))
	g.assignTo("steady", "BBB", "5")
	sell := g.propose(signals.KindTrim, "BBB", "2", "")
	buy := g.propose(signals.KindBuy, "AAA", "1", "12.00", orders.Approved)
	g.checker.setPerDay(1)
	wantIn(t, g.phonePage("/approvals"), fmt.Sprintf(`order--refused" id="order-%d"`, sell.ID), fmt.Sprintf(`order--approved" id="order-%d"`, buy.ID))
}

// A late send still takes a waiting order for a while, so the page does not
// call it too late until then, and Decline works all along.
func TestAWaitingOrderCanGoForAWhileAfterItsTime(t *testing.T) {
	f := newFixture(t)
	o := f.propose(signals.KindBuy, "AAA", "1", "12.00")
	f.setNow(t, "2026-11-17 09:45")
	page := f.phonePage("/approvals")
	wantIn(t, page, "1 order is due now", fmt.Sprintf(`order--due" id="order-%d"`, o.ID), `action="/approvals/decline"`)
	wantNotIn(t, page, "Approve all", "goes out unless", " can go")
	f.setNow(t, "2026-11-17 09:51")
	wantIn(t, f.phonePage("/approvals"), fmt.Sprintf(`order--late" id="order-%d"`, o.ID))
}

// A protective stop is never yours to decline, and asking does no harm.
func TestAProtectiveStopIsNotDeclined(t *testing.T) {
	f := newFixture(t)
	o := f.propose(signals.KindStopSell, "AAA", "5", "9.00")
	wantApprovals(t, f.act(declinePath, o.ID, fromAddr(phoneAddr)), "gone")
	if got := f.order(o.ID).State; got != orders.Approved {
		t.Errorf("the stop is %s", got)
	}
	if st, err := halt.Active(context.Background(), f.store.Reader()); err != nil || st.On() {
		t.Errorf("halted: %+v, %v", st, err)
	}
}

// With the setting unreadable, nothing waiting goes, the page says so, and an
// approved order can still be declined.
func TestAnUnreadableSettingDoesNotStopADecline(t *testing.T) {
	f := newFixture(t)
	o := f.propose(signals.KindBuy, "AAA", "1", "12.00", orders.Approved)
	f.propose(signals.KindBuy, "CCC", "1", "12.00")
	if _, err := f.store.Writer().Exec(`INSERT INTO settings_changes (changed_at, setting, new_value, source)
		VALUES ('2026-99-99T99:99:99.000000000Z', ?, 'on', 'phone')`, limits.AutomaticPaper); err != nil {
		t.Fatal(err)
	}
	wantIn(t, f.phonePage("/approvals"), "1 order needs your approval")
	wantApprovals(t, f.act(declinePath, o.ID, fromAddr(phoneAddr)), "declined")
	if got := f.order(o.ID).State; got != orders.Declined {
		t.Errorf("the order is %s", got)
	}
}

// With automatic orders off nothing ahead of it is sure to go, so an order
// only the waiting ones crowd out can still be approved by itself.
func TestACrowdedOutOrderCanBeApprovedAlone(t *testing.T) {
	f := newFixture(t)
	f.propose(signals.KindBuy, "AAA", "1", "12.00")
	last := f.propose(signals.KindBuy, "CCC", "1", "12.00")
	f.checker.setPerDay(1)
	page := f.phonePage("/approvals")
	wantIn(t, page, "The orders ahead of it reach a limit. Decline one of them to make room.")
	wantNotIn(t, page, "Approve only")

	f.setAuto("off")
	wantIn(t, f.phonePage("/approvals"), "Approve only AAA", "Approve only CCC")
	wantApprovals(t, f.act(approvePath, last.ID, fromAddr(phoneAddr)), "approved")
	page = f.phonePage("/approvals")
	wantIn(t, page, fmt.Sprintf(`order--approved" id="order-%d"`, last.ID), "orders are at the limit")
	wantNotIn(t, page, "Approve only")
}

// The tab's count is the page's: an order that won't go, or that you have
// approved, needs nothing from you.
func TestTheTabCountsWhatThePageCounts(t *testing.T) {
	f := newFixture(t)
	o := f.propose(signals.KindBuy, "AAA", "1", "12.00")
	f.propose(signals.KindBuy, "CCC", "1", "12.00")
	f.checker.setPerDay(1)
	wantIn(t, f.page("/settings"), `aria-label="Orders, 1 waiting"`)
	f.all(o.ID)
	wantNotIn(t, f.page("/settings"), "views-badge")
}

// With only declined orders left, the page still says the switch is on, and
// offers no Undo that would fail.
func TestADeclinedOrderAloneStillShowsTheHold(t *testing.T) {
	f := newFixture(t)
	o := f.propose(signals.KindBuy, "AAA", "1", "12.00")
	wantApprovals(t, f.act(declinePath, o.ID, fromAddr(phoneAddr)), "declined")
	wantIn(t, f.phonePage("/approvals"), "Undo")
	if _, _, err := f.stop.Throw(context.Background(), halt.Operator, "made up"); err != nil {
		t.Fatal(err)
	}
	page := f.phonePage("/approvals")
	wantIn(t, page, "No order goes out for now.", "No orders are going out")
	wantNotIn(t, page, "Undo", "0 orders on hold")
	wantNotIn(t, f.page("/"), `class="stop-link"`)
}

// Sends are planned one at a time: with automatic orders off, one that waits
// for you holds no place against one you approved for a later send, and the
// 09:35 send comes before a strategy's own run at 09:35.
func TestSendsArePlannedOneAtATime(t *testing.T) {
	f := newFixture(t)
	s := f.srv
	at := func(hour, minute int) *time.Time {
		v := time.Date(2026, 11, 17, hour, minute, 0, 0, clock.Eastern)
		return &v
	}
	day := date(t, session)
	daily := orders.Order{Date: day, Strategy: "steady", State: orders.AwaitingApproval}
	run := orders.Order{Date: day, Strategy: "coin", SendAt: at(10, 0), State: orders.Approved}
	if s.place(daily) != 0 || s.place(orders.Order{Date: day, Strategy: "coin", SendAt: at(9, 35)}) == 0 {
		t.Error("the 09:35 send does not come first")
	}
	for _, tc := range []struct {
		state string
		o     orders.Order
		want  int
	}{
		{cardAsking, run, 0},
		{cardGoing, run, 1},
		{cardApproved, run, 1},
		{cardDue, run, 0},
		{cardDue, daily, 1},
		{cardAsking, daily, 1},
	} {
		all, own := s.ahead(tc.o, []placed{{order: daily, state: tc.state}})
		if len(all) != tc.want || (len(own) == 1) != (tc.state == cardApproved) {
			t.Errorf("%s against %s: %d counted, %d yours; want %d", tc.state, tc.o.Strategy, len(all), len(own), tc.want)
		}
	}
}

// The tab's count needs each order's risk check, so a page that has already
// run them doesn't do it again.
func TestAPageChecksEachOrderOnce(t *testing.T) {
	f := newFixture(t)
	for _, sym := range []string{"AAA", "BBB", "CCC"} {
		f.propose(signals.KindBuy, sym, "1", "12.00")
	}
	for _, path := range []string{"/", "/approvals", "/settings"} {
		before := f.checker.calls()
		f.page(path)
		if n := f.checker.calls() - before; n != 3 {
			t.Errorf("%s ran the risk check %d times for 3 orders", path, n)
		}
	}
}

// A tap far down the list comes back to its order, which shows the outcome;
// an action on no order the page still shows says it at the top.
func TestATapComesBackToItsOrder(t *testing.T) {
	f := newFixture(t)
	first := f.propose(signals.KindBuy, "AAA", "10", "12.00")
	second := f.propose(signals.KindBuy, "BBB", "5", "20.00")
	n := strconv.FormatInt(second.ID, 10)
	row := func(body string, id int64) string {
		body = body[strings.Index(body, `id="order-`+strconv.FormatInt(id, 10)+`"`):]
		body, _, _ = strings.Cut(body, `<li class="order `) // the last row runs to the page's end
		return body
	}
	for _, c := range []struct{ path, result, title string }{
		{declinePath, "declined", "Declined."}, {undoPath, "undone", "Decline undone."}, {approvePath, "approved", "Approved."},
	} {
		w := f.act(c.path, second.ID, fromAddr(phoneAddr))
		if want := "/approvals?result=" + c.result + "&at=" + n + "#order-" + n; w.Header().Get("Location") != want {
			t.Fatalf("%s goes back to %q, want %q", c.path, w.Header().Get("Location"), want)
		}
		body := f.phonePage(w.Header().Get("Location"))
		inOrder(t, body, `id="order-`+n+`"`, "<strong>"+c.title+"</strong>")
		wantNotIn(t, row(body, first.ID), c.title)
		if got := strings.Count(body, "<strong>"+c.title+"</strong>"); got != 1 {
			t.Errorf("%q shows %d times, want once", c.title, got)
		}
	}

	// An order the page does not show, or a made-up one, leaves it at the top.
	for _, at := range []string{"", "&at=999", "&at=made-up"} {
		inOrder(t, f.phonePage("/approvals?result=gone"+at), "That order is no longer waiting.", `id="orders-`)
	}
}

// The rule that decides an order's fate is on the page, not behind a tap, and
// Approve all is the main button only when nothing goes without it.
func TestOrdersSaysItsRuleAndWhetherApprovingIsNeeded(t *testing.T) {
	f := newFixture(t)
	f.propose(signals.KindBuy, "AAA", "10", "12.00")
	body := f.phonePage("/approvals")
	wantIn(t, body, `<p class="batch-meta">9:35 am ET on Tue 17 Nov, unless you decline.</p>`,
		`<button type="submit" class="batch-optional">Approve all 1 (optional)</button>`)
	wantNotIn(t, body, "won't go")

	f.setAuto("off")
	body = f.phonePage("/approvals")
	wantIn(t, body, `<p class="batch-meta">By 9:35 am ET on Tue 17 Nov, or it expires.</p>`,
		`<button type="submit" class="button button--primary button--full">Approve all 1</button>`)
	wantNotIn(t, body, "optional)")
}
