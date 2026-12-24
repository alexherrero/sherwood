package main

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alexherrero/sherwood/internal/clock"
	"github.com/alexherrero/sherwood/internal/config"
	"github.com/alexherrero/sherwood/internal/logging/loggingtest"
	"github.com/alexherrero/sherwood/internal/prices"
	"github.com/alexherrero/sherwood/internal/scheduler"
	"github.com/alexherrero/sherwood/internal/store"
)

// What the scheduled jobs may ask of the cross-check source in a day is set
// aside before the charts get any of it.
func TestTheChartsGetWhatTheJobsLeave(t *testing.T) {
	ctx := context.Background()
	now := at(t, "2026-11-24", 10, 0)
	s, err := store.Open(ctx, filepath.Join(t.TempDir(), "sherwood.db"), now)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	log, out := loggingtest.New(t)
	clk := clock.NewFake(now)
	sched, err := scheduler.New(scheduler.Config{Store: s, Clock: clk, Calendar: clock.NYSE(), Logger: log})
	if err != nil {
		t.Fatal(err)
	}
	build := func(strategy *config.Strategy, src prices.Source) int {
		t.Helper()
		got := newDayPrices(ctx, env{clock: clk}, src, strategy, s, sched, log)
		if got == nil {
			return 0
		}
		// No day has complete prices here, so each of the last five may be run
		// again once at the start.
		if want := 5 * (len(strategy.Watchlist) + 1 + 10); got.CatchUp != want {
			t.Errorf("%d requests are kept for missed runs, want %d", got.CatchUp, want)
		}
		return got.Budget
	}
	td := &prices.TwelveData{}
	// Three stocks and room for ten holdings, asked for at each of the three
	// after-close tries.
	if got, want := build(acStrategy(t), td), 800-100-3*13; got != want {
		t.Errorf("without runs the charts get %d requests, want %d", got, want)
	}
	// Two runs more, each for the strategy's two stocks and the holdings.
	if got, want := build(acStrategyWith(t, "    runs: [\"09:30\", \"15:30\"]\n"), td), 800-100-3*13-2*12; got != want {
		t.Errorf("with two runs the charts get %d requests, want %d", got, want)
	}
	// A list so long that the jobs may need it all leaves the charts nothing.
	big := acStrategy(t)
	for i := range 240 {
		big.Watchlist = append(big.Watchlist, "W"+string(rune('A'+i/26))+string(rune('A'+i%26)))
	}
	if got := build(big, td); got != 0 || !strings.Contains(out.String(), "may need the price source's whole daily allowance") {
		t.Errorf("a long list leaves the charts %d requests; log:\n%s", got, out.String())
	}
	if got := build(acStrategy(t), noDaySource{}); got != 0 {
		t.Errorf("a source without prices during the day got %d requests", got)
	}
}

type noDaySource struct{}

func (noDaySource) Name() string { return "made-up" }
func (noDaySource) DailyBars(context.Context, string, time.Time, time.Time) ([]prices.Bar, error) {
	return nil, prices.ErrNoData
}
