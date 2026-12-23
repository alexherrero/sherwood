package proposal

import (
	"context"
	"database/sql"
	"time"

	"github.com/alexherrero/sherwood/internal/clock"
	"github.com/alexherrero/sherwood/internal/orders"
)

// Expire declines every buy and ordinary sell still waiting for approval, or
// never checked, whose trading day is through or earlier: an approval lasts
// only until the end of the day it was made for. It returns how many it
// declined. Run it after the session has closed; running it again declines
// nothing more.
//
// Protective sells are left alone: they never wait for approval. So are
// approved orders, which the execution layer sends or expires, and orders
// sent at a scheduled run, which ExpireRun declines.
func (p *Proposer) Expire(ctx context.Context, through time.Time) (int, error) {
	last := clock.DateOf(through)
	return p.expire(ctx, func(o orders.Order) bool { return !o.Scheduled() && !o.Date.After(last) },
		func(o orders.Order) string {
			return "It was still waiting at the end of its trading day, " + o.Date.Format(clock.DateLayout) + "."
		})
}

// ExpireRun declines every order of strategy made at a scheduled run that
// is still waiting for approval, or never checked, when its send run at or
// before at has come: an approval lasts only until the run it goes out at.
func (p *Proposer) ExpireRun(ctx context.Context, strategy string, at time.Time) (int, error) {
	return p.expire(ctx, func(o orders.Order) bool {
		return o.Scheduled() && o.Strategy == strategy && !o.SendAt.After(at)
	}, func(o orders.Order) string {
		return "It was still waiting after the run it was to go out at, " +
			o.SendAt.In(clock.Eastern).Format("2006-01-02 15:04") + " ET."
	})
}

func (p *Proposer) expire(ctx context.Context, due func(orders.Order) bool, why func(orders.Order) string) (int, error) {
	now := p.cfg.Clock.Now()
	type expired struct {
		order orders.Order
		from  orders.State
	}
	var declined []expired
	err := orders.Update(ctx, p.cfg.Store, func(tx *sql.Tx) error {
		declined = declined[:0]
		waiting, err := orders.InState(ctx, tx, orders.Proposed, orders.AwaitingApproval)
		if err != nil {
			return err
		}
		for _, o := range waiting {
			if o.Protective() || !due(o) {
				continue
			}
			at := now
			if at.Before(o.Updated) {
				at = o.Updated // a clock stepped back never refuses the move
			}
			from := o.State
			o, err = orders.Move(ctx, tx, o.ID, orders.Change{To: orders.Declined, Actor: orders.Expiry,
				Reason: why(o), At: at})
			if err != nil {
				return err
			}
			declined = append(declined, expired{o, from})
		}
		return nil
	})
	if err = p.cfg.Switch.OrderError(ctx, err); err != nil {
		return 0, err
	}
	for _, e := range declined {
		o := e.order
		p.cfg.Logger.Info("order expired unapproved", "strategy", o.Strategy, "symbol", o.Symbol,
			"signal", string(o.Kind), "order_key", o.Key, "trading_date", o.Date.Format(clock.DateLayout),
			"from_state", string(e.from), "state", string(o.State))
	}
	return len(declined), nil
}
