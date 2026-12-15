package execution

import (
	"context"
	"database/sql"
	"fmt"
	"strings"

	"github.com/alexherrero/sherwood/internal/halt"
)

// The 15-minute check. In live mode the scheduler runs CheckOpenOrders every
// 15 minutes inside market hours (an interval job, scheduler.Job.Every),
// through the executor's adapter: it compares the broker's open orders with
// sherwood's, using reconciliation's comparison, and halts on a difference.
// There is no account-wide daily loss check: the account holds stocks no
// strategy owns, so each strategy's daily loss is measured against its own
// book by the risk check.
//
// A failed broker call halts trading as a broker error, once for as long as
// that halt is active (halt.Switch.ThrowOnce): an expired broker session
// fails every check until you log in again, and gives one halt and one push,
// not one every 15 minutes.

// CheckOpenOrders is the 15-minute open-order check. It lists the broker's
// open orders, then settles by one Lookup each, exactly as reconciliation
// does, every order whose answer sherwood never recorded and every order
// sherwood has open that the broker no longer lists (most often one that has
// filled since the last check), and then compares the open orders with
// reconciliation's comparison. Holdings and cash are left to the full
// reconciliation at 09:00 and after the close.
//
// Any difference throws halt.Reconciliation with every difference in the
// evidence. A failed listing halts as a broker error (once while that halt
// is active); a failed lookup halts as reconciliation's does. Either way the
// error wraps ErrHalted. Nothing is ever placed or cancelled.
func (e *Executor) CheckOpenOrders(ctx context.Context) (*Reconciled, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	res := &Reconciled{}
	open, err := e.settleListed(ctx, res, "the 15-minute check")
	if err != nil {
		return res, err
	}

	tx, err := e.store.Reader().BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return res, fmt.Errorf("execution: %w", err)
	}
	diffs, err := compareOpen(ctx, tx, open, e.onPaper)
	_ = tx.Rollback()
	if err != nil {
		return res, err
	}
	res.Differences = append(res.Differences, diffs...)
	if len(res.Differences) == 0 {
		e.log.Info("open orders agree with the broker", "reason",
			fmt.Sprintf("%d open at the broker; %d orders settled by lookup", len(open), len(res.Settled)))
		return res, nil
	}
	evidence := "The 15-minute check found these differences with the broker's open orders: " + strings.Join(res.Differences, " ")
	e.log.Error("open orders differ from the broker's: trading halts for review", "halt_cause", string(halt.Reconciliation),
		"reason", fmt.Sprintf("%d differences", len(res.Differences)))
	if _, _, err := e.sw.Throw(ctx, halt.Reconciliation, evidence); err != nil {
		return res, err
	}
	return res, nil
}
