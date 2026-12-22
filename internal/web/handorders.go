package web

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/shopspring/decimal"

	"github.com/alexherrero/sherwood/internal/clock"
	"github.com/alexherrero/sherwood/internal/coins"
	"github.com/alexherrero/sherwood/internal/config"
	"github.com/alexherrero/sherwood/internal/holdings"
	"github.com/alexherrero/sherwood/internal/money"
	"github.com/alexherrero/sherwood/internal/orders"
	"github.com/alexherrero/sherwood/internal/prices"
	"github.com/alexherrero/sherwood/internal/signals"
)

// A hand order is one you place yourself for a strategy, from its page on an
// approval device: a buy of a stock by dollars or shares, or a sell of some
// or all of a holding. It is an ordinary order with a hand key
// (orders.HandKey): it goes through the same state machine, the same risk
// check (the day's order cap included), the 09:35 send with its check just
// before sending, and expiry. Placing it approves it, so its history reads:
// created by you, passed by the risk check, approved by you. A strategy with
// its own runs, and a coin, trade at those runs, so they take no hand order.

// The hand order form's fields.
const (
	handSide   = "side"
	handSymbol = "symbol"
	handAmount = "amount"
	handShares = "shares"
	handAll    = "all"
	handToken  = "hand"
)

// handPath is where a strategy's page posts a hand order.
const handPath = strategiesPath + "/{name}/order"

// mountHand registers the hand order action, for approval devices only.
func (s *Server) mountHand() {
	s.HandleChange(handPath, http.HandlerFunc(s.placeHand), ApprovalDevicesOnly)
}

// handForm is the strategy page's hand order card.
type handForm struct {
	// Token is the form's one-time token: posting it twice finds the first
	// order.
	Token string
	// Session and GoesOut say when an order placed now goes out.
	Session, GoesOut string
	// Held lists the book's stocks, for the sell form.
	Held []handHolding
	// Buy fills the buy form's symbol, when a link asked for a buy.
	Buy string
}

// handHolding is one stock the book holds; Selected picks it in the sell
// form, when a link asked to sell it.
type handHolding struct {
	Symbol, Shares string
	Selected       bool
}

// A link to a strategy's page can fill its hand order form: which stock,
// and whether to buy or sell it, as a stock's page links each strategy that
// holds the stock.
const (
	handSymbolParam = "symbol"
	handSideParam   = "side"
)

// prefill fills the form from a link's symbol and side. A sell picks the
// holding only when the book holds it.
func (f *handForm) prefill(symbol, side string) {
	symbol = strings.ToUpper(strings.TrimSpace(symbol))
	if symbol == "" || len(symbol) > 20 {
		return
	}
	switch side {
	case "buy":
		f.Buy = symbol
	case "sell":
		for i := range f.Held {
			f.Held[i].Selected = f.Held[i].Symbol == symbol
		}
	}
}

// handTokenOf draws a one-time token for a hand order form.
func handTokenOf() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("web: a hand order token: %w", err)
	}
	return hex.EncodeToString(b), nil
}

// handSession is the trading date an order placed at now is for: today's,
// if today is a trading day and its 09:35 send has not come, or else the
// next trading day's.
func (s *Server) handSession(now time.Time) (time.Time, error) {
	today := clock.DateOf(now)
	open, err := s.calendar.IsTradingDay(today)
	if err != nil {
		return time.Time{}, fmt.Errorf("web: %w", err)
	}
	if open && now.Before(sendDeadline(today)) {
		return today, nil
	}
	d, err := s.calendar.NextTradingDay(today)
	if err != nil {
		return time.Time{}, fmt.Errorf("web: %w", err)
	}
	return d, nil
}

// handDef is the strategy name may take hand orders, or why it may not.
func (s *Server) handDef(name string) (config.StrategyDef, string) {
	for _, def := range s.strategy.Strategies {
		if def.Name != name {
			continue
		}
		if def.Scheduled() {
			return def, name + " trades at its own runs, so it takes no order placed by hand."
		}
		return def, ""
	}
	return config.StrategyDef{}, name + " is not in the strategy file, so it takes no orders."
}

// handLink is a strategy that takes hand orders, linked to its form.
type handLink struct {
	Name, Href string
}

// handLinksAll lists the strategy file's strategies that take hand orders,
// in its order.
func (s *Server) handLinksAll() []handLink {
	var out []handLink
	for _, def := range s.strategy.Strategies {
		if _, why := s.handDef(def.Name); why == "" {
			out = append(out, handLink{Name: def.Name, Href: strategiesPath + "/" + url.PathEscape(def.Name) + "#hand-order"})
		}
	}
	return out
}

// handCard is the strategy page's hand order card, or nil when the strategy
// takes no hand order.
func (s *Server) handCard(name string, held []holdings.Holding, now time.Time) (*handForm, error) {
	if _, why := s.handDef(name); why != "" {
		return nil, nil
	}
	token, err := handTokenOf()
	if err != nil {
		return nil, err
	}
	session, err := s.handSession(now)
	if err != nil {
		return nil, err
	}
	f := &handForm{Token: token, Session: session.Format("Mon 2 Jan"), GoesOut: goesOut(sendDeadline(session), now)}
	for _, h := range held {
		f.Held = append(f.Held, handHolding{Symbol: h.Symbol, Shares: h.Quantity.String()})
	}
	return f, nil
}

// handRequest is a hand order as the form gave it.
type handRequest struct {
	strategy, side, symbol, amount, shares, token string
	all                                           bool
}

// errRefused says why a hand order was not placed; nothing was written.
type errRefused struct{ why string }

func (e errRefused) Error() string { return e.why }

func refused(format string, args ...any) error { return errRefused{fmt.Sprintf(format, args...)} }

// placeHand places a hand order and goes back to the strategy's page with
// the outcome.
func (s *Server) placeHand(w http.ResponseWriter, r *http.Request) {
	device, _ := callerAddr(r) // the device check already passed, so this is set
	f := r.PostForm
	rq := handRequest{strategy: r.PathValue("name"), side: f.Get(handSide),
		symbol: strings.ToUpper(strings.TrimSpace(f.Get(handSymbol))), amount: strings.TrimSpace(f.Get(handAmount)),
		shares: strings.TrimSpace(f.Get(handShares)), all: f.Get(handAll) != "", token: f.Get(handToken)}
	n, err := s.hand(r.Context(), rq, device.String())
	var no errRefused
	switch {
	case errors.As(err, &no):
		n = notice{Class: "notice--warning", Title: "Not placed.", Body: no.why + " Nothing was recorded."}
	case err != nil:
		s.logger.Error("a hand order failed", "strategy", rq.strategy, "reason", err.Error())
		n = notice{Class: "notice--warning", Title: "Not placed.",
			Body: "Sherwood could not record the order, so nothing was changed. Try again."}
	}
	id := s.hands.set(n)
	http.Redirect(w, r, strategiesPath+"/"+url.PathEscape(rq.strategy)+"?result=hand&"+noticeParam+"="+id, http.StatusSeeOther)
}

// hand works out, checks and records one hand order, and words what
// happened. An errRefused says why it was not placed.
func (s *Server) hand(ctx context.Context, rq handRequest, device string) (notice, error) {
	if _, why := s.handDef(rq.strategy); why != "" {
		return notice{}, refused("%s", why)
	}
	if rq.token == "" || len(rq.token) > 64 {
		return notice{}, refused("The form was out of date. Open the page again and place the order once more.")
	}
	if rq.side != "buy" && rq.side != "sell" {
		return notice{}, refused("Choose to buy or to sell.")
	}
	if coins.IsSymbol(rq.symbol) {
		return notice{}, refused("A coin trades at its strategy's own runs, so it takes no order placed by hand.")
	}
	if err := prices.CheckSymbol(rq.symbol); err != nil {
		return notice{}, refused("%q is not a stock symbol.", rq.symbol)
	}
	now := s.clock.Now()
	session, err := s.handSession(now)
	if err != nil {
		return notice{}, err
	}

	var out notice
	err = orders.Update(ctx, s.store, func(tx *sql.Tx) error {
		n, err := s.handOrder(ctx, tx, rq, session, device)
		if err != nil {
			return err
		}
		o, created, err := orders.Create(ctx, tx, n, orders.Operator, now)
		if err != nil {
			return err
		}
		if !created {
			out = notice{Class: "notice--info", Title: "That order was already placed.",
				Body: "The form was sent twice, so the first order stands. Recent orders below shows it."}
			return nil
		}
		snap, err := s.snapshot(ctx, tx, o, now)
		if err != nil {
			return err
		}
		v := s.checker.Check(riskOrder(o), snap)
		if !v.Passed() {
			why := v.Reason()
			if why == "" {
				why = "The risk check did not pass the order."
			}
			if _, err := orders.Move(ctx, tx, o.ID, orders.Change{To: orders.Blocked, Actor: orders.Risk, At: now,
				Reason:  "Refused when you placed it by hand on the approval device " + device + ": " + why,
				Verdict: v.String()}); err != nil {
				return err
			}
			out = notice{Class: "notice--warning", Title: "Not placed: the risk check refused it.",
				Body: why + " The order is recorded as blocked and will not be sent."}
			return nil
		}
		if o, err = orders.Move(ctx, tx, o.ID, orders.Change{To: orders.AwaitingApproval, Actor: orders.Risk, At: now,
			Reason: "The risk check passed.", Verdict: v.String()}); err != nil {
			return err
		}
		if o, err = orders.Move(ctx, tx, o.ID, orders.Change{To: orders.Approved, Actor: orders.Operator, At: now,
			Reason: "You placed it by hand on the approval device " + device + ", which approves it."}); err != nil {
			return err
		}
		out = placedNotice(o, now)
		return nil
	})
	if err = s.stop.OrderError(ctx, err); err != nil {
		return notice{}, err
	}
	return out, nil
}

// placedNotice words a placed hand order.
func placedNotice(o orders.Order, now time.Time) notice {
	verb := "Buy"
	if o.Side == signals.SideSell {
		verb = "Sell"
	}
	how := "at the open"
	if o.Price != nil {
		how = "at a limit of " + o.Price.String()
	}
	return notice{Class: "notice--info",
		Title: fmt.Sprintf("Placed and approved: %s %s %s for %s.", strings.ToLower(verb), o.Quantity, o.Symbol, o.Strategy),
		Body: fmt.Sprintf("%s on %s, %s, after one more risk check just before it goes.",
			goesOut(sendTime(o), now), o.Date.Format("Mon 2 Jan"), how)}
}

// handOrder works out the order a hand request makes, reading the book and
// the latest checked closes in tx.
func (s *Server) handOrder(ctx context.Context, tx *sql.Tx, rq handRequest, session time.Time, device string) (orders.New, error) {
	books, err := holdings.CurrentBooks(ctx, tx)
	if err != nil && !errors.Is(err, holdings.ErrNone) {
		return orders.New{}, err
	}
	own, _ := books.Find(rq.strategy, rq.symbol)
	policy := money.PolicyFor(s.strategy.Limits.FractionalShares)
	n := orders.New{Strategy: rq.strategy, Symbol: rq.symbol, Date: session, StrategyHash: s.strategy.Hash, Hand: rq.token}
	placed := "Placed by hand on the approval device " + device

	if rq.side == "sell" {
		if own.Quantity.IsZero() {
			return orders.New{}, refused("%s holds no %s to sell.", rq.strategy, rq.symbol)
		}
		selling, err := sellsUnder(ctx, tx, rq.strategy, rq.symbol, session, 0)
		if err != nil {
			return orders.New{}, err
		}
		free, err := own.Quantity.Sub(selling)
		if err != nil || free.IsZero() {
			return orders.New{}, refused("%s's %s shares of %s are already in sells for %s.", rq.strategy, own.Quantity,
				rq.symbol, session.Format("Mon 2 Jan"))
		}
		q := free
		if !rq.all {
			if q, err = money.ParseQuantity(rq.shares); err != nil || q.IsZero() {
				return orders.New{}, refused("Give the shares to sell, or choose to sell them all.")
			}
			if err := policy.Check(q); err != nil {
				return orders.New{}, refused("%s shares: %s.", q, err.Error())
			}
			if q.Cmp(free) > 0 {
				if selling.IsZero() {
					return orders.New{}, refused("%s holds %s shares of %s, fewer than the %s asked.", rq.strategy, own.Quantity, rq.symbol, q)
				}
				return orders.New{}, refused("%s holds %s shares of %s and %s are already in sells for %s, so %s are left to sell, fewer than the %s asked.",
					rq.strategy, own.Quantity, rq.symbol, selling, session.Format("Mon 2 Jan"), free, q)
			}
		}
		n.Kind, n.Quantity = signals.KindSell, q
		n.Reason = fmt.Sprintf("%s: sells all %s shares at the open", placed, q)
		switch {
		case q.Equal(own.Quantity):
		case q.Equal(free):
			n.Reason = fmt.Sprintf("%s: sells the last %s of %s shares at the open; sells for %s already cover the rest",
				placed, q, own.Quantity, session.Format("Mon 2 Jan"))
		default:
			n.Kind = signals.KindTrim
			n.Reason = fmt.Sprintf("%s: sells %s of %s shares at the open", placed, q, own.Quantity)
		}
		return n, nil
	}

	prev, err := s.calendar.PreviousTradingDay(session)
	if err != nil {
		return orders.New{}, fmt.Errorf("web: %w", err)
	}
	closes, err := prices.LatestCloses(ctx, tx, prev)
	if err != nil {
		return orders.New{}, err
	}
	closePrice, ok := closes[rq.symbol]
	if !ok {
		return orders.New{}, refused("%s has no checked close yet, so there is no price to set a limit from. Add it to the watchlist, and the next after-close run checks its price.", rq.symbol)
	}
	margin, err := decimal.NewFromString(s.strategy.Limits.BuyLimitMargin.String())
	if err != nil {
		return orders.New{}, fmt.Errorf("web: buy_limit_margin: %w", err)
	}
	limit, err := money.RoundPrice(closePrice.Decimal().Mul(decimal.NewFromInt(1).Add(margin)))
	if err != nil {
		return orders.New{}, err
	}
	var q money.Quantity
	var sized string
	switch {
	case rq.amount != "":
		dollars, err := money.ParseMoney(strings.TrimPrefix(rq.amount, "$"))
		if err != nil || !dollars.IsPositive() {
			return orders.New{}, refused("%q is not a dollar amount.", rq.amount)
		}
		if q, err = policy.Round(dollars.Decimal().Div(limit.Decimal())); err != nil {
			return orders.New{}, err
		}
		if q.IsZero() {
			return orders.New{}, refused("%s buys no whole share of %s at a limit of %s.", dollars, rq.symbol, limit)
		}
		sized = fmt.Sprintf("%s of %s for %s", q, rq.symbol, dollars)
	case rq.shares != "":
		if q, err = money.ParseQuantity(rq.shares); err != nil || q.IsZero() {
			return orders.New{}, refused("Give the shares to buy, or a dollar amount.")
		}
		if err := policy.Check(q); err != nil {
			return orders.New{}, refused("%s shares: %s.", q, err.Error())
		}
		sized = fmt.Sprintf("%s shares of %s", q, rq.symbol)
	default:
		return orders.New{}, refused("Give a dollar amount or the shares to buy.")
	}
	n.Kind = signals.KindBuy
	if !own.Quantity.IsZero() {
		n.Kind = signals.KindAdd
	}
	n.Quantity, n.Price = q, &limit
	n.Reason = fmt.Sprintf("%s: buys %s; limit %s is the latest checked close of %s plus %s", placed, sized, limit,
		closePrice, margin.Mul(decimal.NewFromInt(100)).String()+"%")
	return n, nil
}

// sellsUnder is the shares of symbol that the strategy's ordinary sells for
// the session already cover: those approved, sent, or in an unclear state, less what a partly filled one has already filled
// (the book no longer holds those). Protective stops are left out: they
// rest over the whole holding and are resized when it changes. except
// leaves one order out.
func sellsUnder(ctx context.Context, tx *sql.Tx, strategy, symbol string, session time.Time, except int64) (money.Quantity, error) {
	list, err := orders.ForDate(ctx, tx, session)
	if err != nil {
		return money.Quantity{}, err
	}
	var total money.Quantity
	for _, o := range list {
		if o.ID == except || o.Strategy != strategy || o.Symbol != symbol || o.Side != signals.SideSell || o.Protective() {
			continue
		}
		switch o.State {
		case orders.Approved, orders.Submitted, orders.Accepted, orders.Unknown:
			total = total.Add(o.Quantity)
		case orders.PartiallyFilled:
			left := o.Quantity
			fills, err := orders.Fills(ctx, tx, o.ID)
			if err != nil {
				return money.Quantity{}, err
			}
			for _, f := range fills {
				if left, err = left.Sub(f.Quantity); err != nil {
					return money.Quantity{}, err
				}
			}
			total = total.Add(left)
		}
	}
	return total, nil
}
