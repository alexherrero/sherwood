package paper

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/alexherrero/sherwood/internal/clock"
	"github.com/alexherrero/sherwood/internal/coins"
	"github.com/alexherrero/sherwood/internal/fill"
	"github.com/alexherrero/sherwood/internal/holdings"
	"github.com/alexherrero/sherwood/internal/money"
	"github.com/alexherrero/sherwood/internal/orders"
)

// SettleRun works strategy's buys and sells sent at a run before at
// against the run at at: each fills, or not, against that run's checked
// price for its stock, by the rules Settle uses on a day's bar with the
// price as the open, high and low (fill.At). A limit buy fills at the run
// price at or below its limit; a limit sell at the run price at or above its
// limit. What does not fill expires: an order sent at a run is good only
// until the strategy's next run. Resting stops are left to Settle. The
// holdings and cash after the fills are written as one snapshot stamped at
// the run, or as write says when a newer one is recorded. Settling a run twice changes nothing the second time.
func (b *Broker) SettleRun(ctx context.Context, strategy string, at time.Time, runPrices map[string]money.Price) (*Settlement, error) {
	date := clock.MustHours(clock.Stocks).TradingDateOf(at)
	res := &Settlement{Date: date}
	now := b.clock.Now()
	err := orders.Update(ctx, b.store, func(tx *sql.Tx) error {
		*res = Settlement{Date: date}
		open, err := openOrders(ctx, tx, func(o orders.Order) bool {
			return o.Scheduled() && o.Strategy == strategy && o.Type != orders.Stop && o.SendAt.Before(at) &&
				b.works(o.Strategy)
		})
		if err != nil {
			return err
		}
		book, err := holdings.ReadBook(ctx, tx)
		if err != nil {
			return err
		}
		filled := map[int64]bool{}
		for _, o := range open {
			p, ok := runPrices[o.Symbol]
			if !ok {
				res.Skipped = append(res.Skipped, Worked{o, "no checked price for " + o.Symbol + " at the run"})
				continue
			}
			done, err := filledSoFar(ctx, tx, o.ID)
			if err != nil {
				return err
			}
			left, err := o.Quantity.Sub(done)
			if err != nil || left.IsZero() {
				return fmt.Errorf("%w: order %d is open with nothing left to fill", ErrSettle, o.ID)
			}
			n := len(res.Fills)
			// A coin's fill is dated by the run's own calendar date: a coin
			// trades every day and has no night session.
			on := date
			if coins.IsSymbol(o.Symbol) {
				on = clock.MustHours(clock.Crypto).TradingDateOf(at)
			}
			if err := b.apply(ctx, tx, o, left, fill.At(p), on, book, res, now); err != nil {
				return err
			}
			filled[o.ID] = len(res.Fills) > n
		}
		for _, o := range open {
			if filled[o.ID] {
				continue
			}
			when := now
			if when.Before(o.Updated) {
				when = o.Updated
			}
			o, err := orders.Move(ctx, tx, o.ID, orders.Change{To: orders.Expired, Actor: orders.Broker, At: when,
				Reason: "An order sent at a run that did not fill by the next run, at " +
					at.In(clock.Eastern).Format("2006-01-02 15:04") + " ET."})
			if err != nil {
				return err
			}
			res.Expired = append(res.Expired, o)
		}
		if len(res.Fills) == 0 {
			return nil
		}
		stamp := at
		if now.Before(stamp) {
			stamp = now
		}
		return write(ctx, tx, book, stamp, res)
	})
	if err != nil {
		return nil, err
	}
	return res, nil
}
