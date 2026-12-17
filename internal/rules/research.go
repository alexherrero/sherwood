package rules

import (
	"fmt"
	"time"

	"github.com/shopspring/decimal"
)

// Research is what the filter rules read about a stock: its dividends and
// its company's figures from SEC filings, as known on the trading date. The
// rule runner and the back-tester build it (package research) from stored
// data, using only dividends that went ex, and filings filed, on or before
// that date.
type Research struct {
	// Dividends are the cash dividends that went ex on or before the
	// trading date, oldest first, each per share on the bars' basis.
	Dividends []Dividend
	// DividendsFrom is the earliest date the dividend records cover: a
	// stock that paid nothing since then really paid nothing. Zero means
	// the records' reach is unknown, and every dividend filter fails.
	DividendsFrom time.Time
	// Fundamentals is nil when there are none; NoFundamentals says why.
	Fundamentals   *Fundamentals
	NoFundamentals string
}

// Dividend is one cash dividend.
type Dividend struct {
	ExDate time.Time
	// Amount is cash per share on the bars' basis: split-adjusted like the
	// prices.
	Amount decimal.Decimal
}

// Fundamentals are a company's figures from its SEC filings as known on the
// trading date. A figure the filings do not give is nil.
type Fundamentals struct {
	// PeriodEnd is the end of the latest period the figures cover.
	PeriodEnd time.Time
	// Filed is the newest filing date the figures rest on.
	Filed time.Time
	// The last twelve months: the latest annual report plus the latest
	// year-to-date quarter, less the same year-to-date a year before.
	Revenue, NetIncome, GrossProfit, OperatingIncome *decimal.Decimal
	OperatingCashFlow, CapitalSpending, FreeCashFlow *decimal.Decimal
	// EPS is diluted earnings per share over the last twelve months, on the
	// bars' basis.
	EPS *decimal.Decimal
	// Equity and LongTermDebt are balance-sheet values at the latest
	// balance-sheet date.
	Equity, LongTermDebt *decimal.Decimal
	// SharesOutstanding is the latest count on a filing's cover.
	SharesOutstanding *decimal.Decimal
	// Years are the fiscal years, oldest first, at most ten.
	Years []FiscalYear
}

// FiscalYear is one fiscal year's figures from its annual report.
type FiscalYear struct {
	// End is the last day of the fiscal year.
	End                                              time.Time
	Revenue, NetIncome, EPS                          *decimal.Decimal
	OperatingCashFlow, CapitalSpending, FreeCashFlow *decimal.Decimal
}

// staleAfterMonths is how old the latest period may be before a stock's
// figures no longer count.
const staleAfterMonths = 15

// recentDays is the longest gap between dividends that still counts as
// paying without a break: a year and a few weeks, so an annual payer whose
// date drifts is not taken for one that stopped.
const recentDays = 400

// yearDays is how many days a year counts for in dividend checks.
const yearDays = 365

func days(n int) time.Duration { return time.Duration(n) * 24 * time.Hour }

// today is the trading date being decided: the last bar's date, or zero
// with no bars.
func today(in Input) time.Time {
	if len(in.Bars) == 0 {
		return time.Time{}
	}
	return in.Bars[len(in.Bars)-1].Date
}

// paysPerYear is how many dividends a year the stock pays: the number in
// the two years to date, halved and taken to the nearest of 1, 2, 4 or 12,
// so a payment that drifts across the two-year edge, or one extra special
// payment, does not change it. It is 0 when nothing was paid in two years.
func paysPerYear(divs []Dividend, date time.Time) int {
	n := 0
	for _, d := range divs {
		if date.Sub(d.ExDate) < days(2*yearDays) {
			n++
		}
	}
	if n == 0 {
		return 0
	}
	best, gap := 1, -1
	for _, f := range []int{1, 2, 4, 12} {
		g := abs(2*f - n) // compares f with n/2, doubled to stay whole
		if gap < 0 || g < gap {
			best, gap = f, g
		}
	}
	return best
}

func abs(n int) int {
	if n < 0 {
		return -n
	}
	return n
}

// paying reports whether the latest dividend went ex within recentDays of
// date.
func paying(divs []Dividend, date time.Time) bool {
	return len(divs) > 0 && date.Sub(divs[len(divs)-1].ExDate) <= days(recentDays)
}

// yearTotals are the stock's dividends per share a year at a time, newest
// first: the latest paysPerYear payments, the ones before them, and so on,
// for as many whole years as the records hold. Counting payments rather
// than calendar days keeps a payment that drifts by a few days from
// landing in the wrong year.
func yearTotals(divs []Dividend, date time.Time) []decimal.Decimal {
	f := paysPerYear(divs, date)
	if f == 0 || !paying(divs, date) {
		return nil
	}
	var out []decimal.Decimal
	for end := len(divs); end-f >= 0; end -= f {
		sum := decimal.Zero
		for _, d := range divs[end-f : end] {
			sum = sum.Add(d.Amount)
		}
		out = append(out, sum)
	}
	return out
}

// TrailingDividend is the stock's dividends per share over the last year,
// counted as its latest year's worth of payments, or zero when it has paid
// nothing within recentDays.
func TrailingDividend(r *Research, date time.Time) decimal.Decimal {
	if r == nil {
		return decimal.Zero
	}
	t := yearTotals(r.Dividends, date)
	if len(t) == 0 {
		return decimal.Zero
	}
	return t[0]
}

// YearsPaid is how many years in a row, to date, the stock has paid a
// dividend at least every recentDays, counted from the first of those
// payments; 0 when it is not paying now.
func YearsPaid(r *Research, date time.Time) int {
	if r == nil || !paying(r.Dividends, date) {
		return 0
	}
	divs := r.Dividends
	start := divs[len(divs)-1].ExDate
	for i := len(divs) - 1; i > 0; i-- {
		if divs[i].ExDate.Sub(divs[i-1].ExDate) > days(recentDays) {
			break
		}
		start = divs[i-1].ExDate
	}
	return int(date.Sub(start) / days(yearDays))
}

// noData is the reason a filter gives when the stock has no research data.
func noData(in Input) (bool, string) {
	return false, "no research data for " + in.Symbol
}

// fundamentalsOf returns the stock's figures, or the reason a filter fails
// without them: none, or ending more than staleAfterMonths before date.
func fundamentalsOf(in Input) (*Fundamentals, string) {
	r := in.Research
	if r == nil {
		return nil, "no research data for " + in.Symbol
	}
	f := r.Fundamentals
	if f == nil {
		why := r.NoFundamentals
		if why == "" {
			why = "no SEC figures"
		}
		return nil, why
	}
	date := today(in)
	if f.PeriodEnd.Before(date.AddDate(0, -staleAfterMonths, 0)) {
		return nil, fmt.Sprintf("its SEC figures end on %s, more than %d months ago",
			f.PeriodEnd.Format(time.DateOnly), staleAfterMonths)
	}
	return f, ""
}

// ratio writes a decimal to at most two places for a reason.
func ratio(d decimal.Decimal) string { return d.Round(2).String() }
