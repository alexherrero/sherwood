package main

import (
	"context"
	"log/slog"
	"slices"
	"time"

	"github.com/alexherrero/sherwood/internal/clock"
	"github.com/alexherrero/sherwood/internal/coins"
	"github.com/alexherrero/sherwood/internal/config"
	"github.com/alexherrero/sherwood/internal/holdings"
	"github.com/alexherrero/sherwood/internal/intraday"
	"github.com/alexherrero/sherwood/internal/limits"
	"github.com/alexherrero/sherwood/internal/prices"
	"github.com/alexherrero/sherwood/internal/scheduler"
	"github.com/alexherrero/sherwood/internal/store"
)

const (
	// dailyCredits is Twelve Data's free allowance for a UTC day, one credit a
	// request.
	dailyCredits = 800
	// spareCredits is left unused, for what sherwood does not count, such as
	// a back-test's downloads with the same key.
	spareCredits = 100
	// spareHoldings allows for stocks bought since the count was taken.
	spareHoldings = 10
)

// newDayPrices builds the prices the app shows during the day, or returns nil,
// with a line saying why, when the price source cannot give them, the
// scheduled jobs may need its whole allowance, or that cannot be worked out:
// nothing here stops sherwood from starting. check must be the scheduled
// jobs' own cross-check source, so that the two share its spacing between
// requests.
func newDayPrices(ctx context.Context, e env, check prices.Source, strategy *config.Strategy, db *store.Store,
	sched *scheduler.Scheduler, logger *slog.Logger) *intraday.Sampler {
	src, ok := check.(intraday.Source)
	if !ok {
		logger.Info("prices during the day are off", "reason", "the price source gives none")
		return nil
	}
	need, catchUp, err := scheduledCredits(ctx, strategy, db, e.clock.Now())
	if err != nil {
		logger.Warn("prices during the day are off until the next start", "reason", err.Error())
		return nil
	}
	budget := dailyCredits - spareCredits - need
	if budget <= 0 {
		logger.Info("prices during the day are off", "reason", "the scheduled jobs may need the price source's whole daily allowance")
		return nil
	}
	return intraday.New(intraday.Config{Store: db, Clock: e.clock, Calendar: clock.NYSE(), Log: logger, Source: src, Budget: budget,
		CatchUp: catchUp, Working: sched.Working,
		NextJob: func(now time.Time) (time.Time, error) {
			_, at, err := sched.NextRun(now)
			return at, err
		}})
}

// scheduledCredits is the most requests the scheduled jobs may make of the
// cross-check source in a day: every try of the after-close run and the coin
// close for every stock and coin, and every strategy's runs, each for what it
// lists and everything held. catchUp is what may come on top at the start: one
// try for each recent trading date with no complete prices, which the
// scheduler runs again.
func scheduledCredits(ctx context.Context, strategy *config.Strategy, db *store.Store, now time.Time) (need, catchUp int, err error) {
	list, err := limits.Watchlist(ctx, db.Reader(), strategy)
	if err != nil {
		return 0, 0, err
	}
	var held int
	if err := db.Reader().QueryRowContext(ctx, `SELECT count(DISTINCT symbol) FROM current_holdings`).Scan(&held); err != nil {
		return 0, 0, err
	}
	held = min(held+spareHoldings, holdings.Limit)
	all := slices.Clone(list)
	for _, def := range strategy.WithWatchlist(list).Strategies {
		all = append(all, def.Stocks...)
		need += len(def.Runs) * (len(def.Stocks) + held)
	}
	slices.Sort(all)
	all = slices.Compact(all)
	n := len(all) + held
	if slices.ContainsFunc(all, coins.IsSymbol) {
		need += n
	}
	date := clock.DateOf(now)
	for range scheduler.DefaultCatchUpDays {
		if date, err = clock.NYSE().PreviousTradingDay(date); err != nil {
			return 0, 0, err
		}
		var complete bool
		if err := db.Reader().QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM price_days WHERE trading_date = ? AND usable = 1)`,
			store.FormatDate(date)).Scan(&complete); err != nil {
			return 0, 0, err
		}
		if !complete {
			catchUp += n
		}
	}
	return need + len(afterCloseAttempts)*n, catchUp, nil
}
