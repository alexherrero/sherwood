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
// healthy, the send is more than automaticGrace late, or the setting cannot
// be read: those orders keep waiting, and expire with their session or run.

// automaticGrace is how long after its time a send still takes orders that
// you did not approve. After a longer outage you may not have been able to
// decline them.
const automaticGrace = 15 * time.Minute

// automaticReason is the reason recorded when the standing approval approves
// an order.
const automaticReason = "You had not declined it when its send came, so it was approved automatically."

// sendDue is when the send was due: its run's time, or 09:35 ET.
func (r *run) sendDue() time.Time {
	if r.scope.run != nil {
		return *r.scope.run
	}
	d := clock.DateOf(r.session)
	return time.Date(d.Year(), d.Month(), d.Day(), 9, 35, 0, 0, clock.Eastern)
}

// hold notes an order the stop switch kept back.
func (r *run) hold(o orders.Order) {
	if o.State == orders.AwaitingApproval {
		r.res.Waiting = append(r.res.Waiting, o)
		return
	}
	r.res.Held = append(r.res.Held, o)
}

// claim reads o again just before it is sent and reports whether it may go.
// An approved order may, unless you have declined it since the send began. An
// order still waiting is approved here when the standing approval covers it.
// An ordinary sell taken this way is refused when the strategy's sells would
// come to more than its book holds: your tap checks that for an approved one.
func (r *run) claim(ctx context.Context, o orders.Order) (orders.Order, bool, error) {
	mode := config.ModePaper
	if r.e.live {
		mode = config.ModeLive
	}
	var out orders.Order
	var ok, automatic bool
	var why, oversold string
	now := r.e.clock.Now()
	err := orders.Update(ctx, r.e.store, func(tx *sql.Tx) error {
		ok, automatic, why, oversold = false, false, "", ""
		cur, err := orders.Get(ctx, tx, o.ID)
		if err != nil {
			return err
		}
		out = cur
		switch cur.State {
		case orders.Approved:
			ok = true
			return nil
		case orders.AwaitingApproval:
		default:
			return nil // decided since the send began
		}
		auto, err := limits.ReadAutomatic(ctx, tx)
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
		case !auto.For(r.e.strategy, mode, cur.Strategy):
			return nil
		case st.On():
			why = "the stop switch is on"
			return nil
		case !r.snap.BrokerHealthy:
			why = "the broker is not healthy"
			return nil
		case now.After(r.sendDue().Add(automaticGrace)):
			why = "the send is more than " + automaticGrace.String() + " late"
			return nil
		}
		if oversold, err = Oversold(ctx, tx, cur, money.Quantity{}); err != nil {
			return err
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
		return orders.Order{}, false, fmt.Errorf("execution: %w", err)
	}
	if out.State == orders.AwaitingApproval {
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
		return out, false, r.block(ctx, out, risk.Verdict{Results: []risk.Result{{Check: risk.CheckSharesHeld, Detail: oversold}}})
	}
	return out, ok, nil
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
