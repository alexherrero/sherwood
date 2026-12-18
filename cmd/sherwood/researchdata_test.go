package main

import (
	"bytes"
	"context"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/shopspring/decimal"

	"github.com/alexherrero/sherwood/internal/clock"
	"github.com/alexherrero/sherwood/internal/config"
	"github.com/alexherrero/sherwood/internal/holdings"
	"github.com/alexherrero/sherwood/internal/logging/loggingtest"
	"github.com/alexherrero/sherwood/internal/money"
	"github.com/alexherrero/sherwood/internal/notify/notifytest"
	"github.com/alexherrero/sherwood/internal/prices"
	"github.com/alexherrero/sherwood/internal/prices/pricestest"
	"github.com/alexherrero/sherwood/internal/research"
	"github.com/alexherrero/sherwood/internal/scheduler"
	"github.com/alexherrero/sherwood/internal/store"
)

// actionSource is a made-up primary source that also gives dividends.
type actionSource struct {
	*pricestest.Source
	mu    sync.Mutex
	asked []string
	// by, when set, is each stock's actions; otherwise every stock has one
	// dividend a year before covered.
	by map[string][]prices.Action
}

func (a *actionSource) Actions(_ context.Context, sym string, _, _ time.Time) ([]prices.Action, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.asked = append(a.asked, sym)
	if a.by != nil {
		return a.by[sym], nil
	}
	return []prices.Action{{Date: covered.AddDate(-1, 0, 0), Dividend: decimal.RequireFromString("0.25")}}, nil
}

func runFetch(t *testing.T, f files, src *actionSource, args ...string) (string, error) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	e := env{
		args:   append(append([]string{fetchResearchCommand}, args...), "-settings", f.settings, "-strategy", f.strategy),
		getenv: func(string) string { return "" },
		stdout: &stdout, stderr: &stderr,
		clock: clock.NewFake(covered),
		priceSources: func(config.PriceKeys) (prices.Source, prices.Source) {
			return src, pricestest.New("cross")
		},
		helperCommand: []string{"/nonexistent/helper"},
	}
	err := run(context.Background(), e)
	if strings.Contains(stderr.String(), fakeToken) {
		t.Error("the token reached the log")
	}
	return stdout.String(), err
}

func TestFetchResearchFetchesEveryTrackedStock(t *testing.T) {
	f := writeExamples(t, nil, nil)
	importBooks(t, f, "100.00", holdings.Holding{Symbol: "HELD", Quantity: money.MustParseQuantity("1"),
		AverageCost: money.MustParseMoney("10.00"), Opened: covered.AddDate(0, 0, -3)})
	src := &actionSource{Source: pricestest.New("primary")}
	out, err := runFetch(t, f, src)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"HELD", "KO", "MSFT", "AAPL"} {
		if !strings.Contains(strings.Join(src.asked, " "), want) {
			t.Errorf("%s was not fetched: %v", want, src.asked)
		}
	}
	for _, s := range src.asked {
		if strings.HasPrefix(s, "CRYPTO:") {
			t.Errorf("a coin was fetched: %s", s)
		}
	}
	if !strings.Contains(out, "SEC skipped: research.sec_contact is not set") {
		t.Errorf("output: %s", out)
	}
	db, err := store.Open(context.Background(), f.database, covered)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	data, err := research.Load(context.Background(), db.Reader(), "primary", []string{"KO"})
	if err != nil {
		t.Fatal(err)
	}
	if len(data["KO"].Dividends) != 1 || data["KO"].Reach.Outcome != research.Stored {
		t.Errorf("KO = %+v", data["KO"])
	}

	// A second run asks for nothing it already has, and named symbols
	// replace the tracked list.
	src.asked = nil
	if _, err := runFetch(t, f, src, "ko", "NEWCO"); err != nil {
		t.Fatal(err)
	}
	if strings.Join(src.asked, " ") != "NEWCO" {
		t.Errorf("asked %v", src.asked)
	}
	if _, err := runFetch(t, f, src, "not a symbol"); err == nil {
		t.Error("a bad symbol was accepted")
	}
}

// TestTheResearchJobsFirstStartIsQuiet checks the first start after the
// research data job is added to an existing database: its runs for the
// days before are not called missed and fetch nothing, and only the
// latest date's run fetches.
func TestTheResearchJobsFirstStartIsQuiet(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 11, 20, 23, 0, 0, 0, clock.Eastern) // a Friday, after 22:30
	db, err := store.Open(ctx, filepath.Join(t.TempDir(), "sherwood.db"), now)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if _, err := db.Writer().Exec(`INSERT INTO job_runs (job_name, trading_date, started_at, finished_at, outcome, detail, input_hash)
		VALUES ('backup', '2026-11-19', ?, ?, 'succeeded', '', 'made-up-hash')`, store.FormatTime(now.AddDate(0, 0, -1)), store.FormatTime(now.AddDate(0, 0, -1))); err != nil {
		t.Fatal(err)
	}
	log, out := loggingtest.New(t)
	alerts := &notifytest.Fake{}
	clk := clock.NewFake(now)
	sched, err := scheduler.New(scheduler.Config{Store: db, Clock: clk, Calendar: clock.NYSE(), Logger: log,
		CatchUpDays: 5, Alerts: alerts})
	if err != nil {
		t.Fatal(err)
	}
	src := &actionSource{Source: pricestest.New("primary"), by: map[string][]prices.Action{}}
	e := env{clock: clk, priceSources: func(config.PriceKeys) (prices.Source, prices.Source) {
		return src, pricestest.New("cross")
	}}
	strategy := &config.Strategy{Strategies: []config.StrategyDef{{Name: "example", Stocks: []string{"AAAA"}}}}
	if err := registerResearch(e, sched, &config.Settings{}, strategy, db, log); err != nil {
		t.Fatal(err)
	}
	if err := sched.RunDue(ctx); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.String(), "scheduled runs were missed") || len(alerts.Sent()) != 0 {
		t.Errorf("alerts %v, log:\n%s", alerts.Sent(), out.String())
	}
	if len(src.asked) != 1 {
		t.Errorf("fetched %v, want AAAA once, by the latest date's run", src.asked)
	}
	rows, err := db.Reader().Query(`SELECT trading_date || ' ' || outcome FROM job_runs WHERE job_name = ? ORDER BY trading_date`, researchJob)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var got []string
	for rows.Next() {
		var r string
		if err := rows.Scan(&r); err != nil {
			t.Fatal(err)
		}
		got = append(got, r)
	}
	if len(got) < 2 {
		t.Fatalf("runs %q, want earlier dates made up as well", got)
	}
	if got[len(got)-1] != "2026-11-20 succeeded" {
		t.Errorf("runs %q, want the latest, 2026-11-20, to succeed", got)
	}
	for _, r := range got[:len(got)-1] {
		if !strings.HasSuffix(r, " skipped") {
			t.Errorf("an earlier run was not skipped: %q", got)
		}
	}
}
