package execution

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/alexherrero/sherwood/internal/config"
	"github.com/alexherrero/sherwood/internal/limits"
	"github.com/alexherrero/sherwood/internal/orders"
	"github.com/alexherrero/sherwood/internal/store"
)

// DeclineOutdated declines the orders not yet sent that were made for other
// trading than this start's, and returns them. That is every one when the mode
// is not the mode last recorded, every one older than the recorded mode, and in
// live mode those of each strategy whose paper_only setting has changed. An
// order carries no mode, and a send goes to the broker of the day it runs, so
// without this an order you approved on paper would go out with real money.
//
// Call it when sherwood starts, the only time either can change, and before
// limits.RecordMode: a start that fails in between then declines them next
// time. A decline here is not yours, so it can't be taken back.
//
// Protective sells stay, because declining them would protect less and keep
// nothing back. The send places a stop for every holding its stop rules give
// one to, whether or not an order waits, and uses a waiting one only when it is
// for exactly the shares sherwood's book holds. Declined, it would still hold
// the book's one stop key for the session, and the holding would go without.
// Whether the book's shares are at the broker is for the import and
// reconciliation to settle, not for this. A coin's protective sell always goes
// to the paper broker, since crypto is never live.
func DeclineOutdated(ctx context.Context, st *store.Store, s *config.Strategy, mode config.Mode, at time.Time) ([]orders.Order, error) {
	var out []orders.Order
	err := orders.Update(ctx, st, func(tx *sql.Tx) error {
		out = nil
		was, since, known, err := limits.RecordedMode(ctx, tx)
		if err != nil {
			return err
		}
		before, recorded, err := limits.RecordedPaperOnly(ctx, tx)
		if err != nil {
			return err
		}
		now := map[string]bool{}
		for _, def := range s.Strategies {
			now[def.Name] = def.PaperOnly
		}
		// outdated says why o was made for other trading, or "".
		outdated := func(o orders.Order) string {
			switch {
			case !known:
				return "The trading mode it was made in was not recorded, and is now " + string(mode) + "."
			case was != mode:
				return fmt.Sprintf("The trading mode changed from %s to %s after it was made.", was, mode)
			case o.Created.Before(since):
				// An earlier version made the change and left the order.
				return "The trading mode changed to " + string(mode) + " after it was made."
			case mode != config.ModeLive:
				return "" // in paper mode every strategy is on paper
			case recorded && before[o.Strategy] != now[o.Strategy]:
				return "Whether " + o.Strategy + " trades on paper only changed after it was made."
			case !recorded && o.StrategyHash != s.Hash:
				return "The strategy file changed after it was made, and whether " + o.Strategy + " traded on paper only was not recorded."
			}
			return ""
		}
		waiting, err := orders.InState(ctx, tx, orders.Proposed, orders.AwaitingApproval, orders.Approved)
		if err != nil {
			return err
		}
		for _, o := range waiting {
			why := outdated(o)
			if why == "" || o.Protective() {
				continue
			}
			when := at
			if when.Before(o.Updated) {
				when = o.Updated // a clock stepped back never keeps an order
			}
			moved, err := orders.Move(ctx, tx, o.ID, orders.Change{To: orders.Declined, Actor: orders.ModeChange,
				Reason: why, At: when})
			if err != nil {
				return err
			}
			out = append(out, moved)
		}
		return limits.RecordPaperOnly(ctx, tx, s, at)
	})
	if err != nil {
		return nil, fmt.Errorf("execution: declining the orders made for other trading: %w", err)
	}
	return out, nil
}
