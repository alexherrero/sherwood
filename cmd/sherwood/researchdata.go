package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"

	"github.com/alexherrero/sherwood/internal/clock"
	"github.com/alexherrero/sherwood/internal/coins"
	"github.com/alexherrero/sherwood/internal/config"
	"github.com/alexherrero/sherwood/internal/holdings"
	"github.com/alexherrero/sherwood/internal/limits"
	"github.com/alexherrero/sherwood/internal/logging"
	"github.com/alexherrero/sherwood/internal/research"
	"github.com/alexherrero/sherwood/internal/scheduler"
	"github.com/alexherrero/sherwood/internal/store"
)

// fetchResearchCommand fetches research data now, outside the schedule.
const fetchResearchCommand = "fetch-research"

const fetchResearchUsage = "Usage: sherwood " + fetchResearchCommand + " [SYMBOL...] [-settings FILE] [-strategy FILE]\n\n" +
	"Fetches the research data the stocks lack: each stock's long dividend record from the primary\n" +
	"price source, once, and its SEC figures when they are missing or a week old. With no symbols it\n" +
	"fetches for every tracked stock: on the watchlist, in a strategy or held. It is the nightly research\n" +
	"data job, run by hand; it sends no order and calls no broker.\n"

// researchJob is the scheduled job's name, kept in job_runs.
const researchJob = "research-data"

// researchHour and researchMinute are when the job runs on trading days,
// US Eastern: an hour and a half after the after-close job's last try at
// 21:00, so the two never share Tiingo's limit of 50 requests an hour.
const researchHour, researchMinute = 22, 30

// newRefresher builds the refresher from the settings. The long dividend
// reach needs the primary price source to give dividends; the SEC figures
// need research.sec_contact.
func newRefresher(e env, settings *config.Settings, db *store.Store, logger *slog.Logger) *research.Refresher {
	build := e.priceSources
	if build == nil {
		build = newPriceSources
	}
	r := &research.Refresher{Store: db, Clock: e.clock, Log: logger,
		SEC: &research.EDGAR{Contact: settings.Research.SECContact}}
	if e.secBase != "" {
		r.SEC.BaseURL, r.SEC.TickersURL = e.secBase, e.secBase+"/files/company_tickers.json"
	}
	if primary, _ := build(settings.Prices); primary != nil {
		if a, ok := primary.(research.ActionSource); ok {
			r.Dividends = a
		}
	}
	return r
}

// trackedStocks is every stock research data is kept for: on the
// watchlist, in a strategy, or held now. Coins are left out.
func trackedStocks(ctx context.Context, q limits.Querier, strategy *config.Strategy) ([]string, error) {
	list, err := limits.Watchlist(ctx, q, strategy)
	if err != nil {
		return nil, err
	}
	out := slices.Clone(list)
	for _, def := range strategy.Strategies {
		out = append(out, def.Stocks...)
	}
	set, err := holdings.Current(ctx, q)
	switch {
	case errors.Is(err, holdings.ErrNone):
	case err != nil:
		return nil, err
	default:
		for _, h := range set.Holdings {
			out = append(out, h.Symbol)
		}
	}
	out = slices.DeleteFunc(out, coins.IsSymbol)
	slices.Sort(out)
	return slices.Compact(out), nil
}

// registerResearch registers the nightly research data job. Its fetches
// fail soft: a stock whose fetch failed keeps the data it had, and the run
// still succeeds.
func registerResearch(e env, sched *scheduler.Scheduler, settings *config.Settings, strategy *config.Strategy,
	db *store.Store, logger *slog.Logger) error {
	r := newRefresher(e, settings, db, logger)
	if r.Dividends == nil {
		logger.Warn("research data job: no long dividend records will be fetched",
			"reason", "prices.tiingo_token is not set in the settings file")
	}
	if settings.Research.SECContact == "" {
		logger.Warn("research data job: no SEC figures will be fetched",
			"reason", "research.sec_contact is not set in the settings file; the filters that need SEC figures hold back every buy")
	}
	return sched.Register(scheduler.Job{
		Name:   researchJob,
		Hour:   researchHour,
		Minute: researchMinute,
		Run: func(ctx context.Context, run scheduler.Run) error {
			// A run made up for an earlier date would fetch what tonight's
			// fetches anyway, and several in a row would overrun Tiingo's
			// hourly limit, so only the latest date's run fetches.
			if today := store.FormatDate(clock.DateOf(e.clock.Now())); run.Date() < today {
				return scheduler.Skip("a later run fetches what this one would have")
			}
			list, err := trackedStocks(ctx, db.Reader(), strategy)
			if err != nil {
				return err
			}
			_, err = r.Refresh(ctx, list)
			return err
		},
	})
}

// runFetchResearch fetches research data once; see fetchResearchCommand.
func runFetchResearch(ctx context.Context, e env, args []string) error {
	settingsPath, strategyPath, rest, err := bookFlags(e, fetchResearchCommand, fetchResearchUsage, args)
	if err != nil {
		return err
	}
	settings, err := config.LoadSettings(settingsPath)
	if err != nil {
		return err
	}
	strategy, err := config.LoadStrategy(strategyPath)
	if err != nil {
		return err
	}
	db, err := store.Open(ctx, settings.DatabasePath, e.clock.Now())
	if err != nil {
		return fmt.Errorf("opening the database: %w", err)
	}
	defer func() { _ = db.Close() }()
	symbols := make([]string, 0, len(rest))
	for _, s := range rest {
		s = strings.ToUpper(s)
		if !config.ValidSymbol(s) {
			return fmt.Errorf("%s: %q is not a stock symbol", fetchResearchCommand, s)
		}
		symbols = append(symbols, s)
	}
	if len(symbols) == 0 {
		if symbols, err = trackedStocks(ctx, db.Reader(), strategy); err != nil {
			return err
		}
	}
	logger := logging.New(e.stderr, nil)
	r := newRefresher(e, settings, db, logger)
	sum, err := r.Refresh(ctx, symbols)
	if err != nil {
		return err
	}
	fmt.Fprintf(e.stdout, "%d stocks on %s: %s.\n", len(symbols), clock.DateOf(e.clock.Now()).Format("2006-01-02"), sum)
	return nil
}
