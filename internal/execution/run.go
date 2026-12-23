package execution

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/alexherrero/sherwood/internal/clock"
	"github.com/alexherrero/sherwood/internal/halt"
	"github.com/alexherrero/sherwood/internal/money"
	"github.com/alexherrero/sherwood/internal/orders"
	"github.com/alexherrero/sherwood/internal/signals"
	"github.com/alexherrero/sherwood/internal/store"
)

// SendRun works strategy's approved orders whose send run is at, and while
// automatic orders are on those you have not declined: the orders made at its previous run, and any protective stop due by then. It
// restops only that strategy's books. Each order passes the risk check at
// the moment it is sent, against prices, the run's checked prices; its
// market-open rule reads the market hours table, so a buy or sell outside
// the regular session goes as an extended-hours limit order and a resting
// stop may go at any hour. It returns an error wrapping ErrHalted when a
// broker call halted trading; the Result says what was done before that.
func (e *Executor) SendRun(ctx context.Context, strategy string, at time.Time, prices map[string]money.Price) (*Result, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	market := clock.Stocks
	for _, def := range e.strategy.Strategies {
		if def.Name == strategy {
			market = def.Market()
		}
	}
	session := clock.MustHours(market).TradingDateOf(at)
	if market != clock.Crypto {
		if _, err := e.calendar.Session(session); err != nil {
			return nil, fmt.Errorf("execution: %w", err)
		}
	}
	run := at
	r, err := e.load(ctx, session, sendScope{
		label:    fmt.Sprintf("%s's run at %s ET", strategy, at.In(clock.Eastern).Format("15:04")),
		strategy: strategy, run: &run, prices: prices, market: market,
		takes: func(o orders.Order) bool {
			if !o.Scheduled() || o.Strategy != strategy {
				return false
			}
			return o.SendAt.Equal(at) || (o.Type == orders.Stop && o.SendAt.Before(at))
		},
	})
	if err != nil {
		return nil, err
	}
	res := &Result{Session: session}
	r.res = res
	if err := r.work(ctx); err != nil {
		return res, err
	}
	return res, nil
}

// CancelLeftovers calls off, at the broker, every buy or sell of strategy
// sent at a run before at that is still open: an order sent at a run is
// good only until the strategy's next run. Resting stops stay. Each cancel
// is one broker call; a failed one halts, as Send's do.
func (e *Executor) CancelLeftovers(ctx context.Context, strategy string, at time.Time) ([]orders.Order, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	open, err := orders.InState(ctx, e.store.Reader(), orders.Accepted, orders.PartiallyFilled)
	if err != nil {
		return nil, fmt.Errorf("execution: %w", err)
	}
	var called []orders.Order
	for _, o := range open {
		if !o.Scheduled() || o.Strategy != strategy || o.Type == orders.Stop || !o.SendAt.Before(at) {
			continue
		}
		why := fmt.Sprintf("It was good until the run after the one it went out at; that run came at %s ET.",
			at.In(clock.Eastern).Format("2006-01-02 15:04"))
		out, err := e.cancel(ctx, o, orders.Broker, why)
		if err != nil {
			return called, err
		}
		called = append(called, out)
	}
	return called, nil
}

// CallOffSells calls off strategy's sells of symbols that are to go out at its
// run at: an approved one is cancelled and one still waiting is declined,
// because a stop rule sells the whole holding of each at that same run, and
// sending both would sell the same coins twice. Protective sells are left
// alone. Nothing has gone to the broker yet, so no broker call is made. It
// returns the orders it called off.
func CallOffSells(ctx context.Context, st *store.Store, sw *halt.Switch, c clock.Clock, log *slog.Logger,
	strategy string, at time.Time, symbols []string) ([]orders.Order, error) {
	now := c.Now()
	var called []orders.Order
	err := orders.Update(ctx, st, func(tx *sql.Tx) error {
		called = called[:0]
		due, err := orders.InState(ctx, tx, orders.Approved, orders.AwaitingApproval)
		if err != nil {
			return err
		}
		for _, o := range due {
			if !o.Scheduled() || o.Strategy != strategy || !o.SendAt.Equal(at) || o.Side != signals.SideSell ||
				o.Protective() || !slices.Contains(symbols, o.Symbol) {
				continue
			}
			when := now
			if when.Before(o.Updated) {
				when = o.Updated
			}
			to := orders.Cancelled
			if o.State == orders.AwaitingApproval {
				to = orders.Declined
			}
			o, err = orders.Move(ctx, tx, o.ID, orders.Change{To: to, Actor: orders.Execution, At: when,
				Reason: "It was not sent: at the run at " + at.In(clock.Eastern).Format("2006-01-02 15:04") +
					" ET the price was at or below the stop, so a protective sell of the whole holding goes instead."})
			if err != nil {
				return err
			}
			called = append(called, o)
		}
		return nil
	})
	if err = sw.OrderError(ctx, err); err != nil {
		return nil, err
	}
	for _, o := range called {
		log.Info("sell called off for a protective sell", "strategy", o.Strategy, "symbol", o.Symbol, "signal", string(o.Kind),
			"order_key", o.Key, "trading_date", o.Date.Format(clock.DateLayout), "state", string(o.State))
	}
	return called, nil
}

// ExpireUnsentRun moves each approved buy or sell of strategy whose send
// run came before at to expired: it was approved but never sent, because
// the switch was on or the run did not happen. A protective stop is left to
// the next run's send. It returns the orders it expired.
func ExpireUnsentRun(ctx context.Context, st *store.Store, sw *halt.Switch, c clock.Clock, log *slog.Logger,
	strategy string, at time.Time) ([]orders.Order, error) {
	now := c.Now()
	var expired []orders.Order
	err := orders.Update(ctx, st, func(tx *sql.Tx) error {
		expired = expired[:0]
		approved, err := orders.InState(ctx, tx, orders.Approved)
		if err != nil {
			return err
		}
		for _, o := range approved {
			if !o.Scheduled() || o.Strategy != strategy || o.Type == orders.Stop || !o.SendAt.Before(at) {
				continue
			}
			when := now
			if when.Before(o.Updated) {
				when = o.Updated
			}
			o, err = orders.Move(ctx, tx, o.ID, orders.Change{To: orders.Expired, Actor: orders.Expiry, At: when,
				Reason: "It was approved but not sent at its run, " + o.SendAt.In(clock.Eastern).Format("2006-01-02 15:04") + " ET."})
			if err != nil {
				return err
			}
			expired = append(expired, o)
		}
		return nil
	})
	if err = sw.OrderError(ctx, err); err != nil {
		return nil, err
	}
	for _, o := range expired {
		log.Info("order expired unsent", "strategy", o.Strategy, "symbol", o.Symbol, "signal", string(o.Kind),
			"order_key", o.Key, "trading_date", o.Date.Format(clock.DateLayout), "from_state", string(orders.Approved),
			"state", string(o.State))
	}
	return expired, nil
}
