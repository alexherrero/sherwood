package web

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/alexherrero/sherwood/internal/books"
	"github.com/alexherrero/sherwood/internal/clock"
	"github.com/alexherrero/sherwood/internal/config"
	"github.com/alexherrero/sherwood/internal/execution"
	"github.com/alexherrero/sherwood/internal/halt"
	"github.com/alexherrero/sherwood/internal/holdings"
	"github.com/alexherrero/sherwood/internal/limits"
	"github.com/alexherrero/sherwood/internal/money"
	"github.com/alexherrero/sherwood/internal/orders"
	"github.com/alexherrero/sherwood/internal/prices"
	"github.com/alexherrero/sherwood/internal/risk"
	"github.com/alexherrero/sherwood/internal/signals"
	"github.com/alexherrero/sherwood/internal/store"
)

// The actions on Orders: decline an order or take that back, approve one or all
// of them, send one anyway over a limit of yours, and turn automatic orders on or off. Each is limited to the
// approval devices and answers with a redirect back to the page, whose
// ?result= value picks one of approvalResults to show, or whose ?n= value
// picks an outcome kept in memory; neither ever changes anything. What the
// page shows is worked out in orderplan.go.
const (
	approvalsPath = "/approvals"
	approvePath   = "/approvals/approve"
	declinePath   = "/approvals/decline"
	undoPath      = "/approvals/undo"
	overridePath  = "/approvals/override"
	allPath       = "/approvals/approve-all"
	automaticPath = "/approvals/automatic"

	// automaticField is "on" or "off".
	automaticField = "automatic"
	// automaticModeField is "paper" to change the paper setting in live mode.
	automaticModeField = "mode"

	// orderField names the order a button acts on. Approve all sends one for
	// each order the page showed.
	orderField = "order"
	// overField names a limit Send anyway goes over, by its check's name: one
	// for each the page showed.
	overField = "limit"
	// atParam names the order the page goes back to after a button on it, and
	// shows the outcome beside.
	atParam = "at"
)

// The send window. The send-orders job in cmd/sherwood sends each session's
// approved orders at 09:35 ET, once, and an approved order it did not send
// expires at that evening's after-close. So an approval has to land before
// 09:35 on the order's trading day, and one after it is refused.
const (
	sendHour   = 9
	sendMinute = 35
)

// approvalResults are the words Approvals shows after an action.
var approvalResults = map[string]notice{
	"approved": {Class: "notice--info", Title: "Approved.",
		Body: "It goes out at its send time, after one more risk check."},
	"declined": {Class: "notice--info", Title: "Declined.",
		Body: "It won't be sent. You can undo this until its send time."},
	"undone": {Class: "notice--info", Title: "Decline undone.", Body: "The order is waiting again."},
	"stays": {Class: "notice--warning", Title: "That order stays declined.",
		Body: "Only an order you declined can come back, and only before its send time, with no halt or change of trading mode since."},
	"late": {Class: "notice--warning", Title: "Too late to change it.",
		Body: "Its send time has passed. Activity shows what happened to it."},
	"expired": {Class: "notice--warning", Title: "That order has expired.",
		Body: "It was still waiting at the end of its trading day, so it was declined and cannot be approved now."},
	"gone": {Class: "notice--info", Title: "That order is no longer waiting.",
		Body: "It was already decided, so nothing was changed. Activity shows what happened to it."},
}

// verdictLine is one check of a verdict.
type verdictLine struct {
	Passed bool
	// Overridden is true for a refusal you chose to go over.
	Overridden bool
	Text       string
}

// actions words each kind of order and picks its badge.
var actions = map[signals.Kind]struct{ words, badge string }{
	signals.KindBuy:      {"Buy", "badge--add"},
	signals.KindAdd:      {"Add to the holding", "badge--add"},
	signals.KindTrim:     {"Trim", "badge--trim"},
	signals.KindSell:     {"Sell", "badge--trim"},
	signals.KindStopSell: {"Protective stop", "badge--hold"},
}

func actionOf(k signals.Kind) (string, string) {
	if a, ok := actions[k]; ok {
		return a.words, a.badge
	}
	return string(k), "badge--hold"
}

// mountApprovals registers Orders' actions. The view itself is in the
// views table.
func (s *Server) mountApprovals() {
	s.HandleChange(approvePath, http.HandlerFunc(s.approve), ApprovalDevicesOnly)
	s.HandleChange(declinePath, http.HandlerFunc(s.decline), ApprovalDevicesOnly)
	s.HandleChange(undoPath, http.HandlerFunc(s.undo), ApprovalDevicesOnly)
	s.HandleChange(overridePath, http.HandlerFunc(s.override), ApprovalDevicesOnly)
	s.HandleChange(allPath, http.HandlerFunc(s.approveAll), ApprovalDevicesOnly)
	s.HandleChange(automaticPath, http.HandlerFunc(s.setAutomatic), ApprovalDevicesOnly)
	s.HandleChange(proposePath, http.HandlerFunc(s.propose), ApprovalDevicesOnly)
}

// storedVerdict splits a stored verdict, one check per line, each starting
// "Passed: ", "Overridden: " or "Refused: ".
func storedVerdict(text string) []verdictLine {
	var out []verdictLine
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if rest, ok := strings.CutPrefix(line, "Passed: "); ok {
			out = append(out, verdictLine{Passed: true, Text: rest})
			continue
		}
		if rest, ok := strings.CutPrefix(line, "Overridden: "); ok {
			out = append(out, verdictLine{Overridden: true, Text: rest})
			continue
		}
		out = append(out, verdictLine{Text: strings.TrimPrefix(line, "Refused: ")})
	}
	return out
}

// sendDeadline is 09:35 ET on the order's trading day.
func sendDeadline(date time.Time) time.Time {
	d := clock.DateOf(date)
	return time.Date(d.Year(), d.Month(), d.Day(), sendHour, sendMinute, 0, 0, clock.Eastern)
}

// sendTime is when an order goes out: its strategy's next run for an order
// made at a scheduled run, otherwise 09:35 ET on its trading day.
func sendTime(o orders.Order) time.Time {
	if o.SendAt != nil {
		return *o.SendAt
	}
	return sendDeadline(o.Date)
}

// sendWords words a send time for a card: "9:35 am ET on Tue 17 Nov".
func sendWords(at time.Time) string {
	return at.In(clock.Eastern).Format("3:04 pm") + " ET on " + at.In(clock.Eastern).Format("Mon 2 Jan")
}

// goesOut words a send time: "Goes out at 16:00 ET" on now's date, with the
// day added on another.
func goesOut(at, now time.Time) string {
	t := at.In(clock.Eastern)
	out := "Goes out at " + t.Format("15:04") + " ET"
	if t.Format(clock.DateLayout) != now.In(clock.Eastern).Format(clock.DateLayout) {
		out += " on " + t.Format("Mon 2 Jan")
	}
	return out
}

func backToApprovals(w http.ResponseWriter, r *http.Request, result string) {
	http.Redirect(w, r, approvalsPath+"?result="+result+atOrder(r), http.StatusSeeOther) //nolint:gosec // a fixed path, one of approvalResults' keys and an order's number
}

// atOrder is the end of the address that brings Orders back to the one order
// an action was about, so a tap far down the list leaves you there and not at
// the top. It is "" for an action on many orders or none.
func atOrder(r *http.Request) string {
	ids := r.PostForm[orderField]
	if len(ids) != 1 {
		return ""
	}
	id, err := strconv.ParseInt(ids[0], 10, 64)
	if err != nil || id <= 0 {
		return ""
	}
	n := strconv.FormatInt(id, 10)
	return "&" + atParam + "=" + n + "#order-" + n
}

// errStop ends an action's transaction without a change; the outcome says
// why.
var errStop = errors.New("web: nothing to change")

// approve re-runs the risk check on a waiting order and approves it. One the
// check refuses now is left waiting, as Approve all does, and the outcome says
// why: what refuses it may change before its send, which checks it again. It
// refuses an order that is no longer waiting, and one whose send time has
// passed.
func (s *Server) approve(w http.ResponseWriter, r *http.Request) {
	device, _ := callerAddr(r) // the device check already passed, so this is set
	var why string
	outcome, o, err := s.change(r, func(ctx context.Context, tx *sql.Tx, o orders.Order, now time.Time) (string, *orders.Change, error) {
		if !now.Before(sendTime(o)) {
			return "late", nil, nil
		}
		v, refused, err := s.refusal(ctx, tx, o, now)
		if why = refused; err != nil || why != "" {
			return "refused", nil, err
		}
		return "approved", &orders.Change{To: orders.Approved, Actor: orders.Operator,
			Reason:  "You approved it on the approval device " + device.String() + ". The risk check passed again.",
			Verdict: v.String()}, nil
	}, orders.AwaitingApproval)
	if err != nil {
		s.failed(w, r)
		return
	}
	if outcome == "refused" {
		s.tell(w, r, notice{Class: "notice--warning", Title: o.Symbol + " was not approved.", Body: why + " The order still waits."})
		return
	}
	backToApprovals(w, r, outcome)
}

// refusal runs the risk check on o as an approval does, and says why it can't
// be approved now, or "". skip are orders to leave out of the day's.
func (s *Server) refusal(ctx context.Context, tx *sql.Tx, o orders.Order, now time.Time, skip ...int64) (risk.Verdict, string, error) {
	why, err := execution.Oversold(ctx, tx, o, money.Quantity{})
	if err != nil {
		return risk.Verdict{}, "", err
	}
	snap, err := s.snapshot(ctx, tx, o, now, skip...)
	if err != nil {
		return risk.Verdict{}, "", err
	}
	v := s.checker.Check(riskOrder(o), snap)
	if why == "" && !v.Passed() {
		why = "The risk check did not pass it."
		if ref := v.Refusals(); len(ref) > 0 {
			why = ref[0].Detail
		}
	}
	return v, why, nil
}

// override approves an order over the limits of yours that refuse it. It works
// from the page's own plan, so it goes over a limit only when the page showed
// it, and never over anything else: not the cash, the shares held, the market's
// hours or the stop switch. The order goes on top of the limits it goes over,
// so it takes no other order's place in them.
func (s *Server) override(w http.ResponseWriter, r *http.Request) {
	device, _ := callerAddr(r)
	shown := r.PostForm[overField]
	var why string
	var before orderPlan
	outcome, o, err := s.change(r, func(ctx context.Context, tx *sql.Tx, o orders.Order, now time.Time) (string, *orders.Change, error) {
		if !now.Before(sendTime(o)) {
			return "late", nil, nil
		}
		var err error
		if before, err = s.planOrders(ctx, tx, now); err != nil {
			return "", nil, err
		}
		c, ok := before.find(o.ID)
		if !ok {
			return "gone", nil, nil
		}
		if c.State == cardApproved {
			return "approved", nil, nil // a second tap
		}
		if o.Overrides, why = c.goesOver(shown); why != "" {
			return "refused", nil, nil
		}
		// The check here counts what the page's did, so what the page offers is
		// not refused for something it never showed.
		v, refused, err := s.refusal(ctx, tx, o, now, c.uncounted...)
		if why = refused; err != nil || why != "" {
			return "refused", nil, err
		}
		if err := waitAgain(ctx, tx, o, now, device.String()); err != nil {
			return "", nil, err
		}
		reason := "You approved it on the approval device " + device.String() + ". The risk check passed again."
		if len(o.Overrides) > 0 {
			reason = "You chose on the approval device " + device.String() + " to send it anyway, over: " + strings.Join(o.Overrides, "; ") + "."
		}
		if len(o.Overrides) == 0 {
			return "approved", &orders.Change{To: orders.Approved, Actor: orders.Operator, Reason: reason, Verdict: v.String()}, nil
		}
		return "overridden", &orders.Change{To: orders.Approved, Actor: orders.Operator, Reason: reason,
			Verdict: v.String(), Overrides: o.Overrides}, nil
	}, orders.AwaitingApproval, orders.Approved, orders.Blocked)
	if err != nil {
		s.failed(w, r)
		return
	}
	switch outcome {
	case "refused":
		s.tell(w, r, notice{Class: "notice--warning", Title: o.Symbol + " still won't go.", Body: why})
		return
	case "overridden":
		n := notice{Class: "notice--info", Title: o.Symbol + " will be sent anyway.",
			Body: "It goes out at " + sendWords(sendTime(o)) + ". You can still decline it until then."}
		after, err := s.goingNow(r.Context())
		if err != nil {
			s.logger.Error("orders not planned after an override", "reason", err.Error())
		} else if out := newcomers(after, before.goingIDs()); len(out) > 0 {
			n.Class, n.Body = "notice--warning", n.Body+" It leaves no room for "+wordList(out)+", which won't go now."
		}
		s.tell(w, r, n)
		return
	}
	backToApprovals(w, r, outcome)
}

// goesOver is the limits of yours that approving c goes over, given those the
// page showed, or why it can't be approved.
func (c orderCard) goesOver(shown []string) ([]string, string) {
	if c.State != cardRefused {
		return nil, ""
	}
	if !c.CanOverride {
		return nil, strings.Join(c.Refused, " ")
	}
	var names []string
	for _, l := range c.Limits {
		if !slices.Contains(shown, l.Name) {
			return nil, "Another limit stops it now: " + l.Detail + " Look at the order again, and send it anyway if you still want to."
		}
		names = append(names, l.Name)
	}
	return names, ""
}

// waitAgain puts an order you are about to approve over a limit back to
// waiting: one refused as it was proposed, or one you approved that a limit has
// stopped since.
func waitAgain(ctx context.Context, tx *sql.Tx, o orders.Order, now time.Time, device string) error {
	if now.Before(o.Updated) {
		now = o.Updated
	}
	const again = "Taken back to be approved over a limit, on the approval device "
	switch o.State {
	case orders.Blocked:
		_, err := orders.Reopen(ctx, tx, o.ID, again+device+".", now)
		return err
	case orders.Approved:
		if _, err := orders.Move(ctx, tx, o.ID, orders.Change{To: orders.Declined, Actor: orders.Operator, At: now,
			Reason: again + device + "."}); err != nil {
			return err
		}
		_, err := orders.Restore(ctx, tx, o.ID, again+device+".", now)
		return err
	}
	return nil
}

// decline declines an order that waits, or that you approved and has not been
// sent. When that makes room for another under the day's limits, the outcome
// names it, so nothing starts to go out unsaid.
func (s *Server) decline(w http.ResponseWriter, r *http.Request) {
	device, _ := callerAddr(r)
	// Working out what this makes room for must never stop a decline.
	before, unplanned := s.goingNow(r.Context())
	if unplanned != nil {
		s.logger.Error("orders not planned before a decline", "reason", unplanned.Error())
	}
	outcome, o, err := s.change(r, func(_ context.Context, _ *sql.Tx, o orders.Order, now time.Time) (string, *orders.Change, error) {
		if o.Protective() {
			return "gone", nil, nil // never yours to approve or decline
		}
		if o.State == orders.Approved && !now.Before(sendTime(o)) {
			return "late", nil, nil // the send may already have it
		}
		return "declined", &orders.Change{To: orders.Declined, Actor: orders.Operator,
			Reason: "You declined it on the approval device " + device.String() + "."}, nil
	}, orders.AwaitingApproval, orders.Approved)
	if err != nil {
		s.failed(w, r)
		return
	}
	if outcome == "declined" && unplanned == nil {
		after, err := s.goingNow(r.Context())
		if err != nil {
			s.logger.Error("orders not planned after a decline", "reason", err.Error())
		}
		if in := newcomers(before, after); len(in) > 0 {
			n := notice{Class: "notice--warning", Title: "Declined " + o.Symbol + ". " + wordList(in) + " now fits instead.",
				Body: "It was over a limit before. Decline it too if you don't want it."}
			delete(before, o.ID)
			if out := newcomers(after, before); len(out) > 0 {
				n.Body += " That leaves no room for " + wordList(out) + ", which won't go now."
			}
			s.tell(w, r, n)
			return
		}
	}
	backToApprovals(w, r, outcome)
}

// goingNow is the orders that go out as things stand.
func (s *Server) goingNow(ctx context.Context) (map[int64]string, error) {
	p, err := s.plan(ctx)
	if err != nil {
		return nil, err
	}
	return p.goingIDs(), nil
}

// plan is planOrders in a read transaction of its own.
func (s *Server) plan(ctx context.Context) (orderPlan, error) {
	tx, err := s.store.Reader().BeginTx(ctx, nil)
	if err != nil {
		return orderPlan{}, err
	}
	defer func() { _ = tx.Rollback() }()
	return s.planOrders(ctx, tx, s.clock.Now())
}

// newcomers are the stocks in after but not in before, in order.
func newcomers(before, after map[int64]string) []string {
	var out []string
	for id, sym := range after {
		if _, was := before[id]; !was {
			out = append(out, sym)
		}
	}
	slices.Sort(out)
	return out
}

// wordList joins words as "A", "A and B" or "A, B and C".
func wordList(words []string) string {
	if len(words) < 2 {
		return strings.Join(words, "")
	}
	return strings.Join(words[:len(words)-1], ", ") + " and " + words[len(words)-1]
}

// undo takes back your own decline before the order's send time. The order
// waits again, never approved by this, and it stays declined if trading has
// halted since: the switch would have declined it.
func (s *Server) undo(w http.ResponseWriter, r *http.Request) {
	device, _ := callerAddr(r)
	outcome := "stays"
	id, err := strconv.ParseInt(r.PostForm.Get(orderField), 10, 64)
	if err != nil || id <= 0 {
		backToApprovals(w, r, "gone")
		return
	}
	err = orders.Update(r.Context(), s.store, func(tx *sql.Tx) error {
		outcome = "stays"
		ctx := r.Context()
		o, err := orders.Get(ctx, tx, id)
		if errors.Is(err, orders.ErrNotFound) {
			outcome = "gone"
			return errStop
		}
		if err != nil {
			return err
		}
		now := s.clock.Now()
		if o.State == orders.AwaitingApproval {
			outcome = "undone" // a second tap
			return errStop
		}
		if o.State != orders.Declined || !now.Before(sendTime(o)) {
			return errStop
		}
		st, err := halt.Active(ctx, tx)
		if err != nil {
			return err
		}
		past, err := overtaken(ctx, tx, o.Updated)
		if err != nil {
			return err
		}
		if st.On() || past {
			return errStop
		}
		if now.Before(o.Updated) {
			now = o.Updated
		}
		_, err = orders.Restore(ctx, tx, id, "You took back your decline on the approval device "+device.String()+".", now)
		if errors.Is(err, orders.ErrNotYours) {
			return errStop
		}
		if err == nil {
			outcome = "undone"
		}
		return err
	})
	if errors.Is(err, errStop) {
		err = nil
	}
	if err = s.stop.OrderError(r.Context(), err); err != nil {
		s.failed(w, r)
		return
	}
	backToApprovals(w, r, outcome)
}

// overtaken reports whether trading has halted, or the mode or the list of
// paper_only strategies has changed, since t. Those decline what waits, so an
// order set aside before one does not come back after it. A change to another
// strategy's paper_only counts too: you can place the order by hand instead.
func overtaken(ctx context.Context, tx *sql.Tx, t time.Time) (bool, error) {
	var yes bool
	at := store.FormatTime(t)
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM halts WHERE at >= ?)
		OR EXISTS (SELECT 1 FROM settings_changes WHERE setting IN (?, ?) AND changed_at >= ?)`,
		at, limits.ModeSetting, limits.PaperOnlySetting, at).Scan(&yes); err != nil {
		return false, fmt.Errorf("web: reading what has changed since an order was set aside: %w", err)
	}
	return yes, nil
}

// maxApproveAll is the most orders one Approve all takes.
const maxApproveAll = 500

// approveAll approves the orders the page listed, and only those: one
// proposed since you looked is not among them. Each is checked again, sells
// first, with those just approved counted, and one the check refuses is left
// waiting rather than blocked. The outcome names what was left.
func (s *Server) approveAll(w http.ResponseWriter, r *http.Request) {
	device, _ := callerAddr(r)
	var ids []int64
	for _, v := range r.PostForm[orderField] {
		if id, err := strconv.ParseInt(v, 10, 64); err == nil && id > 0 && !slices.Contains(ids, id) {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 || len(ids) > maxApproveAll {
		backToApprovals(w, r, "gone")
		return
	}
	var approved int
	var left []string
	err := orders.Update(r.Context(), s.store, func(tx *sql.Tx) error {
		approved, left = 0, nil
		ctx := r.Context()
		var list []orders.Order
		for _, id := range ids {
			o, err := orders.Get(ctx, tx, id)
			if errors.Is(err, orders.ErrNotFound) {
				continue
			}
			if err != nil {
				return err
			}
			if o.State == orders.AwaitingApproval {
				list = append(list, o)
			}
		}
		slices.SortFunc(list, func(a, b orders.Order) int {
			if a.Side != b.Side {
				if a.Side == signals.SideSell {
					return -1
				}
				return 1
			}
			return int(a.ID - b.ID)
		})
		now := s.clock.Now()
		for _, o := range list {
			if !now.Before(sendTime(o)) {
				left = append(left, o.Symbol+": its send time has passed.")
				continue
			}
			v, why, err := s.refusal(ctx, tx, o, now)
			if err != nil {
				return err
			}
			if why != "" {
				left = append(left, o.Symbol+": "+why)
				continue
			}
			at := now
			if at.Before(o.Updated) {
				at = o.Updated
			}
			if _, err := orders.Move(ctx, tx, o.ID, orders.Change{To: orders.Approved, Actor: orders.Operator, At: at,
				Reason:  "You approved it with the rest on the approval device " + device.String() + ". The risk check passed again.",
				Verdict: v.String()}); err != nil {
				return err
			}
			approved++
		}
		return nil
	})
	if err = s.stop.OrderError(r.Context(), err); err != nil {
		s.failed(w, r)
		return
	}
	n := notice{Class: "notice--info", Title: fmt.Sprintf("Approved %d orders.", approved),
		Body: "You can still decline any of them until they go out."}
	switch {
	case approved == 0 && len(left) == 0:
		backToApprovals(w, r, "gone")
		return
	case approved == 0:
		n.Title = "Nothing was approved."
	case approved == 1:
		n.Title = "Approved 1 order."
	}
	if len(left) > 0 {
		n.Class, n.Body = "notice--warning", "Not approved: "+strings.Join(left, " ")
	}
	s.tell(w, r, n)
}

// automaticResults are the words Settings shows after automatic orders are
// turned on or off.
var automaticResults = map[string]pushResult{
	"on":        {Class: "notice--info", Title: "Automatic orders are on.", Body: "Orders go out at their send time unless you decline them."},
	"off":       {Class: "notice--info", Title: "Automatic orders are off.", Body: "Every order waits for you, and one you don't approve expires."},
	"paper-on":  {Class: "notice--info", Title: "Automatic orders are on for paper-only strategies.", Body: "Their orders go out at their send time unless you decline them."},
	"paper-off": {Class: "notice--info", Title: "Automatic orders are off for paper-only strategies.", Body: "Their orders wait for you too."},
}

// setAutomatic turns automatic orders on or off for the mode sherwood is in.
func (s *Server) setAutomatic(w http.ResponseWriter, r *http.Request) {
	want := r.PostForm.Get(automaticField)
	if want != "on" && want != "off" {
		refuse(w, r, "a bad form value", http.StatusBadRequest, "Choose on or off.")
		return
	}
	// In live mode a paper_only strategy keeps the paper setting, so that one
	// can be changed too.
	mode := s.mode
	if r.PostForm.Get(automaticModeField) == string(config.ModePaper) {
		mode = config.ModePaper
	}
	wrote, err := limits.SetAutomatic(r.Context(), s.store, mode, want == "on", s.clock.Now())
	if err != nil {
		s.failed(w, r)
		return
	}
	if wrote {
		s.logger.Warn("automatic orders changed", "mode", string(mode), "new_value", want, "change_source", string(limits.Phone))
	}
	result := want
	if mode != s.mode {
		result = "paper-" + want
	}
	http.Redirect(w, r, settingsPath+"?automatic="+result+"#automatic", http.StatusSeeOther) //nolint:gosec // a fixed path, and result is one of automaticResults' keys
}

// tell goes back to Orders with an outcome of its own words.
func (s *Server) tell(w http.ResponseWriter, r *http.Request, n notice) {
	http.Redirect(w, r, approvalsPath+"?"+noticeParam+"="+s.proposals.set(n)+atOrder(r), http.StatusSeeOther) //nolint:gosec // a fixed path, a key of the page's own and an order's number
}

func (s *Server) failed(w http.ResponseWriter, r *http.Request) {
	refuse(w, r, "the handler failed", http.StatusInternalServerError,
		"Sherwood could not record your choice, so nothing was changed. Try again.")
}

// decide works out what an action does to an order: the outcome to show, and
// the change to make, if any.
type decide func(ctx context.Context, tx *sql.Tx, o orders.Order, now time.Time) (string, *orders.Change, error)

// change runs one action in a single write transaction: it reads the order,
// checks it is in one of the states from, and makes the change fn asks for. An
// illegal move throws the stop switch, after the transaction has ended.
func (s *Server) change(r *http.Request, fn decide, from ...orders.State) (string, orders.Order, error) {
	ctx := r.Context()
	id, err := strconv.ParseInt(r.PostForm.Get(orderField), 10, 64)
	if err != nil || id <= 0 {
		return "gone", orders.Order{}, nil //nolint:nilerr // no such order
	}
	var outcome string
	var o orders.Order
	err = orders.Update(ctx, s.store, func(tx *sql.Tx) error {
		var err error
		o, err = orders.Get(ctx, tx, id)
		if errors.Is(err, orders.ErrNotFound) {
			outcome = "gone"
			return errStop
		}
		if err != nil {
			return err
		}
		if !slices.Contains(from, o.State) {
			if outcome, err = notWaiting(ctx, tx, o); err != nil {
				return err
			}
			return errStop
		}
		now := s.clock.Now()
		result, change, err := fn(ctx, tx, o, now)
		if err != nil {
			return err
		}
		outcome = result
		if change == nil {
			return errStop
		}
		change.At = now
		if change.At.Before(o.Updated) {
			change.At = o.Updated // a clock stepped back never refuses the move
		}
		_, err = orders.Move(ctx, tx, o.ID, *change)
		return err
	})
	if errors.Is(err, errStop) {
		err = nil
	}
	return outcome, o, s.stop.OrderError(ctx, err)
}

// notWaiting picks the outcome for an order that is no longer waiting:
// "expired" if expiry declined it, "gone" otherwise.
func notWaiting(ctx context.Context, tx *sql.Tx, o orders.Order) (string, error) {
	if o.State != orders.Declined {
		return "gone", nil
	}
	hist, err := orders.History(ctx, tx, o.ID)
	if err != nil {
		return "", err
	}
	if n := len(hist); n > 0 && hist[n-1].Actor == orders.Expiry {
		return "expired", nil
	}
	return "gone", nil
}

// riskOrder is o as the risk check sees it.
func riskOrder(o orders.Order) risk.Order {
	ro := risk.Order{Strategy: o.Strategy, Symbol: o.Symbol, Kind: riskKind(o), Quantity: o.Quantity,
		Session: o.Date, SendAt: o.SendAt, Override: o.Overrides}
	if o.Price != nil {
		ro.Price = *o.Price
	}
	return ro
}

func riskKind(o orders.Order) risk.Kind {
	if o.Protective() {
		return risk.ProtectiveSell // a coin's is a limit sell, not a stop
	}
	switch o.Type {
	case orders.DayLimitBuy:
		return risk.Buy
	case orders.Stop:
		return risk.ProtectiveSell
	default:
		return risk.Sell
	}
}

// snapshot is the risk check's preview for o's session, as things stand now:
// the current holdings, cash and books, the latest checked closes before the
// session and the closes of the trading day before those, and the session's
// other orders. An order made at a run is measured from the day before that
// run to the run's prices, as it was when proposed. A book holding a stock with no close refuses buys and
// ordinary sells: it fails closed. skip leaves out more orders than o.
func (s *Server) snapshot(ctx context.Context, tx *sql.Tx, o orders.Order, now time.Time, skip ...int64) (risk.Snapshot, error) {
	st, err := s.standing(ctx, tx, o, now)
	if err != nil {
		return risk.Snapshot{}, err
	}
	return st.snapshot(ctx, tx, o, skip...)
}

// standing is all of a snapshot but the session's other orders. It is the same
// for every order with one standingKey in one read transaction, and nothing
// changes it once read, so a page reads it once for all of them.
type standing struct {
	snap    risk.Snapshot
	session []orders.Order
}

func standingKey(o orders.Order) string {
	key := o.Date.Format(clock.DateLayout)
	if o.Scheduled() {
		key += " " + o.Strategy + " " + o.Created.String()
	}
	return key
}

func (st standing) snapshot(ctx context.Context, tx *sql.Tx, o orders.Order, skip ...int64) (risk.Snapshot, error) {
	day, err := dayOrders(ctx, tx, st.session, append(slices.Clone(skip), o.ID), st.snap.LastCloses)
	if err != nil {
		return risk.Snapshot{}, err
	}
	snap := st.snap
	snap.DayOrders = day
	return snap, nil
}

func (s *Server) standing(ctx context.Context, tx *sql.Tx, o orders.Order, now time.Time) (standing, error) {
	prev, err := s.calendar.PreviousTradingDay(o.Date)
	if err != nil {
		return standing{}, fmt.Errorf("web: %w", err)
	}
	held := map[string]money.Quantity{}
	set, err := holdings.Current(ctx, tx)
	if err != nil && !errors.Is(err, holdings.ErrNone) {
		return standing{}, err
	}
	for _, h := range set.Holdings {
		held[h.Symbol] = h.Quantity
	}
	closes, err := prices.LatestCloses(ctx, tx, prev)
	if err != nil {
		return standing{}, err
	}
	if o.Scheduled() {
		// An order made at a run is measured against its strategy's latest
		// checked run prices.
		run, err := prices.LatestRunPrices(ctx, tx, o.Strategy, now)
		if err != nil {
			return standing{}, err
		}
		for sym, p := range run {
			closes[sym] = p
		}
	}
	market, latest := clock.Stocks, prev
	if o.Scheduled() {
		for _, def := range s.strategy.Strategies {
			if def.Name == o.Strategy {
				market = def.Market()
			}
		}
		if latest, err = prices.LatestRunDate(ctx, tx, o.Strategy, now); err != nil {
			return standing{}, err
		}
		if latest.IsZero() {
			latest = clock.MustHours(market).TradingDateOf(o.Created)
		}
	}
	before, err := s.calendar.DayBefore(market, latest)
	if err != nil {
		return standing{}, fmt.Errorf("web: %w", err)
	}
	prior, err := prices.LatestCloses(ctx, tx, before)
	if err != nil {
		return standing{}, err
	}
	bought, err := orders.CoinsBought(ctx, tx, before)
	if err != nil {
		return standing{}, err
	}
	var cash money.Money
	switch c, err := holdings.LatestCash(ctx, tx); {
	case errors.Is(err, holdings.ErrNone):
	case err != nil:
		return standing{}, err
	default:
		cash = c.Amount
	}
	bookHeld, bookCash, err := holdings.CurrentPositions(ctx, tx)
	if err != nil {
		return standing{}, err
	}
	paused, err := books.Paused(ctx, tx)
	if err != nil {
		return standing{}, err
	}
	session, err := orders.ForDate(ctx, tx, o.Date)
	if err != nil {
		return standing{}, err
	}
	stopped, err := orders.CoinsStoppedOn(ctx, tx, o.Date)
	if err != nil {
		return standing{}, err
	}
	sw, err := halt.Active(ctx, tx)
	if err != nil {
		return standing{}, err
	}
	// The limits in force: the file's, tightened from the phone app.
	lim, err := limits.Effective(ctx, tx, s.strategy)
	if err != nil {
		return standing{}, err
	}
	own, err := limits.StrategiesInForce(ctx, tx, s.strategy)
	if err != nil {
		return standing{}, err
	}
	// The watchlist in force: the file's, plus the phone's additions.
	watched, err := limits.Watchlist(ctx, tx, s.strategy)
	if err != nil {
		return standing{}, err
	}
	return standing{session: append(session, stopped...), snap: risk.Snapshot{
		Now:           now,
		Calendar:      s.calendar,
		Preview:       true,
		Limits:        lim,
		Sectors:       s.strategy.Sectors,
		Watchlist:     watched,
		Held:          held,
		Cash:          cash,
		Books:         risk.NewBooks(s.strategy, own, bookHeld, bookCash, bought, books.Reasons(paused)),
		LastCloses:    closes,
		PriorCloses:   prior,
		SwitchOff:     !sw.On(),
		BrokerHealthy: s.brokerHealthy(ctx),
	}}, nil
}

// dayOrders is the session's other orders that count against its limits,
// by the execution layer's rule: approved, sent, filled or unknown orders,
// and cancelled or expired ones that filled something. A protective stop
// counts only once it has filled. Orders still waiting for approval do not
// count, so you choose among them; the check before sending sees every
// order approved by then.
func dayOrders(ctx context.Context, tx *sql.Tx, list []orders.Order, except []int64,
	closes map[string]money.Price) ([]risk.DayOrder, error) {
	var out []risk.DayOrder
	for _, o := range list {
		if slices.Contains(except, o.ID) {
			continue
		}
		switch o.State {
		case orders.Approved, orders.Submitted, orders.Accepted, orders.PartiallyFilled, orders.Filled,
			orders.Unknown, orders.Cancelled, orders.Expired:
		default:
			continue
		}
		if o.Protective() || o.State == orders.Cancelled || o.State == orders.Expired {
			fills, err := orders.Fills(ctx, tx, o.ID)
			if err != nil {
				return nil, err
			}
			if len(fills) == 0 {
				continue
			}
		}
		out = append(out, dayOrder(o, closes))
	}
	return out, nil
}

// dayOrder is o as one of the session's other orders. A sell with no price of
// its own is valued at its close in closes.
func dayOrder(o orders.Order, closes map[string]money.Price) risk.DayOrder {
	d := risk.DayOrder{Strategy: o.Strategy, Symbol: o.Symbol, Kind: riskKind(o), Override: o.Overrides}
	switch {
	case o.Price != nil:
		d.Value = o.Price.Mul(o.Quantity)
	default:
		if c, ok := closes[o.Symbol]; ok {
			d.Value = c.Mul(o.Quantity)
		}
	}
	if d.Kind == risk.Buy {
		switch o.State {
		case orders.Approved, orders.Submitted, orders.Accepted, orders.PartiallyFilled, orders.Unknown:
			d.Open = true
		}
	}
	return d
}
