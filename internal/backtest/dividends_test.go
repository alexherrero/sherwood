package backtest

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/shopspring/decimal"

	"github.com/alexherrero/sherwood/internal/prices"
	"github.com/alexherrero/sherwood/internal/research"
)

// Every price, dividend and split here is made up for the tests.

// exOn is day i's date as a dividend's ex-date: a calendar date at UTC
// midnight, as research data holds it.
func exOn(i int) time.Time {
	y, m, d := dateN(i).Date()
	return time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
}

func div(i int, amount string) research.Dividend {
	return research.Dividend{ExDate: exOn(i), Amount: decimal.RequireFromString(amount)}
}

// TestDividendsArePaidOnTheSharesHeldAsTheExDateBegins checks the path's 9
// shares, bought at day 5's open and sold at day 8's open: no dividend on
// the day they are bought, one on a day held, one on the day they are sold
// at the open, none after, and dividends from before a later split moved
// to the bars' basis.
func TestDividendsArePaidOnTheSharesHeldAsTheExDateBegins(t *testing.T) {
	data := &research.Data{Symbol: "AAA",
		Dividends: []research.Dividend{
			div(2, "5.00"),  // nothing held
			div(5, "1.00"),  // bought at this open: not paid
			div(6, "0.20"),  // before the split: 0.10 a share, 9 x 0.10 = 0.90
			div(7, "0.60"),  // before the split: 0.30 a share, 9 x 0.30 = 2.70
			div(8, "0.20"),  // the split's day, so not moved; sold at this open: 1.80
			div(9, "10.00"), // after the last bar
		},
		// The bars are already on the split's basis.
		Splits: []research.Split{{ExDate: exOn(8), Factor: decimal.NewFromInt(2)}},
	}
	cfg := Config{
		Strategy: strategyFile(t, 20, breakoutStrategy("AAA", fixedAmount)),
		Bars:     map[string][]prices.Bar{"AAA": bars(t, "AAA", path...)},
		Research: map[string]*research.Data{"AAA": data},
	}
	r := run(t, cfg)
	wantTrades(t, r, "2025-03-08 buy AAA 9 at 10.40", "2025-03-11 sell AAA 9 at 9.95")
	if r.Dividends.String() != "5.40" || len(r.Payments) != 3 || !r.DividendsCounted {
		t.Errorf("dividends %s from %d payments (counted %v), want 5.40 from 3", r.Dividends, len(r.Payments), r.DividendsCounted)
	}
	// 495.95 without dividends.
	if r.Final.String() != "501.35" || percent(r.Return) != "0.27%" {
		t.Errorf("final %s, return %s; want 501.35 and 0.27%%", r.Final, percent(r.Return))
	}
	// A sale's profit is against its cost alone: dividends are not in it.
	if r.Trades[1].Profit.String() != "-4.05" || r.Wins != 0 {
		t.Errorf("profit %s, wins %d; want -4.05 and 0", r.Trades[1].Profit, r.Wins)
	}

	rep, err := Run(cfg)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := rep.Write(&out, true); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"  Dividends:        5.40 from 3 payments, in the return\n",
		"    2025-03-08 buy  AAA    9 at 10.40 = 93.60 (",
		"    2025-03-09 div  AAA    9 shares at 0.1 = 0.90 (dividend, credited on its ex-date)\n" +
			"    2025-03-10 div  AAA    9 shares at 0.3 = 2.70 (dividend, credited on its ex-date)\n" +
			"    2025-03-11 div  AAA    9 shares at 0.2 = 1.80 (dividend, credited on its ex-date)\n" +
			"    2025-03-11 sell AAA    9 at 9.95 = 89.55",
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("report lacks %q:\n%s", want, out.String())
		}
	}
}

// TestDividendsNotCountedWithoutResearch checks the report says which
// stocks' dividends it could not count.
func TestDividendsNotCountedWithoutResearch(t *testing.T) {
	flat := [][4]string{{"10.00", "10.00", "10.00", "10.00"}, {"10.00", "10.00", "10.00", "10.00"}}
	cfg := Config{
		Strategy: strategyFile(t, 20, breakoutStrategy("AAA, BBB", fixedAmount)),
		Bars:     map[string][]prices.Bar{"AAA": bars(t, "AAA", flat...), "BBB": bars(t, "BBB", flat...)},
	}
	write := func() string {
		rep, err := Run(cfg)
		if err != nil {
			t.Fatal(err)
		}
		var out bytes.Buffer
		if err := rep.Write(&out, false); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	if got := write(); !strings.Contains(got, "  Dividends:        not counted: no research files\n") {
		t.Errorf("with no research files:\n%s", got)
	}
	cfg.Research = map[string]*research.Data{"AAA": {Symbol: "AAA"}}
	if got := write(); !strings.Contains(got, "  Dividends:        0.00 from 0 payments, in the return; not counted for BBB, which have no research file\n") {
		t.Errorf("with one research file:\n%s", got)
	}
}
