package execution

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/alexherrero/sherwood/internal/broker"
	"github.com/alexherrero/sherwood/internal/dividends"
	"github.com/alexherrero/sherwood/internal/store"
)

// dividendSource is a broker whose dividends reconciliation records, with
// the books its payments are split between.
type dividendSource struct {
	lister broker.DividendLister
	// among limits the books, as dividends.Payment.Among; nil is all.
	among func(string) bool
	// paper is true for the paper broker, whose payments are on paper.
	paper bool
	what  string
}

// dividendSources lists the brokers to read dividends from: the adapter,
// when it can list them, and in live mode the paper broker for the
// paper_only strategies.
func (e *Executor) dividendSources() []dividendSource {
	split := e.paper != nil && len(e.paperOnly) > 0
	var out []dividendSource
	if l, ok := e.adapter.(broker.DividendLister); ok {
		src := dividendSource{lister: l, paper: !e.live, what: "broker"}
		if split {
			src.among = func(s string) bool { return !e.paperOnly[s] }
		}
		out = append(out, src)
	}
	if split {
		if l, ok := e.paper.(broker.DividendLister); ok {
			out = append(out, dividendSource{lister: l, paper: true, what: "paper broker",
				among: func(s string) bool { return e.paperOnly[s] }})
		}
	}
	return out
}

// recordDividends records in the books, before the cash is compared, each
// dividend paid into the account that is not yet recorded (package
// dividends). A live broker's dividend counts when it was paid after the
// account was last read from the broker (the newest imported or reconciled
// cash reading), since that reading's cash already holds the ones before;
// a paper dividend counts from the first holdings sherwood recorded. A
// pending or voided dividend waits or is left out. A reinvested dividend,
// or one that cannot be recorded as given, is a difference, which halts
// trading.
func (e *Executor) recordDividends(ctx context.Context, res *Reconciled) error {
	srcs := e.dividendSources()
	if len(srcs) == 0 {
		return nil
	}
	read, err := readSince(ctx, e.store.Reader())
	if err != nil {
		return err
	}
	type due struct {
		p   dividends.Payment
		src dividendSource
	}
	var todo []due
	for _, src := range srcs {
		since := read.lastRead
		if src.paper {
			since = read.firstHeld
		}
		divs, err := call(ctx, e.timeout, func(ctx context.Context) ([]broker.Dividend, error) {
			return src.lister.Dividends(ctx, since)
		})
		if err != nil {
			return e.brokerFailed(ctx, "Reading the "+src.what+"'s dividends for reconciliation failed: "+err.Error(), err)
		}
		for _, d := range divs {
			if d.PaidAt.IsZero() || !d.PaidAt.After(since) {
				continue
			}
			switch d.State {
			case broker.DividendPaid:
				todo = append(todo, due{dividends.Payment{BrokerID: d.ID, Symbol: d.Symbol, Amount: d.Amount, Shares: d.Shares,
					RecordDate: d.RecordDate, PaidAt: d.PaidAt, Among: src.among}, src})
			case broker.DividendReinvested:
				res.Differences = append(res.Differences, fmt.Sprintf(
					"%s: a dividend of $%s paid %s was reinvested in shares, which sherwood does not support; turn off dividend reinvestment at the broker.",
					d.Symbol, d.Amount, store.FormatDate(d.PaidAt.UTC())))
			}
		}
	}
	if len(todo) == 0 {
		return nil
	}
	tx, err := e.store.Writer().BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("execution: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	at := e.clock.Now()
	var done []dividends.Payment
	for _, t := range todo {
		r, err := dividends.Record(ctx, tx, t.p, at)
		if errors.Is(err, dividends.ErrPayment) {
			res.Differences = append(res.Differences, fmt.Sprintf("%s: the %s's dividend %s cannot be recorded: %v.",
				t.p.Symbol, t.src.what, t.p.BrokerID, err))
			continue
		}
		if err != nil {
			return err
		}
		if !r.Done {
			continue
		}
		done = append(done, t.p)
		reason := fmt.Sprintf("$%s on %s shares, split between the books by the shares each held", t.p.Amount, t.p.Shares)
		if r.UnassignedBecause != "" {
			reason = fmt.Sprintf("$%s, all to the unassigned book: %s", t.p.Amount, r.UnassignedBecause)
		}
		e.log.Info("dividend recorded", "symbol", t.p.Symbol, "reason", reason)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("execution: %w", err)
	}
	res.Dividends = append(res.Dividends, done...)
	return nil
}

// readTimes is when the account was last read from the broker, and when sherwood
// first recorded holdings; each is zero when there was none.
type readTimes struct{ lastRead, firstHeld time.Time }

func readSince(ctx context.Context, q *sql.DB) (readTimes, error) {
	var last, first sql.NullString
	if err := q.QueryRowContext(ctx,
		`SELECT (SELECT max(as_of) FROM cash_snapshots WHERE source IN ('import', 'reconcile')),
		        (SELECT min(as_of) FROM holding_snapshots)`).Scan(&last, &first); err != nil {
		return readTimes{}, fmt.Errorf("execution: %w", err)
	}
	var out readTimes
	for _, f := range []struct {
		s  sql.NullString
		to *time.Time
	}{{last, &out.lastRead}, {first, &out.firstHeld}} {
		if !f.s.Valid {
			continue
		}
		t, err := store.ParseTime(f.s.String)
		if err != nil {
			return readTimes{}, fmt.Errorf("execution: %w", err)
		}
		*f.to = t
	}
	return out, nil
}
