package web

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/alexherrero/sherwood/internal/clock"
	"github.com/alexherrero/sherwood/internal/execution"
	"github.com/alexherrero/sherwood/internal/feed"
	"github.com/alexherrero/sherwood/internal/limits"
	"github.com/alexherrero/sherwood/internal/money"
	"github.com/alexherrero/sherwood/internal/orders"
	"github.com/alexherrero/sherwood/internal/risk"
	"github.com/alexherrero/sherwood/internal/signals"
)

// Orders shows what goes out next: every order still to be sent, by strategy,
// and which of them will not go. The risk check looks at one order at a time,
// so a day's limit can pass each of four orders and still let only three go.
// The page therefore works through them in the order the send would, counting
// each one that passes against the next.

// ordersData is what the Orders view shows.
type ordersData struct {
	// Pending counts every order not finished, those at the broker included;
	// Activity lists them.
	Pending int
	// Result is the outcome of the last action, if any, and At the order it was
	// about, which shows it; 0 shows it at the top.
	Result *notice
	At     int64
	orderPlan
	// CanApprove is true on an approval device.
	CanApprove bool
	// Propose is the Propose now card, or nil when no signals are recorded.
	Propose *proposeNow
	// Hand lists the strategies you can place an order by hand for, on an
	// approval device; empty elsewhere.
	Hand []handLink
}

// orderPlan is every order still to be sent and what will become of each.
type orderPlan struct {
	Groups []orderGroup
	// Going counts the orders that go out by themselves or that you
	// approved; Asking those that need your approval first.
	Going, Asking int
	// Due counts those whose send time has just come and that still wait. The
	// page can't tell a send that is late from one that left them, so it
	// promises neither.
	Due int
	// Buys is what the buys counted in Going and Asking come to.
	Buys string
	// When is the one time they all go out, or "" when they differ and each
	// group says its own.
	When string
	// Approve lists the orders Approve all sends back: those still waiting
	// that the risk check passes now.
	Approve []int64
	// Held is why nothing at all goes out now, or "": the stop switch is on,
	// or the broker is not answering.
	Held string
	// Automatic is true when an order you have not declined goes out by
	// itself in this mode.
	Automatic bool
}

// waiting is how many of the orders that go out, or would, you have not decided
// on: the count on the Orders tab.
func (p orderPlan) waiting() int {
	n := 0
	for _, g := range p.Groups {
		for _, c := range g.Cards {
			if c.Waits() {
				n++
			}
		}
	}
	return n
}

// Total is every order that goes out or asks for you.
func (p orderPlan) Total() int { return p.Going + p.Asking }

// orderGroup is one strategy's orders.
type orderGroup struct {
	Strategy string
	Href     string
	Cards    []orderCard
	// Going of Cards go out, or would once approved.
	Going int
	// Left counts the cards you have not declined and whose time has not come.
	Left int
	When string
}

// The states a card can be in.
const (
	cardGoing    = "going"    // goes out by itself unless you decline it
	cardAsking   = "asking"   // needs your approval
	cardApproved = "approved" // you approved it; it goes out
	cardDeclined = "declined" // you declined it, and can still take that back
	cardRefused  = "refused"  // the risk check would not let it go
	cardDue      = "due"      // its send time has just come, and it still waits
	cardLate     = "late"     // its send time has passed, and it no longer goes
)

// orderCard is one order. Every figure is text already formatted from the
// money types. Its row shows the stock, the action and the amount; Details
// shows why and the figures, and one level further the rule's own working and
// the risk check.
type orderCard struct {
	ID       int64
	Symbol   string
	Strategy string
	Action   string
	State    string
	// Amount is what the order is worth at its limit, or about what a sell at
	// the open is worth at the last close; "" with no close to value it at.
	Amount string
	// Why is one short sentence on why the rule wants it.
	Why string
	// Refused is why it will not go out, or empty.
	Refused []string
	// Alone is true when only the waiting orders ahead of it keep it from
	// going, so you can still approve it by itself.
	Alone bool
	// Limits are the limits of yours that refuse it, and CanOverride is true
	// when nothing else does, so you can send it anyway.
	Limits      []checkLine
	CanOverride bool
	// Over is true when you approved it over a limit.
	Over   bool
	Shares string
	// Price says how it trades, and Reason is the rule's own reason, a step
	// to a line.
	Price  string
	Reason []string
	// Deadline is when the order goes out, so when a decision has to land by.
	Deadline string
	// Explanation is the research feed's explanation of the order's signal,
	// matched by its key, or nil when there is none from a fresh upload.
	Explanation *feedItemView
	// Case is the case for the stock on its figures, or nil for a coin and a
	// stock with no stored close. Only Orders works it out.
	Case *stockCase
	// Checks is the risk check run again for this page, and CheckWords its
	// outcome in a few words.
	Checks     []checkLine
	CheckWords string

	at      time.Time
	value   money.Money
	buy     bool
	hand    bool // placed by hand, so no rule asked for it
	blocked bool // refused as it was proposed, so it never waited for you
	// uncounted are the orders you approved that its check here left out: those
	// a limit has stopped, and those that go after it.
	uncounted []int64
}

// Waits reports whether the order still waits for a decision of yours.
func (c orderCard) Waits() bool {
	return c.State == cardGoing || c.State == cardAsking || c.State == cardDue
}

// Asked heads the case for the order: which strategy asked for it, or you.
func (c orderCard) Asked() string {
	switch {
	case c.hand:
		return "You placed this order by hand"
	case c.buy:
		return "Why " + c.Strategy + " wants to buy it"
	default:
		return "Why " + c.Strategy + " wants to sell it"
	}
}

// CanDecline reports whether Decline is offered.
func (c orderCard) CanDecline() bool { return c.State != cardDeclined && !c.blocked }

// CanUndo reports whether Undo is offered.
func (c orderCard) CanUndo() bool { return c.State == cardDeclined }

// checkLine is one check of the risk check run for a card.
type checkLine struct {
	Passed bool
	// Overridden is true for a limit you chose to go over.
	Overridden bool
	Name       string
	Detail     string
}

// loadOrders reads the orders still to be sent and runs the risk check on
// each again, in one read transaction.
func loadOrders(s *Server, r *http.Request) (any, error) {
	ctx := r.Context()
	tx, err := s.store.Reader().BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	d := ordersData{}
	if res, ok := approvalResults[r.URL.Query().Get("result")]; ok {
		d.Result = &res
	} else if id := r.URL.Query().Get(noticeParam); id != "" {
		d.Result = s.proposals.take(id)
	}
	now := s.clock.Now()
	if d.Propose, err = s.proposeCard(ctx, tx, now); err != nil {
		return nil, err
	}
	if s.fromApprovalDevice(r) {
		d.CanApprove = true
		d.Hand = s.handLinksAll()
	}
	if d.orderPlan, err = s.planOrders(ctx, tx, now); err != nil {
		return nil, err
	}
	if err := s.addCases(ctx, tx, &d.orderPlan); err != nil {
		return nil, err
	}
	if at, err := strconv.ParseInt(r.URL.Query().Get(atParam), 10, 64); err == nil && d.Result != nil {
		if _, ok := d.find(at); ok {
			d.At = at
		}
	}
	if d.Pending, err = pendingOrders(ctx, tx); err != nil {
		return nil, err
	}
	return d, nil
}

// ResultAt is the last action's outcome when it was about the order with this
// id, and nil otherwise.
func (d ordersData) ResultAt(id int64) *notice {
	if d.At != id {
		return nil
	}
	return d.Result
}

// Refused lists the orders that will not go out as things stand.
func (p orderPlan) Refused() []orderCard {
	var out []orderCard
	for _, g := range p.Groups {
		for _, c := range g.Cards {
			if c.State == cardRefused {
				out = append(out, c)
			}
		}
	}
	return out
}

// upcoming lists the orders Orders shows: every one waiting for approval, and
// those whose send time has not come that you approved or declined, or that the
// risk check refused as they were proposed.
func (s *Server) upcoming(ctx context.Context, tx *sql.Tx, now time.Time) ([]orders.Order, error) {
	list, err := orders.InState(ctx, tx, orders.AwaitingApproval)
	if err != nil {
		return nil, err
	}
	approved, err := orders.InState(ctx, tx, orders.Approved)
	if err != nil {
		return nil, err
	}
	for _, o := range approved {
		if !o.Protective() && now.Before(sendTime(o)) {
			list = append(list, o)
		}
	}
	// A declined order still to be sent is for today or the next session,
	// which for a coin is tomorrow.
	today := clock.DateOf(now)
	next, err := s.calendar.NextTradingDay(today)
	if err != nil {
		return nil, fmt.Errorf("web: %w", err)
	}
	dates := []time.Time{today, today.AddDate(0, 0, 1)}
	if !next.Equal(dates[1]) {
		dates = append(dates, next)
	}
	for _, d := range dates {
		day, err := orders.ForDate(ctx, tx, d)
		if err != nil {
			return nil, err
		}
		for _, o := range day {
			if !now.Before(sendTime(o)) {
				continue
			}
			if o.State == orders.Blocked {
				ok, err := reopens(ctx, tx, o)
				if err != nil {
					return nil, err
				}
				if ok {
					list = append(list, o)
				}
				continue
			}
			if o.State != orders.Declined {
				continue
			}
			hist, err := orders.History(ctx, tx, o.ID)
			if err != nil {
				return nil, err
			}
			if hist[len(hist)-1].Actor == orders.Operator {
				list = append(list, o)
			}
		}
	}
	return list, nil
}

// reopens reports whether you could still send an order the risk check refused:
// one refused as it was proposed, with no halt or change of trading mode since.
func reopens(ctx context.Context, tx *sql.Tx, o orders.Order) (bool, error) {
	ok, err := orders.Reopens(ctx, tx, o)
	if err != nil || !ok {
		return false, err
	}
	past, err := overtaken(ctx, tx, o.Updated)
	return !past, err
}

// find is the card of the order with this id.
func (p orderPlan) find(id int64) (orderCard, bool) {
	for _, g := range p.Groups {
		for _, c := range g.Cards {
			if c.ID == id {
				return c, true
			}
		}
	}
	return orderCard{}, false
}

// turn is where an order comes in its send, as the execution layer takes them:
// the sells you approved, the sells that wait, the buys you approved, then the
// buys that wait. A declined order is placed as if it waited.
func turn(o orders.Order) int {
	n := 0
	if o.Side != signals.SideSell {
		n = 2
	}
	if o.State != orders.Approved {
		n++
	}
	return n
}

// place is where o's send comes among the sends at one time: 0 for the 09:35
// send, then each strategy with its own runs, in the strategy file's order.
func (s *Server) place(o orders.Order) int {
	if !o.Scheduled() {
		return 0
	}
	for i, def := range s.strategy.Strategies {
		if def.Name == o.Strategy {
			return i + 1
		}
	}
	return len(s.strategy.Strategies) + 1
}

// placed is an order the plan has worked through and that may take a place in
// the day's limits.
type placed struct {
	order orders.Order
	state string
	day   risk.DayOrder
}

// ahead is what counts against o of the orders worked through before it, and
// those of them you approved. An order that needs your approval first does not
// count against one that goes without it, and one left behind by its send
// counts only within that send.
func (s *Server) ahead(o orders.Order, through []placed) (all, own []risk.DayOrder) {
	for _, p := range through {
		sameSend := sendTime(p.order).Equal(sendTime(o)) && s.place(p.order) == s.place(o)
		switch {
		case !p.order.Date.Equal(o.Date),
			p.state == cardAsking && o.State == orders.Approved,
			p.state == cardDue && !sameSend:
			continue
		case p.state == cardApproved:
			own = append(own, p.day)
		}
		all = append(all, p.day)
	}
	return all, own
}

// planOrders works out what happens to each order still to be sent, by going
// through them as the send does and counting each one that goes against the
// next. A waiting sell also counts the buys of its send that you approved and
// that would go, though they come after it, so it never takes their place.
func (s *Server) planOrders(ctx context.Context, tx *sql.Tx, now time.Time) (orderPlan, error) {
	auto, err := limits.ReadAutomatic(ctx, tx)
	if err != nil {
		// The send leaves waiting orders alone then, so the page says so too.
		s.logger.Error("automatic orders setting not read", "reason", err.Error())
		auto = limits.AutomaticModes{}
	}
	list, err := s.upcoming(ctx, tx, now)
	if err != nil {
		return orderPlan{}, err
	}
	slices.SortStableFunc(list, func(a, b orders.Order) int {
		if c := sendTime(a).Compare(sendTime(b)); c != 0 {
			return c
		}
		// At one time the 09:35 send comes first, then each strategy's own run
		// in turn.
		if c := s.place(a) - s.place(b); c != 0 {
			return c
		}
		if c := turn(a) - turn(b); c != 0 {
			return c
		}
		return int(a.ID - b.ID)
	})
	var yours []int64 // the approved orders, counted here and not by the snapshot
	for _, o := range list {
		if o.State == orders.Approved {
			yours = append(yours, o.ID)
		}
	}

	known := map[string]standing{}
	snapshot := func(o orders.Order) (risk.Snapshot, error) {
		st, ok := known[standingKey(o)]
		if !ok {
			var err error
			if st, err = s.standing(ctx, tx, o, now); err != nil {
				return risk.Snapshot{}, err
			}
			known[standingKey(o)] = st
		}
		return st.snapshot(ctx, tx, o, yours...)
	}

	p := orderPlan{Automatic: auto.For(s.strategy, s.mode, "")}
	var through []placed
	selling := map[string]money.Quantity{}
	byStrategy := map[string][]orderCard{}
	for _, o := range list {
		sellKey := o.Date.Format(clock.DateLayout) + " " + o.Strategy + " " + o.Symbol
		before, own := s.ahead(o, through)
		if o.Side == signals.SideSell && o.State != orders.Approved {
			for _, b := range list {
				if b.State != orders.Approved || b.Side != signals.SideBuy || !sendTime(b).Equal(sendTime(o)) || s.place(b) != s.place(o) {
					continue
				}
				snap, err := snapshot(b)
				if err != nil {
					return orderPlan{}, err
				}
				snap.DayOrders = append(snap.DayOrders, before...)
				if s.checker.Check(riskOrder(b), snap).Passed() {
					d := dayOrder(b, nil)
					before, own = append(before, d), append(own, d)
				}
			}
		}
		snap, err := snapshot(o)
		if err != nil {
			return orderPlan{}, err
		}
		c, held, err := s.card(ctx, tx, o, now, snap, before, own, selling[sellKey], auto.For(s.strategy, s.mode, o.Strategy))
		if err != nil {
			return orderPlan{}, err
		}
		if held != "" {
			p.Held = held
		}
		c.uncounted = slices.DeleteFunc(slices.Clone(yours), func(id int64) bool {
			return slices.ContainsFunc(through, func(b placed) bool { return b.order.ID == id })
		})
		if c.Waits() && now.Before(c.at) {
			p.Approve = append(p.Approve, o.ID)
		}
		if c.Waits() || c.State == cardApproved {
			d := risk.DayOrder{Strategy: o.Strategy, Symbol: o.Symbol, Kind: riskKind(o), Value: c.value, Open: c.buy, Override: o.Overrides}
			through = append(through, placed{order: o, state: c.State, day: d})
			if !c.buy && c.Waits() {
				selling[sellKey] = selling[sellKey].Add(o.Quantity)
			}
		}
		byStrategy[o.Strategy] = append(byStrategy[o.Strategy], c)
	}
	p.group(s, byStrategy)
	return p, nil
}

// group puts the cards under their strategies, in the strategy file's order,
// and counts them.
func (p *orderPlan) group(s *Server, byStrategy map[string][]orderCard) {
	var names []string
	for _, def := range s.strategy.Strategies {
		names = append(names, def.Name)
	}
	var rest []string
	for name := range byStrategy {
		if !slices.Contains(names, name) {
			rest = append(rest, name)
		}
	}
	slices.Sort(rest)
	var buys money.Money
	when, same := "", true
	for _, name := range append(names, rest...) {
		cards := byStrategy[name]
		if len(cards) == 0 {
			continue
		}
		g := orderGroup{Strategy: name, Href: strategiesPath + "/" + url.PathEscape(name), Cards: cards}
		for _, c := range cards {
			if c.State != cardDeclined && c.State != cardDue && c.State != cardLate {
				g.Left++
			}
			switch c.State {
			case cardDue:
				p.Due++
				continue
			case cardGoing, cardApproved:
				p.Going++
			case cardAsking:
				p.Asking++
			default:
				continue
			}
			g.Going++
			if c.buy {
				buys = buys.Add(c.value)
			}
			if g.When == "" {
				g.When = c.Deadline
			}
			if when == "" {
				when = c.Deadline
			}
			same = same && when == c.Deadline
		}
		p.Groups = append(p.Groups, g)
	}
	if !buys.IsZero() {
		p.Buys = cents(buys)
	}
	if same {
		p.When = when
	}
}

// goingIDs are the orders that go out, or would once approved.
func (p orderPlan) goingIDs() map[int64]string {
	out := map[int64]string{}
	for _, g := range p.Groups {
		for _, c := range g.Cards {
			if c.State == cardGoing || c.State == cardApproved || c.State == cardAsking {
				out[c.ID] = c.Symbol
			}
		}
	}
	return out
}

// card is one order as Orders shows it, with the risk check run again as if
// the orders in before went first, on top of those in snap, and selling shares
// were already being sold. own are those of before that you approved: an order
// refused with before but not with own is only over a limit the waiting orders
// ahead of it fill.
// The second result is why nothing goes out at all, or "".
func (s *Server) card(ctx context.Context, tx *sql.Tx, o orders.Order, now time.Time, snap risk.Snapshot,
	before, own []risk.DayOrder, selling money.Quantity, automatic bool) (orderCard, string, error) {
	at := sendTime(o)
	day := snap.DayOrders
	snap.DayOrders = append(slices.Clone(day), before...)
	v := s.checker.Check(riskOrder(o), snap)
	explained, err := feed.Explanation(ctx, tx, o.Key)
	if err != nil {
		return orderCard{}, "", err
	}
	if explained != nil && explained.Symbol != o.Symbol {
		explained = nil
	}
	words, _ := actionOf(o.Kind)
	c := orderCard{
		ID: o.ID, Symbol: o.Symbol, Strategy: o.Strategy, Action: words,
		Why:         plainWhy(o.Kind, o.Reason),
		Shares:      o.Quantity.String(),
		Reason:      reasonParts(o.Reason),
		Deadline:    sendWords(at),
		Explanation: freshItem(explained, now),
		at:          at,
		buy:         o.Side == signals.SideBuy,
		hand:        strings.HasPrefix(o.Reason, handReason),
		Over:        len(o.Overrides) > 0,
		blocked:     o.State == orders.Blocked,
	}
	switch {
	case o.Price != nil:
		c.value = o.Price.Mul(o.Quantity)
		c.Amount = cents(c.value)
		limit := dollars(o.Price.Money())
		switch o.Type {
		case orders.DayLimitBuy:
			c.Price = "At most " + limit + " a share"
		case orders.LimitSell:
			c.Price = "At least " + limit + " a share"
		default:
			c.Price = "Stop at " + limit
		}
	default:
		c.Price = "Whatever it opens at"
		if last, ok := snap.LastCloses[o.Symbol]; ok {
			c.value = last.Mul(o.Quantity)
			c.Amount = "about " + cents(c.value)
			c.Price += "; it last closed at " + dollars(last.Money())
		}
	}
	held, refusals, over := "", 0, 0
	for _, r := range v.Results {
		line := checkLine{Passed: r.Passed, Overridden: r.Overridden, Name: r.Check, Detail: r.Detail}
		c.Checks = append(c.Checks, line)
		if r.Overridden {
			over++
		}
		// An override you gave before is still one to give again if another limit
		// has stopped the order since.
		if r.Limit {
			c.Limits = append(c.Limits, line)
		}
		if r.Passed || r.Overridden {
			continue
		}
		refusals++
		if r.Check == risk.CheckSwitch {
			held = r.Detail // the page says it once, not on every order
			continue
		}
		c.Refused = append(c.Refused, r.Detail)
	}
	switch {
	case v.Passed() && over > 0:
		c.CheckWords = fmt.Sprintf("Passes %d of %d risk checks; you chose to go over the rest", len(c.Checks)-over, len(c.Checks))
	case v.Passed():
		c.CheckWords = fmt.Sprintf("Passes all %d risk checks", len(c.Checks))
	case len(c.Checks) == 0:
		c.CheckWords = "The risk check ran no checks"
		c.Refused = []string{c.CheckWords + "."}
	default:
		c.CheckWords = fmt.Sprintf("Refused by %d of %d risk checks", refusals, len(c.Checks))
	}
	// The order can go anyway when limits of yours are all that refuse it.
	c.CanOverride = v.Overridable()
	if o.State == orders.AwaitingApproval && len(c.Refused) > 0 && len(own) < len(before) {
		snap.DayOrders = append(slices.Clone(day), own...)
		c.Alone = true
		for _, r := range s.checker.Check(riskOrder(o), snap).Results {
			c.Alone = c.Alone && (r.Passed || r.Check == risk.CheckSwitch)
		}
		if c.Alone {
			why, err := execution.Oversold(ctx, tx, o, money.Quantity{})
			if err != nil {
				return orderCard{}, "", err
			}
			c.Alone = why == ""
			c.Refused = []string{"The orders ahead of it reach a limit. Decline one of them to make room."}
			if c.CanOverride {
				c.Refused = []string{"The orders ahead of it reach a limit. Decline one of them to make room, or send this one anyway."}
			}
		}
	}
	if o.State == orders.AwaitingApproval && len(c.Refused) == 0 {
		why, err := execution.Oversold(ctx, tx, o, selling)
		if err != nil {
			return orderCard{}, "", err
		}
		if why != "" {
			c.Refused = []string{why}
		}
	}
	switch {
	case c.blocked && v.Passed():
		c.Refused = []string{"The risk check refused it when it was proposed. It would pass now."}
		c.CanOverride = true
	case c.blocked && len(c.Refused) == 0:
		// Only the switch or the broker stops it now, but it does not wait either.
		c.Refused = []string{"The risk check refused it when it was proposed."}
	}
	if c.CanOverride {
		why, err := execution.Oversold(ctx, tx, o, selling)
		if err != nil {
			return orderCard{}, "", err
		}
		if why != "" {
			c.CanOverride = false
			c.Refused = append(c.Refused, why)
		}
	}
	switch {
	case o.State == orders.Declined:
		c.State, c.Refused = cardDeclined, nil
	case !now.Before(at) && (!automatic || o.State != orders.AwaitingApproval || now.After(at.Add(execution.AutomaticGrace))):
		c.State, c.Refused = cardLate, nil
	case len(c.Refused) > 0:
		c.State = cardRefused
	case o.State == orders.Approved:
		c.State = cardApproved
	case !now.Before(at):
		c.State = cardDue
	case automatic:
		c.State = cardGoing
	default:
		c.State = cardAsking
	}
	return c, held, nil
}
