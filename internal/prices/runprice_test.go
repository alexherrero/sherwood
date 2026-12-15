package prices_test

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alexherrero/sherwood/internal/clock"
	"github.com/alexherrero/sherwood/internal/config"
	"github.com/alexherrero/sherwood/internal/logging/loggingtest"
	"github.com/alexherrero/sherwood/internal/prices"
	"github.com/alexherrero/sherwood/internal/prices/pricestest"
	"github.com/alexherrero/sherwood/internal/store"
)

// A run at 16:00 ET on Monday 14 December 2026. Every price is made up.
var runAt = time.Date(2026, 12, 14, 16, 0, 0, 0, clock.Eastern)

func runChecker(t *testing.T) (*prices.RunChecker, *pricestest.Quoter, *pricestest.Quoter, *store.Store) {
	t.Helper()
	s, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "test.db"), runAt)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	log, _ := loggingtest.New(t)
	p, c := pricestest.NewQuoter("primary"), pricestest.NewQuoter("cross")
	return &prices.RunChecker{Primary: p, Check: c, Clock: clock.NewFake(runAt), Store: s, Log: log}, p, c, s
}

func TestARunCrossChecksEveryStock(t *testing.T) {
	rc, p, c, s := runChecker(t)
	fresh := runAt.Add(-time.Minute)
	p.Set("AAAA", "10.00", fresh)
	c.Set("AAAA", "10.01", fresh) // within 2%
	p.Set("BBBB", "20.00", fresh)
	c.Set("BBBB", "21.00", fresh) // 5% apart, held: halts
	p.Set("CCCC", "30.00", fresh)
	c.Set("CCCC", "33.00", fresh) // 10% apart, watched only: no signals, no halt
	p.Set("DDDD", "40.00", fresh)
	c.Set("DDDD", "40.00", runAt.Add(-6*time.Hour)) // the cross-check's last regular-session price
	p.Set("EEEE", "50.00", fresh)
	c.Fail("EEEE", prices.ErrNoData)

	run, err := rc.CheckRun(context.Background(), "alpha", clock.DateOf(runAt), runAt,
		prices.Stocks{Held: []string{"BBBB"}, Watched: []string{"AAAA", "CCCC", "DDDD", "EEEE"}}, config.MustDecimal("0.02"))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]prices.RunStatus{"AAAA": prices.RunAgreed, "BBBB": prices.RunDisagreed,
		"CCCC": prices.RunDisagreed, "DDDD": prices.RunStale, "EEEE": prices.RunMissing}
	for _, ch := range run.Checks {
		if ch.Status != want[ch.Symbol] {
			t.Errorf("%s: %s (%s), want %s", ch.Symbol, ch.Status, ch.Detail, want[ch.Symbol])
		}
	}
	if got := run.Agreed(); len(got) != 1 || got["AAAA"].String() != "10.00" {
		t.Errorf("agreed prices %v, want only AAAA at the primary's 10.00", got)
	}
	if h := run.HaltSymbols(); len(h) != 1 || h[0] != "BBBB" {
		t.Errorf("halt symbols %v, want BBBB only", h)
	}
	if !run.Excluded("CCCC") || !run.Excluded("DDDD") || run.Excluded("AAAA") {
		t.Error("the stocks without an agreed current price are not excluded")
	}
	if ev := run.Evidence(); !strings.Contains(ev, "BBBB") || strings.Contains(ev, "CCCC") {
		t.Errorf("evidence %q", ev)
	}

	// A run tried again reads what it recorded and asks no source again.
	p.Set("AAAA", "99.00", fresh)
	asked := len(p.Asked())
	again, err := rc.CheckRun(context.Background(), "alpha", clock.DateOf(runAt), runAt,
		prices.Stocks{Held: []string{"BBBB"}, Watched: []string{"AAAA", "CCCC", "DDDD", "EEEE"}}, config.MustDecimal("0.02"))
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Asked()) != asked || again.Agreed()["AAAA"].String() != "10.00" || len(again.HaltSymbols()) != 1 {
		t.Errorf("the second check asked again or changed: %+v", again.Checks)
	}
	latest, err := prices.LatestRunPrices(context.Background(), s.Reader(), "alpha", runAt)
	if err != nil || latest["AAAA"].String() != "10.00" || len(latest) != 1 {
		t.Errorf("latest run prices %v, %v", latest, err)
	}
}

func TestARunCheckRefusesOneSourceTwice(t *testing.T) {
	rc, _, _, _ := runChecker(t)
	rc.Check = rc.Primary
	if _, err := rc.CheckRun(context.Background(), "alpha", runAt, runAt, prices.Stocks{Watched: []string{"AAAA"}},
		config.MustDecimal("0.02")); err == nil {
		t.Error("one source checked against itself")
	}
	rc, _, _, _ = runChecker(t)
	if _, err := rc.CheckRun(context.Background(), "alpha", runAt, runAt, prices.Stocks{Watched: []string{"aaaa"}},
		config.MustDecimal("0.02")); err == nil || errors.Is(err, context.Canceled) {
		t.Errorf("a malformed symbol: %v", err)
	}
}
