package prices_test

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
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

// TestADividendThatCannotBeReadLeavesThePrices checks a negative or
// garbled divCash keeps the day's bar, without a dividend, while the long
// dividend fetch refuses the response; and that exponent form is read
// exactly.
func TestADividendThatCannotBeReadLeavesThePrices(t *testing.T) {
	row := func(div string) []byte {
		return []byte(`[{"date":"2026-01-05T00:00:00.000Z","open":1.5,"high":1.6,"low":1.4,"close":1.55,"volume":10,"splitFactor":1.0,"divCash":` + div + `}]`)
	}
	for _, div := range []string{"-1", "1e999", "-5e-05"} {
		bars, err := prices.ParseTiingo("MSFT", row(div))
		if err != nil || len(bars) != 1 || !bars[0].Dividend.IsZero() {
			t.Errorf("divCash %s: bars %+v, %v", div, bars, err)
		}
		if _, err := prices.ParseTiingoActions("MSFT", row(div)); err == nil || !strings.Contains(err.Error(), "2026-01-05") {
			t.Errorf("divCash %s: the long fetch gave %v", div, err)
		}
	}
	bars, err := prices.ParseTiingo("MSFT", row("5e-05"))
	if err != nil || bars[0].Dividend.String() != "0.00005" {
		t.Errorf("divCash 5e-05: %+v, %v", bars, err)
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

// TestACorrectedDividendOrSplitIsRemoved checks that when the primary
// source's history, fetched again, no longer gives a dividend or split it
// gave before, the stored one goes.
func TestACorrectedDividendOrSplitIsRemoved(t *testing.T) {
	h := newHarness(t)
	h.f.HistoryDays = 5
	prev := pricestest.Bar("AAPL", "2026-01-06", "50.00", "52.00", "49.00", "51.00", 1000)
	prev.Split = decimal.RequireFromString("2")
	prev.Dividend = decimal.RequireFromString("5")
	h.primary.Add(prev, aapl)
	h.check.Add(aapl)
	if _, err := h.f.FetchDay(context.Background(), at(t, "2026-01-07", 0, 0), prices.Stocks{Watched: []string{"AAPL"}}, tolerance); err != nil {
		t.Fatal(err)
	}
	// The source corrects its record: no split, no dividend on 01-06.
	fixed := pricestest.Bar("AAPL", "2026-01-06", "50.00", "52.00", "49.00", "51.00", 1000)
	next := pricestest.Bar("AAPL", "2026-01-08", "103.00", "104.00", "99.00", "103.00", 1000)
	h.primary.Add(fixed, next)
	h.check.Add(next)
	h.clock.Set(at(t, "2026-01-08", 17, 0))
	if _, err := h.f.FetchDay(context.Background(), at(t, "2026-01-08", 0, 0), prices.Stocks{Watched: []string{"AAPL"}}, tolerance); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := h.store.Reader().QueryRow(`SELECT (SELECT COUNT(*) FROM splits) + (SELECT COUNT(*) FROM dividends)`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Errorf("%d split/dividend rows survive after the primary's refetched history no longer reports them", n)
	}
}

// TestABarWithoutItsDividendKeepsTheStoredOne checks a bar whose source did
// not report the day's dividend, such as one it could not read, leaves the
// stored dividend for that day alone.
func TestABarWithoutItsDividendKeepsTheStoredOne(t *testing.T) {
	h := newHarness(t)
	h.f.HistoryDays = 5
	prev := pricestest.Bar("AAPL", "2026-01-06", "50.00", "52.00", "49.00", "51.00", 1000)
	prev.Dividend = decimal.RequireFromString("0.25")
	h.primary.Add(prev, aapl)
	h.check.Add(aapl)
	if _, err := h.f.FetchDay(context.Background(), at(t, "2026-01-07", 0, 0), prices.Stocks{Watched: []string{"AAPL"}}, tolerance); err != nil {
		t.Fatal(err)
	}
	unread := pricestest.Bar("AAPL", "2026-01-06", "50.00", "52.00", "49.00", "51.00", 1000)
	unread.Reported = false
	next := pricestest.Bar("AAPL", "2026-01-08", "103.00", "104.00", "99.00", "103.00", 1000)
	h.primary.Add(unread, next)
	h.check.Add(next)
	h.clock.Set(at(t, "2026-01-08", 17, 0))
	if _, err := h.f.FetchDay(context.Background(), at(t, "2026-01-08", 0, 0), prices.Stocks{Watched: []string{"AAPL"}}, tolerance); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := h.store.Reader().QueryRow(`SELECT COUNT(*) FROM dividends WHERE ex_date = '2026-01-06'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Errorf("%d dividends on 2026-01-06, want the stored one kept", n)
	}
}
