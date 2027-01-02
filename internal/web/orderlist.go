package web

import (
	"context"
	"database/sql"
	"slices"

	"github.com/alexherrero/sherwood/internal/money"
	"github.com/alexherrero/sherwood/internal/orders"
)

// orderView is one order with its whole history and its fills. Every figure
// is text already formatted from the money types.
type orderView struct {
	Symbol   string
	Strategy string
	Action   string
	Badge    string
	State    string
	StateBox string
	Shares   string
	Price    string
	// Gist is the order's size in a few words, for its row: what it filled
	// for, what it comes to at its limit, or its shares.
	Gist string
	// Why is one plain sentence on why the rule proposed it, and Reason the
	// rule's own reason, a step to a line.
	Why    string
	Reason []string
	// Ended is what stopped an order that did not trade, or nil.
	Ended   *eventView
	Verdict []verdictLine
	History []eventView
	Fills   []fillView
	// Filled is the shares filled so far and their value, when any filled.
	Filled string
}

type eventView struct {
	At     string
	Change string
	Reason string
}

type fillView struct {
	Date   string
	At     string
	Shares string
	Price  string
	Value  string
	Reason string
}

// states words each order state and picks its badge.
var states = map[orders.State]struct{ words, badge string }{
	orders.Proposed:         {"Proposed", "badge--hold"},
	orders.AwaitingApproval: {"Waiting", "badge--waiting"},
	orders.Approved:         {"Approved", "badge--passed"},
	orders.Declined:         {"Declined", "badge--hold"},
	orders.Blocked:          {"Blocked", "badge--blocked"},
	orders.Submitted:        {"Sent", "badge--hold"},
	orders.Accepted:         {"Accepted by the broker", "badge--passed"},
	orders.PartiallyFilled:  {"Partly filled", "badge--passed"},
	orders.Filled:           {"Filled", "badge--passed"},
	orders.Cancelled:        {"Cancelled", "badge--hold"},
	orders.Rejected:         {"Rejected by the broker", "badge--blocked"},
	orders.Expired:          {"Expired", "badge--hold"},
	orders.Unknown:          {"Unknown: being looked up", "badge--blocked"},
}

func stateOf(st orders.State) (string, string) {
	if w, ok := states[st]; ok {
		return w.words, w.badge
	}
	return string(st), "badge--hold"
}

// actors words who moved an order.
var actors = map[orders.Actor]string{
	orders.Proposer:       "the proposal",
	orders.Risk:           "the risk check",
	orders.Operator:       "you",
	orders.Automatic:      "automatic orders",
	orders.StopSwitch:     "the stop switch",
	orders.Execution:      "the send",
	orders.Broker:         "the broker",
	orders.Reconciliation: "reconciliation",
	orders.Expiry:         "expiry",
	orders.ModeChange:     "the change of trading mode",
}

func actorOf(a orders.Actor) string {
	if w, ok := actors[a]; ok {
		return w
	}
	return string(a)
}

// stopped are the states of an order that something kept from trading, or that
// needs looking into. Its row says what, without another tap.
var stopped = []orders.State{orders.Declined, orders.Blocked, orders.Cancelled, orders.Rejected, orders.Expired, orders.Unknown}

// orderGist is an order's size in a few words, given its fills.
func orderGist(o orders.Order, fills []orders.Fill) string {
	if len(fills) > 0 {
		qty, value := filled(fills)
		if qty.Cmp(o.Quantity) < 0 {
			return qty.String() + " of " + o.Quantity.String() + " shares, " + cents(value)
		}
		return cents(value)
	}
	if o.Type == orders.DayLimitBuy && o.Price != nil {
		return cents(o.Price.Mul(o.Quantity))
	}
	if o.Quantity.String() == "1" {
		return "1 share"
	}
	return o.Quantity.String() + " shares"
}

// filled adds up fills: the shares and what they came to.
func filled(fills []orders.Fill) (money.Quantity, money.Money) {
	qty, value := fills[0].Quantity, fills[0].Value
	for _, f := range fills[1:] {
		qty, value = qty.Add(f.Quantity), value.Add(f.Value)
	}
	return qty, value
}

// recentRows are orders as a stock's or a strategy's page lists them.
func recentRows(ctx context.Context, tx *sql.Tx, list []orders.Order) ([]recentOrder, error) {
	var out []recentOrder
	for _, o := range list {
		fills, err := orders.Fills(ctx, tx, o.ID)
		if err != nil {
			return nil, err
		}
		action, _ := actionOf(o.Kind)
		state, badge := stateOf(o.State)
		out = append(out, recentOrder{Date: day(o.Date), Action: action, Symbol: o.Symbol, Strategy: o.Strategy,
			Gist: orderGist(o, fills), State: state, Badge: badge})
	}
	return out, nil
}

// recentOrder is one line of a page's recent orders.
type recentOrder struct {
	Date, Action, Symbol, Strategy, Gist, State, Badge string
}

func orderRow(ctx context.Context, tx *sql.Tx, o orders.Order) (orderView, error) {
	action, badge := actionOf(o.Kind)
	state, box := stateOf(o.State)
	v := orderView{
		Symbol: o.Symbol, Strategy: o.Strategy, Action: action, Badge: badge, State: state, StateBox: box,
		Shares: o.Quantity.String(), Why: plainWhy(o.Kind, o.Reason), Reason: reasonParts(o.Reason), Verdict: storedVerdict(o.Verdict),
	}
	switch {
	case o.Type == orders.DayLimitBuy && o.Price != nil:
		v.Price = "Day limit " + dollars(o.Price.Money())
	case o.Type == orders.Stop && o.Price != nil:
		v.Price = "Stop at " + dollars(o.Price.Money())
	default:
		v.Price = "At the open"
	}
	hist, err := orders.History(ctx, tx, o.ID)
	if err != nil {
		return orderView{}, err
	}
	for _, e := range hist {
		to, _ := stateOf(e.To)
		change := "Made by " + actorOf(e.Actor) + ": " + to
		if e.From != "" {
			from, _ := stateOf(e.From)
			change = from + " to " + to + ", by " + actorOf(e.Actor)
		}
		v.History = append(v.History, eventView{At: when(e.At), Change: change, Reason: e.Reason})
	}
	if n := len(v.History); n > 0 && slices.Contains(stopped, o.State) {
		v.Ended = &v.History[n-1]
	}
	fills, err := orders.Fills(ctx, tx, o.ID)
	if err != nil {
		return orderView{}, err
	}
	v.Gist = orderGist(o, fills)
	for _, f := range fills {
		v.Fills = append(v.Fills, fillView{
			Date: day(f.Date), At: when(f.At), Shares: f.Quantity.String(),
			Price: dollars(f.Price.Money()), Value: cents(f.Value), Reason: f.Reason,
		})
	}
	if len(fills) > 0 {
		qty, value := filled(fills)
		v.Filled = qty.String() + " of " + o.Quantity.String() + " shares, " + cents(value)
	}
	return v, nil
}
