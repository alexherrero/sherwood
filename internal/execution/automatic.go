package execution

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/alexherrero/sherwood/internal/clock"
	"github.com/alexherrero/sherwood/internal/config"
	"github.com/alexherrero/sherwood/internal/halt"
	"github.com/alexherrero/sherwood/internal/holdings"
	"github.com/alexherrero/sherwood/internal/limits"
	"github.com/alexherrero/sherwood/internal/money"
	"github.com/alexherrero/sherwood/internal/orders"
	"github.com/alexherrero/sherwood/internal/risk"
	"github.com/alexherrero/sherwood/internal/signals"
)

// Automatic orders. While your standing approval is on (limits.Automatic), a
// send also takes the orders due at it that still wait for approval. It
// approves each one just before that order's own send, never all of them
// first, so a stop, a crash or the switch part way leaves the rest waiting and
// still yours to decline. The risk check then runs on it like any other order.
//
// Nothing goes without a tap when the switch is on, the broker is not
// healthy, the send is more than AutomaticGrace late, or the setting cannot
// be read: those orders keep waiting, and expire with their session or run.
// The same holds for one a send approved here and then failed to send, so a
// second send never takes it on the strength of the first.

// AutomaticGrace is how long after its time a send still takes orders that
// you did not approve. After a longer outage you may not have been able to
// decline them.
const AutomaticGrace = 15 * time.Minute

// automaticReason is the reason recorded when the standing approval approves
// an order.
const automaticReason = "You had not declined it when its send came, so it was approved automatically."

// sendDue is when the send was due: its run's time, or 09:35 ET.
func (r *run) sendDue() time.Time {
	if r.scope.run != nil {
		return *r.scope.run
	}
	return daySend(r.session)
}

// dueAt is when o's own send is due.
func dueAt(o orders.Order) time.Time {
	if o.SendAt != nil {
		return *o.SendAt
	}
	return daySend(o.Date)
}

func daySend(session time.Time) time.Time {
	d := clock.DateOf(session)
	return time.Date(d.Year(), d.Month(), d.Day(), 9, 35, 0, 0, clock.Eastern)
}

// unasked reports whether o goes without your say: it still waits, or an
// earlier send approved it here and did not get to send it.
func unasked(ctx context.Context, q orders.Querier, o orders.Order) (bool, error) {
	switch o.State {
	case orders.AwaitingApproval:
		return true, nil
	case orders.Approved:
		hist, err := orders.History(ctx, q, o.ID)
		if err != nil {
			return false, err
		}
		return len(hist) > 0 && hist[len(hist)-1].Actor == orders.Automatic, nil
	default:
		return false, nil
	}
}

// hold notes an order the stop switch kept back.
func (r *run) hold(o orders.Order) {
	if o.State == orders.AwaitingApproval {
		r.res.Waiting = append(r.res.Waiting, o)
		return
	}
	r.res.Held = append(r.res.Held, o)
}

// claim reads o again just before it is sent and reports whether it may go,
// and whether it goes without your say. An order you approved may go, unless
// you have declined it since the send began. An order still waiting is
// approved here when the standing approval covers it.
// An ordinary sell taken this way is refused when the strategy's sells would
// come to more than its book holds: your tap checks that for an approved one.
func (r *run) claim(ctx context.Context, o orders.Order) (out orders.Order, ok, auto bool, err error) {
	mode := config.ModePaper
	if r.e.live {
		mode = config.ModeLive
	}
	var automatic bool
	var why, oversold string
	now := r.e.clock.Now()
	err = orders.Update(ctx, r.e.store, func(tx *sql.Tx) error {
		ok, auto, automatic, why, oversold = false, false, false, "", ""
		cur, err := orders.Get(ctx, tx, o.ID)
		if err != nil {
			return err
		}
		out = cur
		if auto, err = unasked(ctx, tx, cur); err != nil {
			return err
		}
		if !auto {
			ok = cur.State == orders.Approved // or decided since the send began
			return nil
		}
		standing, err := limits.ReadAutomatic(ctx, tx)
		if err != nil {
			// Your approved orders still go; these wait.
			why = "the automatic orders setting could not be read: " + err.Error()
			return nil //nolint:nilerr // why carries it, and the send goes on
		}
		st, err := halt.Active(ctx, tx)
		if err != nil {
			return err
		}
		switch {
		case !standing.For(r.e.strategy, mode, cur.Strategy):
			return nil
		case st.On():
			why = "the stop switch is on"
			return nil
		case !r.snap.BrokerHealthy:
			why = "the broker is not healthy"
			return nil
		case now.After(r.sendDue().Add(AutomaticGrace)):
			why = "the send is more than " + AutomaticGrace.String() + " late"
			return nil
		}
		if oversold, err = Oversold(ctx, tx, cur, money.Quantity{}); err != nil {
			return err
		}
		if cur.State == orders.Approved {
			ok = true
			return nil
		}
		at := now
		if at.Before(cur.Updated) {
			at = cur.Updated
		}
		out, err = orders.Move(ctx, tx, cur.ID, orders.Change{To: orders.Approved, Actor: orders.Automatic, At: at,
			Reason: automaticReason})
		ok, automatic = err == nil, err == nil
		return err
	})
	if err = r.e.sw.OrderError(ctx, err); err != nil {
		return orders.Order{}, false, false, fmt.Errorf("execution: %w", err)
	}
	if auto && !ok && oversold == "" {
		r.res.Waiting = append(r.res.Waiting, out)
	}
	if why != "" {
		r.e.log.Warn("order left waiting", "strategy", out.Strategy, "symbol", out.Symbol, "order_key", out.Key, "reason", why)
	}
	if automatic {
		r.res.Automatic++
		r.e.log.Info("order approved automatically", "strategy", out.Strategy, "symbol", out.Symbol,
			"signal", string(out.Kind), "order_key", out.Key, "from_state", string(orders.AwaitingApproval),
			"state", string(out.State))
	}
	if oversold != "" {
		return out, false, auto, r.block(ctx, out, risk.Verdict{Results: []risk.Result{{Check: risk.CheckSharesHeld, Detail: oversold}}})
	}
	return out, ok, auto, nil
}

// Oversold says why an ordinary sell would take its strategy's sells for the
// session past the shares its book holds, or "" when it would not. The risk
// check measures each order alone, so two sells of one stock can each pass it.
// also is shares to count as already being sold besides the session's approved
// and sent sells.
func Oversold(ctx context.Context, tx *sql.Tx, o orders.Order, also money.Quantity) (string, error) {
	if o.Side != signals.SideSell || o.Protective() {
		return "", nil
	}
	books, err := holdings.CurrentBooks(ctx, tx)
	if err != nil && !errors.Is(err, holdings.ErrNone) {
		return "", err
	}
	own, _ := books.Find(o.Strategy, o.Symbol)
	selling, err := orders.SellsUnder(ctx, tx, o.Strategy, o.Symbol, o.Date, o.ID)
	if err != nil {
		return "", err
	}
	selling = selling.Add(also)
	if selling.Add(o.Quantity).Cmp(own.Quantity) <= 0 {
		return "", nil
	}
	return fmt.Sprintf("%s holds %s shares of %s, and %s are already in approved sells for %s, so this sell of %s would sell more than it holds.",
		o.Strategy, own.Quantity, o.Symbol, selling, o.Date.Format("Mon 2 Jan"), o.Quantity), nil
}
