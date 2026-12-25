package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/alexherrero/sherwood/internal/broker"
	"github.com/alexherrero/sherwood/internal/broker/paper"
	"github.com/alexherrero/sherwood/internal/clock"
	"github.com/alexherrero/sherwood/internal/coins"
	"github.com/alexherrero/sherwood/internal/config"
	"github.com/alexherrero/sherwood/internal/execution"
	"github.com/alexherrero/sherwood/internal/halt"
	"github.com/alexherrero/sherwood/internal/holdings"
	"github.com/alexherrero/sherwood/internal/limits"
	"github.com/alexherrero/sherwood/internal/money"
	"github.com/alexherrero/sherwood/internal/prices"
	"github.com/alexherrero/sherwood/internal/risk"
	"github.com/alexherrero/sherwood/internal/scheduler"
	"github.com/alexherrero/sherwood/internal/store"
)

// sendJob is the 09:35 ET job that sends the session's approved orders, with
// those you have not declined while automatic orders are on, and keeps the
// resting stops, and reconcileJob the 09:00 ET reconciliation with the
// broker. Never rename either once it has run: job_runs keys on the name.
const (
	sendJob      = "send-orders"
	reconcileJob = "reconcile"
)

// The 15-minute check, an interval job inside market hours, and its alert
// group. Never rename them once they have run. The daily-loss-check job,
// retired when each strategy's daily loss moved to its own book, keeps its
// old runs in job_runs; never reuse its name.
const (
	openOrdersCheckJob = "open-orders-check"
	checksAlertGroup   = "intraday-checks"
	checkEvery         = 15 * time.Minute
)

// liveCallTimeout bounds each broker call the executor makes in live mode.
// It is above the Robinhood adapter's own limits (60s for the order calls,
// 120s for holdings), which then decide, so the executor's deadline never
// cuts a broker call short.
const liveCallTimeout = 150 * time.Second

// liveAdapter is the live broker adapter: one that also reports its health.
type liveAdapter interface {
	broker.Adapter
	broker.Health
	// Reconciliation records the dividends it lists, so a dividend paid in
	// cash is not a cash difference.
	broker.DividendLister
}

// newLiveAdapter builds the live broker adapter. registerTrading calls it only
// when the live-mode gate is open; it is nil in paper mode.
type newLiveAdapter func() (liveAdapter, error)

// trading is what registerTrading built.
type trading struct {
	// paper settles the day's paper fills after the close; nil in live mode.
	paper *paper.Broker
	// exec sends, cancels and reconciles through the broker adapter; nil in
	// live mode while the gate is shut.
	exec *execution.Executor
	// live is true when the live adapter was built: live trading is on.
	live bool
	// healthy is the broker adapter's health, for every risk check that
	// reads it. It is always true when no live adapter is built.
	healthy func(context.Context) bool
}

// registerTrading builds the broker adapter and the execution layer, and
// registers the 09:00 reconciliation and the 09:35 send job.
//
// In paper mode the adapter is the paper broker. In live mode it is the live
// adapter newLive builds, and the 15-minute checks are registered too, but
// only when the live-mode gate is open (limits.ReadGate): the settings file
// names live mode, you have confirmed live mode in the app, the paper
// record is at least min_paper_weeks long, and no paper deposit is newer than
// the newest broker reading. Until all four hold, it builds no
// adapter, registers no job that reaches the broker, logs why, and returns
// nothing: no order is sent.
//
// divSource names the primary price source, whose stored dividend records
// the paper broker pays from; "" when there is none.
func registerTrading(ctx context.Context, e env, sched *scheduler.Scheduler, mode config.Mode, strategy *config.Strategy,
	db *store.Store, halts *halt.Switch, logger *slog.Logger, newLive newLiveAdapter, divSource string) (trading, error) {
	cal := clock.NYSE()
	tr := trading{healthy: paperBrokerHealthy}
	var adapter broker.Adapter
	timeout := time.Duration(0) // the execution layer's default
	fees := map[string]coins.FeeModel{}
	paperOnly := map[string]bool{}
	for _, def := range strategy.Strategies {
		if def.HoldsCrypto() {
			fees[def.Name] = def.CryptoFees
		}
		if def.PaperOnly {
			paperOnly[def.Name] = true
		}
	}
	newPaper := func(only func(string) bool) (*paper.Broker, error) {
		return paper.New(paper.Config{Store: db, Clock: e.clock, Calendar: cal,
			Policy: money.PolicyFor(strategy.Limits.FractionalShares), CryptoFees: fees, Only: only, DividendSource: divSource})
	}
	if mode == config.ModePaper {
		pb, err := newPaper(nil)
		if err != nil {
			return trading{}, err
		}
		tr.paper, adapter = pb, pb
	} else {
		// Crypto trades on paper only: the live adapter's crypto calls are
		// tested against fakes alone, never the broker.
		for _, def := range strategy.Strategies {
			if def.HoldsCrypto() && !def.PaperOnly {
				return trading{}, fmt.Errorf("live mode: strategy %q holds crypto, so it must set paper_only: true; crypto is traded on paper only", def.Name)
			}
		}
		if len(paperOnly) > 0 {
			// The paper_only strategies stay on the paper broker, which
			// settles only their orders.
			pb, err := newPaper(func(name string) bool { return paperOnly[name] })
			if err != nil {
				return trading{}, err
			}
			tr.paper = pb
		}
		g, err := limits.ReadGate(ctx, db.Reader(), strategy, mode, e.clock.Now())
		if err != nil {
			return trading{}, err
		}
		if !g.Open() {
			logger.Warn("orders are not sent", "mode", string(mode),
				"reason", "live trading is off until all four hold: "+strings.Join(g.Reasons(), " "))
			return tr, nil
		}
		if newLive == nil {
			return trading{}, errors.New("live mode: no way to build the broker adapter")
		}
		la, err := newLive()
		if err != nil {
			return trading{}, fmt.Errorf("building the live broker adapter: %w", err)
		}
		logger.Warn("live trading is on", "mode", string(mode),
			"reason", "the settings file names live mode, live mode is confirmed in the app and the paper record is long enough; approved orders are sent to the broker")
		adapter, timeout = la, liveCallTimeout
		tr.live = true
		tr.healthy = func(context.Context) bool { return la.Healthy() }
	}
	cfg := execution.Config{Store: db, Clock: e.clock, Calendar: cal, Adapter: adapter,
		Checker: risk.Standard{}, Switch: halts, Strategy: strategy, Logger: logger, CallTimeout: timeout, Live: tr.live}
	if tr.live && tr.paper != nil {
		cfg.Paper = tr.paper
	}
	ex, err := execution.New(cfg)
	if err != nil {
		return trading{}, err
	}
	tr.exec = ex
	err = sched.Register(scheduler.Job{
		Name:   reconcileJob,
		Hour:   9,
		Minute: 0,
		// One alert a date, should retries ever be added.
		AlertGroup: reconcileJob,
		Run: func(ctx context.Context, r scheduler.Run) error {
			if r.CatchUp {
				return scheduler.Skip("this morning has passed; the next reconciliation compares the records as they are then")
			}
			return reconcile(ctx, ex)
		},
	})
	if err != nil {
		return trading{}, err
	}
	err = sched.Register(scheduler.Job{
		Name:   sendJob,
		Hour:   9,
		Minute: 35,
		Run: func(ctx context.Context, r scheduler.Run) error {
			return send(ctx, ex, logger.With("job", r.Job, "trading_date", r.Date()), r)
		},
	})
	if err != nil {
		return trading{}, err
	}
	if tr.live {
		if err := registerChecks(sched, ex); err != nil {
			return trading{}, err
		}
	}
	return tr, nil
}

// registerChecks registers the 15-minute check through ex: the broker's
// open orders against sherwood's. It runs every 15 minutes inside market
// hours on trading days, never makes up a missed slot, and has one failure
// alert a date. It halts trading itself on a difference; a run fails when a
// broker call failed (which halted trading too). There is no account-wide
// daily loss check: each strategy's daily loss is measured against its own
// book by the risk check.
//
// Live mode registers it once its adapter is built, behind the live-mode
// gate; paper mode does not, because the paper broker's open orders are
// sherwood's own records.
func registerChecks(sched *scheduler.Scheduler, ex *execution.Executor) error {
	return sched.Register(scheduler.Job{
		Name:       openOrdersCheckJob,
		Every:      checkEvery,
		AlertGroup: checksAlertGroup,
		Run: func(ctx context.Context, _ scheduler.Run) error {
			_, err := ex.CheckOpenOrders(ctx)
			return err
		},
	})
}

// reconcile runs one reconciliation. A difference halts trading and is not
// an error; a broker call that failed halted trading too, and fails the run.
func reconcile(ctx context.Context, ex *execution.Executor) error {
	_, err := ex.Reconcile(ctx)
	return err
}

// send is one 09:35 run. A run for a session that has passed, or made once
// the market has shut, sends nothing: a send never goes into the wrong
// session, and the session's approvals expire with it.
func send(ctx context.Context, ex *execution.Executor, log *slog.Logger, r scheduler.Run) error {
	if r.CatchUp {
		return scheduler.Skip("this session has passed, so nothing was sent")
	}
	res, err := ex.Send(ctx, r.TradingDate)
	if errors.Is(err, execution.ErrNotOpen) {
		return scheduler.Skip("the market is not open now, so nothing was sent")
	}
	if res != nil {
		log.Info("orders sent", "reason", sentWords(res))
	}
	return err
}

// sentWords counts what a send did, for the log.
func sentWords(res *execution.Result) string {
	return fmt.Sprintf("%d sent, %d of the session's approved automatically, %d blocked by the risk check, %d held by the stop switch, %d left waiting, %d stops called off",
		len(res.Sent), res.Automatic, len(res.Blocked), len(res.Held), len(res.Waiting), len(res.Called))
}

// settle works the date's open paper orders against its checked bars, once
// the after-close attempt has them, and hands the holdings and cash after the
// fills to the rest of the attempt. It does nothing in live mode. A failed
// settlement halts trading, because the records can no longer be trusted.
func (a *afterClose) settle(ctx context.Context, log *slog.Logger, r scheduler.Run, in *afterCloseInputs) error {
	if a.paper == nil {
		return nil
	}
	bars, err := prices.UsableBars(ctx, a.store.Reader(), r.TradingDate)
	if err != nil {
		return err
	}
	res, err := a.paper.Settle(ctx, r.TradingDate, bars)
	if err != nil {
		_, _, herr := a.halts.Throw(ctx, halt.Reconciliation,
			fmt.Sprintf("Settling the paper fills for %s failed: %v", r.Date(), err))
		return errors.Join(err, herr)
	}
	for _, f := range res.Fills {
		log.Info("paper order filled", "order_key", f.Order.Key, "symbol", f.Order.Symbol,
			"side", string(f.Order.Side), "quantity", f.Fill.Quantity, "price", f.Fill.Price,
			"state", string(f.Order.State), "reason", f.Fill.Reason)
	}
	for _, w := range res.Unfilled {
		log.Info("paper order not filled", "order_key", w.Order.Key, "symbol", w.Order.Symbol, "reason", w.Reason)
	}
	for _, o := range res.Expired {
		log.Info("paper order expired unfilled", "order_key", o.Key, "symbol", o.Symbol, "state", string(o.State))
	}
	for _, w := range res.Skipped {
		log.Warn("paper order not worked", "order_key", w.Order.Key, "symbol", w.Order.Symbol, "reason", w.Reason)
	}
	if res.Holdings != nil {
		return in.hold(ctx, a.store.Reader(), *res.Holdings, *res.Cash)
	}
	return a.settledBefore(ctx, r, in)
}

// hold makes the rest of the attempt read set and cash.
func (in *afterCloseInputs) hold(ctx context.Context, q holdings.Querier, set holdings.Set, cash holdings.Cash) error {
	books, err := holdings.BooksOf(ctx, q, &set, &cash)
	if err != nil {
		return err
	}
	in.set, in.SnapshotID = set, set.ID
	in.cash, in.CashID, in.Cash = &cash, cash.ID, &cash.Amount
	in.books = books
	return nil
}

// settledBefore gives the attempt the current holdings when an attempt that
// failed later on already settled the date's fills. That record can be stamped
// after the time the attempt reads holdings as of, when a coin has traded
// since, and without it a stock just bought would get no protective stop. Once
// a later date's run has finished, that run has seen to the holdings since.
func (a *afterClose) settledBefore(ctx context.Context, r scheduler.Run, in *afterCloseInputs) error {
	q := a.store.Reader()
	var use bool
	err := q.QueryRowContext(ctx,
		`SELECT EXISTS (SELECT 1 FROM fills f JOIN orders o ON o.id = f.order_id
		                WHERE f.trading_date = ? AND o.symbol NOT LIKE 'CRYPTO:%')
		    AND NOT EXISTS (SELECT 1 FROM job_runs WHERE trading_date > ? AND outcome = 'succeeded' AND job_name IN (?, ?, ?))`,
		r.Date(), r.Date(), afterCloseAttempts[0].name, afterCloseAttempts[1].name, afterCloseAttempts[2].name).Scan(&use)
	if err != nil {
		return fmt.Errorf("reading whether the date was settled before: %w", err)
	}
	if !use {
		return nil
	}
	set, err := holdings.Current(ctx, q)
	if err != nil {
		return err
	}
	cash, err := holdings.LatestCash(ctx, q)
	if err != nil {
		return err
	}
	return in.hold(ctx, q, set, cash)
}
