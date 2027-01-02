package web

import (
	"context"
	"database/sql"
	"fmt"
	"html"
	"regexp"
	"strconv"
	"testing"
	"time"

	"github.com/alexherrero/sherwood/internal/config"
	"github.com/alexherrero/sherwood/internal/halt"
	"github.com/alexherrero/sherwood/internal/limits"
	"github.com/alexherrero/sherwood/internal/orders"
	"github.com/alexherrero/sherwood/internal/risk"
)

// overFixture has the real risk check, and three hand buys approved for
// test-hold, which takes three orders a day.
func overFixture(t *testing.T) *fixture {
	t.Helper()
	f := handFixture(t, false, func(_ *fixture, c *Config) { c.Checker = risk.Standard{} })
	for i, sym := range []string{"AAPL", "KO", "MSFT"} {
		f.placeHand("test-hold", phoneAddr, "over-"+strconv.Itoa(i), handSide, "buy", handSymbol, sym, handShares, "1")
	}
	return f
}

// fourth is a hand buy the day's count refuses.
func (f *fixture) fourth(shares string) orders.Order {
	f.t.Helper()
	f.placeHand("test-hold", phoneAddr, "over-4", handSide, "buy", handSymbol, "AAPL", handShares, shares)
	list := f.ordersFor(session)
	o := list[len(list)-1]
	if o.State != orders.Blocked {
		f.t.Fatalf("the fourth order is %s", o.State)
	}
	return o
}

// waits puts a refused order back to waiting, as one the rules proposed.
func (f *fixture) waits(o orders.Order) {
	f.t.Helper()
	if err := orders.Update(context.Background(), f.store, func(tx *sql.Tx) error {
		_, err := orders.Reopen(context.Background(), tx, o.ID, "made up", f.clock.Now())
		return err
	}); err != nil {
		f.t.Fatal(err)
	}
}

// An order refused before sherwood moved between paper and live can't be sent
// anyway after it, as one refused before a halt can't.
func TestARefusalFromBeforeAModeChangeStands(t *testing.T) {
	f := overFixture(t)
	ctx := context.Background()
	if _, err := limits.RecordMode(ctx, f.store, config.ModePaper, f.clock.Now().Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	o := f.fourth("1")
	over := shownLimits(f.phonePage("/approvals"))
	if len(over) == 0 {
		t.Fatal("the page does not offer to send the refused order anyway")
	}
	if _, err := limits.RecordMode(ctx, f.store, config.ModeLive, f.clock.Now().Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if got := shownLimits(f.phonePage("/approvals")); len(got) != 0 {
		t.Errorf("the page still offers to go over %q", got)
	}
	f.sendAnyway(o.ID, over...)
	if got := f.order(o.ID); got.State != orders.Blocked {
		t.Errorf("the order is %s, want blocked", got.State)
	}
}

var limitInput = regexp.MustCompile(`name="limit" value="([^"]*)"`)

// sendAnyway posts Send anyway with the limits given.
func (f *fixture) sendAnyway(id int64, limits ...string) string {
	f.t.Helper()
	c, token := f.session()
	fields := []string{orderField, strconv.FormatInt(id, 10)}
	for _, l := range limits {
		fields = append(fields, overField, l)
	}
	return f.phonePage(f.postSwitch(overridePath, token, c, fromAddr(phoneAddr), fields...).Header().Get("Location"))
}

// shownLimits are the limits the page's Send anyway form would go over.
func shownLimits(page string) []string {
	var out []string
	for _, m := range limitInput.FindAllStringSubmatch(page, -1) {
		out = append(out, html.UnescapeString(m[1]))
	}
	return out
}

// With the day's orders used up, the fourth can still be sent, whether it
// waits or was refused outright. The other three still go.
func TestAnOrderOverALimitCanBeSentAnyway(t *testing.T) {
	for name, waiting := range map[string]bool{"waiting": true, "refused when proposed": false} {
		t.Run(name, func(t *testing.T) {
			f := overFixture(t)
			o := f.fourth("1")
			if waiting {
				f.waits(o)
			}
			page := f.phonePage("/approvals")
			wantIn(t, page, fmt.Sprintf(`order--refused" id="order-%d"`, o.ID), "This goes over a limit you set", "Send AAPL anyway",
				"3 orders were already sent or approved today; the limit is 3 a day.")
			got := shownLimits(page)
			if len(got) != 1 || got[0] != risk.CheckOrderCount {
				t.Fatalf("limits shown %q", got)
			}
			wantNotIn(t, f.page("/approvals"), "Send anyway", overridePath)

			page = f.sendAnyway(o.ID, got...)
			wantIn(t, page, "AAPL will be sent anyway.", "Sending anyway", "4 orders go out", ">Overridden<")
			wantNotIn(t, page, "order--refused", "leaves no room")
			now := f.order(o.ID)
			if now.State != orders.Approved || len(now.Overrides) != 1 {
				t.Fatalf("order %+v", now)
			}
			if e := f.lastEvent(o.ID); e.Actor != orders.Operator {
				t.Errorf("last event %+v", e)
			}

			// Declined and taken back, it is over the limit again.
			wantApprovals(t, f.act(declinePath, o.ID, fromAddr(phoneAddr)), "declined")
			wantApprovals(t, f.act(undoPath, o.ID, fromAddr(phoneAddr)), "undone")
			wantIn(t, f.phonePage("/approvals"), fmt.Sprintf(`order--refused" id="order-%d"`, o.ID), "Send AAPL anyway")
			if got := f.order(o.ID); len(got.Overrides) != 0 {
				t.Errorf("overrides left after a decline: %q", got.Overrides)
			}
		})
	}
}

// It goes over only a limit the page showed, and never over the cash.
func TestSendAnywayStopsAtWhatWasNotShown(t *testing.T) {
	f := overFixture(t)
	o := f.fourth("1")
	wantIn(t, f.sendAnyway(o.ID), "AAPL still won&#39;t go.", "Another limit stops it now")
	wantIn(t, f.sendAnyway(o.ID, risk.CheckCash, risk.CheckOrderValue), "Another limit stops it now")
	if got := f.order(o.ID).State; got != orders.Blocked {
		t.Errorf("the order is %s", got)
	}

	g := overFixture(t)
	dear := g.fourth("60") // more than the book's cash
	wantNotIn(t, g.phonePage("/approvals"), "Send AAPL anyway")
	wantIn(t, g.sendAnyway(dear.ID, risk.CheckOrderCount, risk.CheckOrderValue, risk.CheckStockShare, risk.CheckCash),
		"AAPL still won&#39;t go.", "A strategy buys only with its own cash.")
	if got := g.order(dear.ID).State; got != orders.Blocked {
		t.Errorf("the order is %s", got)
	}
}

// Room that has opened since makes it an ordinary approval, with no override.
func TestSendAnywayWithRoomIsAnApproval(t *testing.T) {
	f := overFixture(t)
	o := f.fourth("1")
	wantApprovals(t, f.act(declinePath, f.ordersFor(session)[0].ID, fromAddr(phoneAddr)), "declined")
	page := f.phonePage("/approvals")
	wantIn(t, page, "It would pass now.", "Send AAPL anyway")
	f.sendAnyway(o.ID, shownLimits(page)...)
	if got := f.order(o.ID); got.State != orders.Approved || len(got.Overrides) != 0 {
		t.Errorf("order %s, overrides %q", got.State, got.Overrides)
	}
}

// An approved order a limit has stopped since can be sent anyway too.
func TestAnApprovedOrderStoppedSinceCanBeSentAnyway(t *testing.T) {
	f := overFixture(t)
	f.tightenStrategy("test-hold", "max_orders_per_day", "2", phoneAddr)
	o := f.ordersFor(session)[2]
	page := f.phonePage("/approvals")
	wantIn(t, page, fmt.Sprintf(`order--refused" id="order-%d"`, o.ID), "Send MSFT anyway")
	wantIn(t, f.sendAnyway(o.ID, shownLimits(page)...), "MSFT will be sent anyway.", "3 orders go out")
	hist, err := orders.History(context.Background(), f.store.Reader(), o.ID)
	if err != nil {
		t.Fatal(err)
	}
	if st, err := orders.Replay(o.Kind, hist); err != nil || st != orders.Approved {
		t.Errorf("replay = %s, %v", st, err)
	}
}

// A halt ends it: nothing refused before one comes back, during it or after.
func TestAHaltEndsSendAnyway(t *testing.T) {
	f := overFixture(t)
	o := f.fourth("1")
	if _, _, err := f.stop.Throw(context.Background(), halt.Operator, "made up"); err != nil {
		t.Fatal(err)
	}
	stays := func() {
		t.Helper()
		wantNotIn(t, f.phonePage("/approvals"), "Send AAPL anyway")
		f.sendAnyway(o.ID, risk.CheckOrderCount)
		if got := f.order(o.ID).State; got != orders.Blocked {
			t.Errorf("the order is %s", got)
		}
	}
	stays()
	st := f.switchState()
	if _, err := f.stop.Reset(context.Background(), halt.ResetRequest{Reason: "Looked at it.", Device: phoneAddr, Through: st.Newest()}); err != nil {
		t.Fatal(err)
	}
	stays()
}

func TestSendAnywayNeedsAnApprovalDevice(t *testing.T) {
	f := overFixture(t)
	o := f.fourth("1")
	c, token := f.session()
	w := f.postSwitch(overridePath, token, c, nil, orderField, strconv.FormatInt(o.ID, 10), overField, risk.CheckOrderCount)
	if w.Code == 303 || f.order(o.ID).State != orders.Blocked {
		t.Errorf("status %d, order %s", w.Code, f.order(o.ID).State)
	}
}

// An approved order a limit has stopped takes no place on the page, so it must
// not be what refuses Send anyway for a reason the page never showed.
func TestAStoppedOrderDoesNotRefuseSendAnyway(t *testing.T) {
	f := handFixture(t, false, func(_ *fixture, c *Config) { c.Checker = risk.Standard{} })
	for _, token := range []string{"a", "b"} {
		f.placeHand("test-hold", phoneAddr, token, handSide, "buy", handSymbol, "AAPL", handShares, "2")
	}
	f.tightenStrategy("test-hold", "max_orders_per_day", "1", phoneAddr) // the second no longer goes
	f.placeHand("test-hold", phoneAddr, "c", handSide, "buy", handSymbol, "AAPL", handShares, "2")
	o := f.ordersFor(session)[2]
	p, err := f.srv.plan(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if c, _ := p.find(o.ID); !c.CanOverride || len(c.Limits) != 1 || c.Limits[0].Name != risk.CheckOrderCount {
		t.Fatalf("offered %+v", c.Limits)
	}
	wantIn(t, f.sendAnyway(o.ID, risk.CheckOrderCount), "AAPL will be sent anyway.")
}

// An order refused while the switch is on is refused, not on hold.
func TestAnOrderRefusedDuringAHaltIsNotOnHold(t *testing.T) {
	f := handFixture(t, false, func(_ *fixture, c *Config) { c.Checker = risk.Standard{} })
	if _, _, err := f.stop.Throw(context.Background(), halt.Operator, "made up"); err != nil {
		t.Fatal(err)
	}
	f.clock.Set(f.clock.Now().Add(time.Second))
	f.placeHand("test-hold", phoneAddr, "a", handSide, "buy", handSymbol, "AAPL", handShares, "2")
	page := f.phonePage("/approvals")
	wantIn(t, page, "order--refused", "The risk check refused it when it was proposed.")
	wantNotIn(t, page, "1 order on hold", "order--going", "Orders, 1 waiting", "Send AAPL anyway")
}

// An approved order that goes later doesn't refuse Send anyway for a reason the
// page never showed. The outcome names what the order leaves no room for.
func TestALaterOrderDoesNotRefuseSendAnyway(t *testing.T) {
	f := handFixture(t, false, func(_ *fixture, c *Config) { c.Checker = risk.Standard{} })
	f.placeHand("test-hold", phoneAddr, "a", handSide, "buy", handSymbol, "AAPL", handShares, "3")
	f.placeHand("test-hold", phoneAddr, "b", handSide, "buy", handSymbol, "AAPL", handShares, "1")
	f.tightenStrategy("test-hold", "max_order_value", "25.00", phoneAddr) // the first no longer goes
	f.tightenStrategy("test-hold", "max_stock_share", "0.07", phoneAddr)  // the two together are over this
	o := f.ordersFor(session)[0]
	wantIn(t, f.sendAnyway(o.ID, shownLimits(f.phonePage("/approvals"))...), "AAPL will be sent anyway.",
		"It leaves no room for AAPL, which won&#39;t go now.")
}

// A decline that lets a stopped order go again says what that pushes out.
func TestADeclineSaysWhatItPushesOut(t *testing.T) {
	f := handFixture(t, false, func(_ *fixture, c *Config) { c.Checker = risk.Standard{} })
	for i, shares := range []string{"1", "2", "3"} {
		if i == 2 {
			f.tightenStrategy("test-hold", "max_orders_per_day", "1", phoneAddr)
		}
		f.placeHand("test-hold", phoneAddr, "p-"+shares, handSide, "buy", handSymbol, "AAPL", handShares, shares)
	}
	list := f.ordersFor(session)
	wantIn(t, f.sendAnyway(list[2].ID, risk.CheckOrderCount), "AAPL will be sent anyway.")
	page := f.phonePage(f.act(declinePath, list[0].ID, fromAddr(phoneAddr)).Header().Get("Location"))
	wantIn(t, page, "AAPL now fits instead.", "That leaves no room for AAPL, which won&#39;t go now.")
}
