package research

import (
	"sort"
	"time"

	"github.com/shopspring/decimal"

	"github.com/alexherrero/sherwood/internal/rules"
)

// Dividend is one cash dividend as the source reported it: per share on
// the ex-date's share basis.
type Dividend struct {
	ExDate time.Time
	Amount decimal.Decimal
}

// Status is the outcome of a stock's last fetch of one kind.
type Status struct {
	// Outcome is stored, not_covered or failed; empty when never fetched.
	Outcome string
	Detail  string
	// Checked is when it was last tried, Stored when it last stored.
	Checked, Stored time.Time
}

// The outcomes.
const (
	Stored     = "stored"
	NotCovered = "not_covered"
	Failed     = "failed"
)

// Data is one stock's stored research data. View gives what the rules see
// on a date. A Data is not safe for use by more than one goroutine.
type Data struct {
	Symbol    string
	Dividends []Dividend // oldest first
	Splits    []Split    // oldest first
	// DividendsFrom is the earliest date the dividend record reaches back
	// to; zero when unknown.
	DividendsFrom time.Time
	// Company is the SEC's company, or nil.
	Company *Company
	Facts   []Fact
	// SEC and Reach are the last SEC fetch's and the long dividend reach's
	// outcomes.
	SEC, Reach Status

	byFiled []Fact // Facts sorted by filing date, for View
	cachedN int
	cached  *rules.Fundamentals
}

// View is the stock's research data as known on date: dividends gone ex by
// then, split-adjusted to the latest basis, and figures from filings filed
// by then.
func (d *Data) View(date time.Time) *rules.Research {
	date = dateOnly(date)
	r := &rules.Research{DividendsFrom: d.DividendsFrom}
	for _, div := range d.Dividends {
		if dateOnly(div.ExDate).After(date) {
			break
		}
		r.Dividends = append(r.Dividends, rules.Dividend{
			ExDate: div.ExDate,
			Amount: div.Amount.DivRound(splitsAfter(d.Splits, div.ExDate), perShareDigits),
		})
	}
	r.Fundamentals = d.fundamentals(date)
	if r.Fundamentals == nil {
		r.NoFundamentals = d.noFundamentals(date)
	}
	return r
}

// AdjustedDividends is every dividend in the record, oldest first, split-
// adjusted to the latest basis as View gives them, so their amounts are
// per share of the split-adjusted bars.
func (d *Data) AdjustedDividends() []rules.Dividend {
	out := make([]rules.Dividend, 0, len(d.Dividends))
	for _, div := range d.Dividends {
		out = append(out, rules.Dividend{
			ExDate: div.ExDate,
			Amount: div.Amount.DivRound(splitsAfter(d.Splits, div.ExDate), perShareDigits),
		})
	}
	return out
}

// fundamentals computes the figures as of date, reusing the last result
// while no new filing has come in.
func (d *Data) fundamentals(date time.Time) *rules.Fundamentals {
	if len(d.Facts) == 0 {
		return nil
	}
	if d.byFiled == nil {
		d.byFiled = append([]Fact(nil), d.Facts...)
		sort.SliceStable(d.byFiled, func(i, j int) bool { return d.byFiled[i].Filed.Before(d.byFiled[j].Filed) })
		d.cachedN = -1
	}
	n := sort.Search(len(d.byFiled), func(i int) bool { return d.byFiled[i].Filed.After(date) })
	if n == 0 {
		return nil
	}
	if n != d.cachedN {
		d.cached, d.cachedN = Compute(d.byFiled[:n], d.Splits, date), n
	}
	return d.cached
}

// noFundamentals says why the stock has no figures on date.
func (d *Data) noFundamentals(date time.Time) string {
	switch {
	case len(d.Facts) > 0:
		return "no SEC figures filed by " + date.Format(time.DateOnly)
	case d.SEC.Outcome == NotCovered:
		return "no SEC figures: " + d.SEC.Detail
	case d.SEC.Outcome == Failed:
		return "fetching its SEC figures failed: " + d.SEC.Detail
	}
	return "its SEC figures have not been fetched"
}
