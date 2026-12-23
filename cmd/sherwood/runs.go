package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/alexherrero/sherwood/internal/clock"
	"github.com/alexherrero/sherwood/internal/coins"
	"github.com/alexherrero/sherwood/internal/config"
	"github.com/alexherrero/sherwood/internal/execution"
	"github.com/alexherrero/sherwood/internal/halt"
	"github.com/alexherrero/sherwood/internal/holdings"
	"github.com/alexherrero/sherwood/internal/limits"
	"github.com/alexherrero/sherwood/internal/money"
	"github.com/alexherrero/sherwood/internal/orders"
	"github.com/alexherrero/sherwood/internal/prices"
	"github.com/alexherrero/sherwood/internal/proposal"
	"github.com/alexherrero/sherwood/internal/scheduler"
	"github.com/alexherrero/sherwood/internal/signals"
	"github.com/alexherrero/sherwood/internal/store"
)

// A strategy that sets runs: in the strategy file runs on its own hours. Each
// of its times is one scheduler job, on trading days, recorded in job_runs
// like the after-close job: trading date, run time and input hash. A run in
// the overnight session (21:00 ET or later) belongs to the next trading date
// and is held the evening before it.
//
// Each run, in order:
//
//  1. If a later run of the same strategy has already come, it is skipped:
//     after downtime only the latest due run works, so no order is ever sent
//     into a later run's window.
//  2. If the market is closed at the run's time (a half day's evening), it
//     is skipped.
//  3. Both price sources give a current price for every stock the strategy
//     holds or watches, recorded in run_prices. A stock whose sources
//     disagree gets no signals; a held one halts trading with cause
//     price_disagreement.
//  4. The orders sent at the strategy's previous run are settled: in paper
//     mode they fill against this run's prices or expire; in live mode what
//     is still open is called off at the broker.
//  5. Approved orders whose send run has passed unsent expire. The orders due
//     now are sent, each through the risk check: the approved ones and, while
//     automatic orders are on, those you have not declined. What still waits
//     for approval after that expires.
//  6. The rules run on the daily bars with this run's checked price as the
//     latest point, and the signals become orders sent at the strategy's
//     next run.
//  7. A strategy that holds coins sends its new protective sells at once: a
//     coin has no resting stop at the broker, so its stop rules are checked
//     against each run's price, and a coin at or below its stop is sold by a
//     limit order at this same run.
//
// A strategy with days: every_day runs on every calendar date (a crypto
// strategy's choice); its run jobs are every-day jobs.

// runJobPrefix starts every run job's name: "strategy-run:<strategy>@HH:MM".
// Never rename a run job once it has run: job_runs keys on the name.
const runJobPrefix = "strategy-run:"

// runJobName is the job name of strategy's run at t.
func runJobName(strategy string, t clock.TimeOfDay) string {
	return runJobPrefix + strategy + "@" + t.String()
}

// strategyRuns holds what the scheduled runs need.
type strategyRuns struct {
	*afterClose
	primary prices.Quoter
	check   prices.Quoter
}

// registerRuns registers every scheduled strategy's run jobs. Without two
// price sources that give current prices no run can check its prices, so
// the runs are left off and start-up says so.
func (a *afterClose) registerRuns(sched *scheduler.Scheduler) error {
	var scheduled []config.StrategyDef
	for _, def := range a.strategy.Strategies {
		if def.Scheduled() {
			scheduled = append(scheduled, def)
		}
	}
	if len(scheduled) == 0 {
		return nil
	}
	pq, ok1 := a.primary.(prices.Quoter)
	cq, ok2 := a.check.(prices.Quoter)
	if !ok1 || !ok2 {
		a.log.Warn("scheduled runs are off", "reason", "the price sources give no current prices")
		return nil
	}
	sr := &strategyRuns{afterClose: a, primary: pq, check: cq}
	for _, def := range scheduled {
		hours := clock.MustHours(def.Market())
		for _, t := range def.Runs {
			name := def.Name
			err := sched.Register(scheduler.Job{
				Name:          runJobName(name, t),
				Hour:          t.Hour(),
				Minute:        t.Minute(),
				EveningBefore: def.Days != config.DaysEveryDay && hours.InNight(t),
				// days: every_day holds the runs on every calendar date.
				EveryDay: def.Days == config.DaysEveryDay,
				// A strategy's runs are one piece of work: one alert a date.
				AlertGroup: runJobPrefix + name,
				Inputs: func(ctx context.Context, r scheduler.Run) ([]byte, error) {
					in, err := sr.gather(ctx, r, name)
					if err != nil {
						return nil, err
					}
					return json.Marshal(in)
				},
				Run: func(ctx context.Context, r scheduler.Run) error { return sr.run(ctx, r, name) },
			})
			if err != nil {
				return err
			}
		}
	}
	return nil
}

// def returns the strategy named name, with the watchlist in force applied.
func (sr *strategyRuns) def(ctx context.Context, name string) (config.StrategyDef, *config.Strategy, error) {
	list, err := limits.Watchlist(ctx, sr.store.Reader(), sr.strategy)
	if err != nil {
		return config.StrategyDef{}, nil, err
	}
	s := sr.strategy.WithWatchlist(list)
	i := slices.IndexFunc(s.Strategies, func(d config.StrategyDef) bool { return d.Name == name })
	if i < 0 {
		return config.StrategyDef{}, nil, fmt.Errorf("strategy %q is not in the strategy file", name)
	}
	return s.Strategies[i], s, nil
}

// nextRun is the strategy's first run after at.
func (sr *strategyRuns) nextRun(def config.StrategyDef, at time.Time) (time.Time, error) {
	hours := clock.MustHours(def.Market())
	d := hours.TradingDateOf(at)
	nextDay := sr.calendar.NextTradingDay
	if def.Days == config.DaysEveryDay {
		nextDay = func(d time.Time) (time.Time, error) { return d.AddDate(0, 0, 1), nil }
	} else if open, err := sr.calendar.IsTradingDay(d); err != nil {
		return time.Time{}, err
	} else if !open {
		if d, err = sr.calendar.NextTradingDay(d); err != nil {
			return time.Time{}, err
		}
	}
	for range 3 {
		var best time.Time
		for _, t := range def.Runs {
			if rt := hours.RunTime(d, t); rt.After(at) && (best.IsZero() || rt.Before(best)) {
				best = rt
			}
		}
		if !best.IsZero() {
			return best, nil
		}
		var err error
		if d, err = nextDay(d); err != nil {
			return time.Time{}, err
		}
	}
	return time.Time{}, fmt.Errorf("strategy %q has no run after %s", def.Name, at)
}

// runInputs is everything a run reads. Its JSON is what the scheduler hashes
// into the run's input hash, together with the trading date: the checked
// prices are part of it.
type runInputs struct {
	Strategy     string `json:"strategy"`
	StrategyHash string `json:"strategy_hash"`
	RunAt        string `json:"run_at"`
	// Superseded is the later run that has already come, when there is one;
	// nothing else is read then.
	Superseded string `json:"superseded,omitempty"`
	// Closed says why the market is shut at the run; nothing else is read
	// then.
	Closed       string         `json:"closed,omitempty"`
	HoldingsAsOf string         `json:"holdings_as_of,omitempty"`
	SnapshotID   int64          `json:"holdings_snapshot,omitempty"`
	CashID       int64          `json:"cash_reading,omitempty"`
	Holdings     []holdingInput `json:"holdings,omitempty"`
	Cash         *money.Money   `json:"cash,omitempty"`
	Held         []string       `json:"held,omitempty"`
	Watched      []string       `json:"watched,omitempty"`
	Tolerance    string         `json:"tolerance,omitempty"`
	Prices       []runPrice     `json:"prices,omitempty"`

	// Unexported fields are not encoded.
	def      config.StrategyDef
	file     *config.Strategy
	set      holdings.Set
	cash     *holdings.Cash
	prices   *prices.RunPrices
	nextRun  time.Time
	stocks   prices.Stocks
	holdings []holdings.Holding // the strategy's own book's holdings
}

type runPrice struct {
	Symbol  string       `json:"symbol"`
	Status  string       `json:"status"`
	Primary *money.Price `json:"primary,omitempty"`
	Check   *money.Price `json:"check,omitempty"`
}

// gather reads the run's inputs and checks its prices; a run tried again
// reads the prices it recorded.
func (sr *strategyRuns) gather(ctx context.Context, r scheduler.Run, name string) (*runInputs, error) {
	def, file, err := sr.def(ctx, name)
	if err != nil {
		return nil, err
	}
	at := r.Scheduled
	in := &runInputs{Strategy: name, StrategyHash: sr.strategy.Hash, RunAt: store.FormatTime(at), def: def, file: file}
	if in.nextRun, err = sr.nextRun(def, at); err != nil {
		return nil, err
	}
	now := sr.clock.Now()
	if !now.Before(in.nextRun) {
		in.Superseded = store.FormatTime(in.nextRun)
		return in, nil
	}
	open, why, err := sr.calendar.IsOpen(def.Market(), at)
	if err != nil {
		return nil, err
	}
	if !open {
		in.Closed = why
		return in, nil
	}
	q := sr.store.Reader()
	in.HoldingsAsOf = store.FormatTime(at)
	if err := sr.readBook(ctx, q, in, at); err != nil {
		return nil, err
	}
	in.Watched = slices.Compact(slices.Sorted(slices.Values(def.Stocks)))
	in.stocks = prices.Stocks{Held: in.Held, Watched: in.Watched}
	in.Tolerance = sr.strategy.Limits.PriceCrossCheckTolerance.String()
	rc := &prices.RunChecker{Primary: sr.primary, Check: sr.check, Clock: sr.clock, Store: sr.store,
		Log: sr.log.With("job", r.Job)}
	if in.prices, err = rc.CheckRun(ctx, name, r.TradingDate, at, in.stocks, sr.strategy.Limits.PriceCrossCheckTolerance); err != nil {
		return nil, err
	}
	for _, c := range in.prices.Checks {
		in.Prices = append(in.Prices, runPrice{Symbol: c.Symbol, Status: string(c.Status), Primary: c.Primary, Check: c.Check})
	}
	return in, nil
}

// readBook reads the holdings and cash as of at, and the strategy's own
// book of them.
func (sr *strategyRuns) readBook(ctx context.Context, q prices.Querier, in *runInputs, at time.Time) error {
	in.set, in.SnapshotID, in.cash, in.CashID, in.Cash, in.Holdings, in.Held = holdings.Set{}, 0, nil, 0, nil, nil, nil
	set, err := holdings.AsOf(ctx, q, at)
	switch {
	case errors.Is(err, holdings.ErrNone):
	case err != nil:
		return err
	default:
		in.set, in.SnapshotID = set, set.ID
	}
	cash, err := holdings.CashAsOf(ctx, q, at)
	switch {
	case errors.Is(err, holdings.ErrNone):
	case err != nil:
		return err
	default:
		in.cash, in.CashID, in.Cash = &cash, cash.ID, &cash.Amount
	}
	var setRead *holdings.Set
	if in.SnapshotID != 0 {
		setRead = &in.set
	}
	books, err := holdings.BooksOf(ctx, q, setRead, in.cash)
	if err != nil {
		return err
	}
	in.holdings = books.Holdings(in.Strategy)
	for _, h := range in.holdings {
		in.Holdings = append(in.Holdings, holdingInput{Symbol: h.Symbol, Quantity: h.Quantity,
			AverageCost: h.AverageCost, Opened: store.FormatDate(h.Opened.In(clock.Eastern))})
		in.Held = append(in.Held, h.Symbol)
	}
	return nil
}

// evaluate runs the strategy's rules on the run's checked prices and the
// holdings in in. It records nothing.
func (sr *strategyRuns) evaluate(ctx context.Context, r scheduler.Run, in *runInputs) (*signals.Plan, error) {
	rp := in.prices
	var err error
	bars := map[string][]prices.Bar{}
	from := r.TradingDate.AddDate(0, 0, -historyDays(r.TradingDate, in.holdings))
	before := r.TradingDate.AddDate(0, 0, -1)
	// The held stocks too: a buy_and_hold strategy sells a holding that
	// has left its list.
	for _, sym := range slices.Concat(in.Watched, in.Held) {
		if _, done := bars[sym]; done {
			continue
		}
		if bars[sym], err = prices.History(ctx, sr.store.Reader(), rp.PrimarySource, sym, from, before); err != nil {
			return nil, err
		}
	}
	extras, err := signals.LoadExtras(ctx, sr.store.Reader(), in.file, rp.PrimarySource, slices.Sorted(maps.Keys(bars)))
	if err != nil {
		return nil, err
	}
	return signals.EvaluateRun(signals.RunInputs{Strategy: in.file, Name: in.Strategy, Date: r.TradingDate, At: r.Scheduled,
		Prices: rp, Bars: bars, Holdings: in.holdings, Extras: extras})
}

// callOffStoppedSells calls off, before anything is sent, each sell of a coin
// approved or still waiting whose stop rule fires at this same run. The protective sell the
// run then makes covers the whole holding, so sending both would sell the
// same coins twice. The ordinary sell gives way because its limit was set at
// an earlier run's higher price and may not fill.
func (sr *strategyRuns) callOffStoppedSells(ctx context.Context, r scheduler.Run, in *runInputs, log *slog.Logger) error {
	due, err := orders.SentAt(ctx, sr.store.Reader(), in.Strategy, r.Scheduled)
	if err != nil {
		return err
	}
	if !slices.ContainsFunc(due, func(o orders.Order) bool {
		return (o.State == orders.Approved || o.State == orders.AwaitingApproval) && o.Side == signals.SideSell && !o.Protective() && coins.IsSymbol(o.Symbol)
	}) {
		return nil
	}
	if err := sr.readBook(ctx, sr.store.Reader(), in, sr.clock.Now()); err != nil {
		return err
	}
	plan, err := sr.evaluate(ctx, r, in)
	if err != nil {
		return err
	}
	var stopped []string
	for _, s := range plan.Signals {
		if s.Kind == signals.KindStopSell && coins.IsSymbol(s.Symbol) {
			stopped = append(stopped, s.Symbol)
		}
	}
	if len(stopped) == 0 {
		return nil
	}
	_, err = execution.CallOffSells(ctx, sr.store, sr.halts, sr.clock, log, in.Strategy, r.Scheduled, stopped)
	return err
}

// run is one scheduled run of the strategy named name.
func (sr *strategyRuns) run(ctx context.Context, r scheduler.Run, name string) error {
	log := sr.log.With("job", r.Job, "trading_date", r.Date(), "input_hash", r.InputHash)
	in, err := sr.gather(ctx, r, name)
	if err != nil {
		return err
	}
	if in.Superseded != "" {
		return scheduler.Skip(fmt.Sprintf("a later run of %s, at %s ET, has already come; this one would send into its window",
			name, in.nextRun.In(clock.Eastern).Format("2006-01-02 15:04")))
	}
	if in.Closed != "" {
		return scheduler.Skip("the market is closed at this run: " + in.Closed)
	}
	at := r.Scheduled
	rp := in.prices
	if h := rp.HaltSymbols(); len(h) > 0 {
		// Trading halts for your review. The rules still run below, without
		// the disagreeing stocks.
		log.Error("held stock's price sources disagree: trading halts for review",
			"halt_cause", string(halt.PriceDisagreement), "symbol", strings.Join(h, ", "))
		if _, _, err := sr.halts.Throw(ctx, halt.PriceDisagreement, rp.Evidence()); err != nil {
			return err
		}
	}
	agreed := rp.Agreed()

	// The orders sent at the previous run: filled or expired in paper mode,
	// called off at the broker in live mode if still open.
	if sr.paper != nil {
		res, err := sr.paper.SettleRun(ctx, name, at, agreed)
		if err != nil {
			_, _, herr := sr.halts.Throw(ctx, halt.Reconciliation,
				fmt.Sprintf("Settling %s's paper orders at its run at %s ET failed: %v", name, at.In(clock.Eastern).Format("15:04"), err))
			return errors.Join(err, herr)
		}
		for _, f := range res.Fills {
			log.Info("paper order filled", "order_key", f.Order.Key, "symbol", f.Order.Symbol,
				"side", string(f.Order.Side), "quantity", f.Fill.Quantity, "price", f.Fill.Price,
				"state", string(f.Order.State), "reason", f.Fill.Reason)
		}
		for _, o := range res.Expired {
			log.Info("paper order expired unfilled", "order_key", o.Key, "symbol", o.Symbol, "state", string(o.State))
		}
	}
	if sr.exec != nil {
		if _, err := sr.exec.CancelLeftovers(ctx, name, at); err != nil {
			return err
		}
	}
	prop, err := sr.proposer(log)
	if err != nil {
		return err
	}
	if _, err := execution.ExpireUnsentRun(ctx, sr.store, sr.halts, sr.clock, log, name, at); err != nil {
		return err
	}
	if sr.exec != nil {
		if err := sr.callOffStoppedSells(ctx, r, in, log); err != nil {
			return err
		}
		res, err := sr.exec.SendRun(ctx, name, at, agreed)
		if res != nil {
			log.Info("orders sent", "reason", sentWords(res))
		}
		if err != nil {
			return err
		}
	}
	// After the send, which takes the orders due now that you have not
	// declined.
	if _, err := prop.ExpireRun(ctx, name, at); err != nil {
		return err
	}

	// The rules see the holdings after this run's fills.
	if err := sr.readBook(ctx, sr.store.Reader(), in, sr.clock.Now()); err != nil {
		return err
	}
	plan, err := sr.evaluate(ctx, r, in)
	if err != nil {
		return err
	}
	runner := &signals.Runner{Store: sr.store, Clock: sr.clock, Log: log}
	if _, err := runner.Record(ctx, plan); err != nil {
		return err
	}
	made, err := prop.ProposeRun(ctx, proposal.Run{Strategy: name, Date: r.TradingDate, At: at, SendAt: in.nextRun,
		Plan: plan, Prices: rp, Holdings: in.set, Cash: in.cash})
	if err != nil || made.Protective == 0 || sr.exec == nil || !in.def.HoldsCrypto() {
		return err
	}
	// A coin has no resting stop at the broker: a protective sell its stop
	// rules made at this run goes out at once, at this run.
	res, err := sr.exec.SendRun(ctx, name, at, agreed)
	if res != nil {
		log.Info("protective sells sent", "reason", fmt.Sprintf("%d sent, %d blocked by the risk check",
			len(res.Sent), len(res.Blocked)))
	}
	return err
}
