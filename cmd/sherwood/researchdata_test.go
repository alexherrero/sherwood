package main

import (
	"bytes"
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/shopspring/decimal"

	"github.com/alexherrero/sherwood/internal/clock"
	"github.com/alexherrero/sherwood/internal/config"
	"github.com/alexherrero/sherwood/internal/holdings"
	"github.com/alexherrero/sherwood/internal/money"
	"github.com/alexherrero/sherwood/internal/prices"
	"github.com/alexherrero/sherwood/internal/prices/pricestest"
	"github.com/alexherrero/sherwood/internal/research"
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
