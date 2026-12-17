package prices_test

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/shopspring/decimal"

	"github.com/alexherrero/sherwood/internal/prices"
	"github.com/alexherrero/sherwood/internal/prices/pricestest"
)

// TestParseTiingoKeepsDividendsAndSplits checks that a Tiingo bar's divCash
// and splitFactor come through as reported: the dividend on its own share
// basis, never split-adjusted, and a split only where one took effect. The
// fixture's numbers are made up.
func TestParseTiingoKeepsDividendsAndSplits(t *testing.T) {
	body, err := os.ReadFile(filepath.Join("testdata", "tiingo_daily.json"))
	if err != nil {
		t.Fatal(err)
	}
	bars, err := prices.ParseTiingo("AAPL", body)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, b := range bars {
		got = append(got, b.DateString()+" div="+b.Dividend.String()+" split="+b.Split.String())
	}
	want := []string{
		"2026-01-05 div=0 split=0",
		"2026-01-06 div=0.25 split=0",
		"2026-01-07 div=0 split=2",
	}
	if !slices.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

// TestParseTiingoWithoutDivCashHasNoDividend checks that a response without
// divCash reads as no dividend.
func TestParseTiingoWithoutDivCashHasNoDividend(t *testing.T) {
	body := `[{"date":"2026-01-05T00:00:00.000Z","open":1.5,"high":1.6,"low":1.4,"close":1.55,"volume":10,"splitFactor":1.0}]`
	bars, err := prices.ParseTiingo("MSFT", []byte(body))
	if err != nil {
		t.Fatal(err)
	}
	if !bars[0].Dividend.IsZero() || !bars[0].Split.IsZero() {
		t.Errorf("bar = %+v", bars[0])
	}
}

// TestParseTiingoRefusesANegativeDividend checks the dividend is read as a
// plain decimal like every other number.
func TestParseTiingoRefusesANegativeDividend(t *testing.T) {
	body := `[{"date":"2026-01-05T00:00:00.000Z","open":1.5,"high":1.6,"low":1.4,"close":1.55,"volume":10,"splitFactor":1.0,"divCash":-1}]`
	if _, err := prices.ParseTiingo("MSFT", []byte(body)); err == nil {
		t.Fatal("a negative dividend was accepted")
	}
}

// TestTheDaysFetchStoresThePrimarysDividendsAndSplits checks that the
// after-close fetch records each dividend and split in the primary
// source's history, as reported, and none from the cross-check source.
func TestTheDaysFetchStoresThePrimarysDividendsAndSplits(t *testing.T) {
	h := newHarness(t)
	h.f.HistoryDays = 3
	earlier := pricestest.Bar("AAPL", "2026-01-06", "50.00", "52.00", "49.00", "51.00", 1000)
	earlier.Dividend = decimal.RequireFromString("0.2475")
	today := aapl
	today.Split = decimal.RequireFromString("2")
	h.primary.Add(earlier, today)
	cross := aapl
	cross.Dividend = decimal.RequireFromString("9.99")
	h.check.Add(cross)
	if _, err := h.f.FetchDay(context.Background(), at(t, "2026-01-07", 0, 0),
		prices.Stocks{Watched: []string{"AAPL"}}, tolerance); err != nil {
		t.Fatal(err)
	}
	rows := func(q string) []string {
		t.Helper()
		r, err := h.store.Reader().QueryContext(context.Background(), q)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = r.Close() }()
		var out []string
		for r.Next() {
			var a, b, c, d string
			if err := r.Scan(&a, &b, &c, &d); err != nil {
				t.Fatal(err)
			}
			out = append(out, a+" "+b+" "+c+" "+d)
		}
		return out
	}
	if got := rows(`SELECT symbol, ex_date, amount, source FROM dividends ORDER BY ex_date`); !slices.Equal(got,
		[]string{"AAPL 2026-01-06 0.2475 primary"}) {
		t.Errorf("dividends = %v", got)
	}
	if got := rows(`SELECT symbol, ex_date, factor, source FROM splits`); !slices.Equal(got,
		[]string{"AAPL 2026-01-07 2 primary"}) {
		t.Errorf("splits = %v", got)
	}
}

// TestParseTiingoActionsKeepsOnlyDividendsAndSplits checks that the long
// reach returns each ex-date's dividend and split as reported, and nothing
// for a plain day.
func TestParseTiingoActionsKeepsOnlyDividendsAndSplits(t *testing.T) {
	body := `[
	  {"date":"2001-03-05T00:00:00.000Z","open":10,"high":11,"low":9,"close":10.5,"volume":10,"splitFactor":1.0,"divCash":0.1},
	  {"date":"2001-03-06T00:00:00.000Z","open":10,"high":11,"low":9,"close":10.5,"volume":10,"splitFactor":1.0,"divCash":0.0},
	  {"date":"2001-03-07T00:00:00.000Z","open":5,"high":6,"low":4,"close":5.5,"volume":10,"splitFactor":2.0,"divCash":0.0}
	]`
	got, err := prices.ParseTiingoActions("AAAA", []byte(body))
	if err != nil {
		t.Fatal(err)
	}
	var text []string
	for _, a := range got {
		text = append(text, a.Date.Format("2006-01-02")+" div="+a.Dividend.String()+" split="+a.Split.String())
	}
	want := []string{"2001-03-05 div=0.1 split=0", "2001-03-07 div=0 split=2"}
	if !slices.Equal(text, want) {
		t.Errorf("got %v, want %v", text, want)
	}
}
