package rules

import (
	"fmt"
	"slices"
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
	// Equity is the latest balance sheet's. LongTermDebt is the latest
	// balance sheet's that gives it: many companies give their debt only in
	// the annual report, so it can be older than Equity.
	Equity, LongTermDebt *decimal.Decimal
	// EquityAtDebt is the equity on LongTermDebt's date, for the debt to
	// equity ratio: nil when that balance sheet gives no equity.
	EquityAtDebt *decimal.Decimal
	// SharesOutstanding is the latest count on a filing's cover.
	SharesOutstanding *decimal.Decimal
	// Years are the fiscal years, oldest first, at most ten.
	Years []FiscalYear
	// Ends gives the end of the period each figure above covers. A company
	// can stop tagging one figure while it goes on filing the rest, so a
	// filter checks the age of each figure it reads, not only PeriodEnd's.
	Ends FigureEnds
}

// FigureEnds is the end of the period each of a Fundamentals' figures
// covers: the last day of its twelve months, or its balance-sheet date.
// Zero where the figure is nil.
type FigureEnds struct {
	Revenue, NetIncome, GrossProfit, OperatingIncome time.Time
	OperatingCashFlow, CapitalSpending, EPS          time.Time
	Equity, LongTermDebt, SharesOutstanding          time.Time
}

// DebtRatioEquity is the equity to set LongTermDebt against: the equity on
// the debt's own date where the filing gives it, the latest otherwise.
func (f *Fundamentals) DebtRatioEquity() *decimal.Decimal {
	if f.EquityAtDebt != nil {
		return f.EquityAtDebt
	}
	return f.Equity
}

// FiscalYear is one fiscal year's figures from its annual report.
type FiscalYear struct {
	// End is the last day of the fiscal year.
	End                                              time.Time
	Revenue, NetIncome, EPS                          *decimal.Decimal
	OperatingCashFlow, CapitalSpending, FreeCashFlow *decimal.Decimal
}

// staleAfterMonths is how old a figure's period may be before it no longer
// counts.
const staleAfterMonths = 15

// staleYearMonths is how old the latest fiscal year's end may be before the
// per-year figures no longer count: a year, plus the three months a company
// has to file its annual report, plus some slack.
const staleYearMonths = 18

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

// usualGap is the stock's usual time between dividends: the median gap
// between the payments of the two years to date, and the one before them,
// so one special payment or a drifting date does not change it. It is a
// year with fewer than two payments to measure.
func usualGap(divs []Dividend, date time.Time) time.Duration {
	var gaps []time.Duration
	for i := len(divs) - 1; i > 0; i-- {
		if date.Sub(divs[i].ExDate) >= days(2*yearDays) {
			break
		}
		gaps = append(gaps, divs[i].ExDate.Sub(divs[i-1].ExDate))
	}
	if len(gaps) == 0 {
		return days(yearDays)
	}
	slices.Sort(gaps)
	g := gaps[len(gaps)/2]
	return min(max(g, days(7)), days(yearDays))
}

// paying reports whether the latest dividend went ex within recentDays of
// date.
func paying(divs []Dividend, date time.Time) bool {
	return len(divs) > 0 && date.Sub(divs[len(divs)-1].ExDate) <= days(recentDays)
}

// regularDividends splits a stock's dividends into its regular payments and
// its special ones. A payment is special when it is an extra one off the
// stock's schedule: more than twice the median of the other payments that
// went ex within recentDays before or after it, and closer to its nearest
// payment than half the median gap between those others. Both are needed:
// a company that moves from two payments a year to four smaller ones pays
// its last large ones on its old schedule, so they stay regular and the
// cut still shows. A special paid on the same day as a regular payment and
// reported as one amount cannot be told apart, and counts as regular.
func regularDividends(divs []Dividend) (regular, special []Dividend) {
	for i, d := range divs {
		var amounts []decimal.Decimal
		var dates []time.Time
		for j, o := range divs {
			if j != i && absDuration(o.ExDate.Sub(d.ExDate)) <= days(recentDays) {
				amounts, dates = append(amounts, o.Amount), append(dates, o.ExDate)
			}
		}
		if isSpecial(d, i, divs, amounts, dates) {
			special = append(special, d)
		} else {
			regular = append(regular, d)
		}
	}
	return regular, special
}

// isSpecial applies regularDividends' test to divs[i], given the amounts
// and dates of the other payments near it, in date order.
func isSpecial(d Dividend, i int, divs []Dividend, amounts []decimal.Decimal, dates []time.Time) bool {
	if len(amounts) < 2 {
		return false
	}
	slices.SortFunc(amounts, decimal.Decimal.Cmp)
	// The upper of the two middle amounts, so an even split leans toward
	// calling the payment regular.
	if !d.Amount.GreaterThan(amounts[len(amounts)/2].Mul(decimal.NewFromInt(2))) {
		return false
	}
	gaps := make([]time.Duration, 0, len(dates)-1)
	for k := 1; k < len(dates); k++ {
		gaps = append(gaps, dates[k].Sub(dates[k-1]))
	}
	slices.Sort(gaps)
	usual := gaps[len(gaps)/2]
	nearest := time.Duration(1<<63 - 1)
	if i > 0 {
		nearest = d.ExDate.Sub(divs[i-1].ExDate)
	}
	if i+1 < len(divs) {
		nearest = min(nearest, divs[i+1].ExDate.Sub(d.ExDate))
	}
	return nearest < usual/2
}

func absDuration(d time.Duration) time.Duration {
	if d < 0 {
		return -d
	}
	return d
}

// yearTotals are the stock's dividends per share a year at a time, newest
// first, by date: the year to half a usual gap after the latest payment,
// the year before that, and so on. Counting by date catches a cut that
// comes with a change of schedule, such as two payments a year becoming
// four smaller ones; the half-gap margin keeps a payment whose date drifts
// by less than that in its own year. Only years that start on or after
// from, where the records are complete, are given.
//
// Every payment given counts in its year: dividend_no_cut gives only the
// regular ones (see regularDividends), so a special payment does not make
// the year after it look like a cut.
func yearTotals(divs []Dividend, from, date time.Time) []decimal.Decimal {
	if !paying(divs, date) {
		return nil
	}
	gap := usualGap(divs, date)
	top := divs[len(divs)-1].ExDate.Add(gap / 2)
	// A year counts only where the records are complete, and not before
	// the first payment they hold, less a gap.
	first := divs[0].ExDate.Add(-gap)
	var out []decimal.Decimal
	for {
		bottom := top.Add(-days(yearDays))
		if bottom.Before(from) || bottom.Before(first) {
			return out
		}
		sum := decimal.Zero
		for _, d := range divs {
			if d.ExDate.After(bottom) && !d.ExDate.After(top) {
				sum = sum.Add(d.Amount)
			}
		}
		out = append(out, sum)
		top = bottom
	}
}

// TrailingDividend is the stock's dividends per share over the latest
// year, the first of yearTotals, or zero when it has paid nothing within
// recentDays.
func TrailingDividend(r *Research, date time.Time) decimal.Decimal {
	if r == nil {
		return decimal.Zero
	}
	t := yearTotals(r.Dividends, time.Time{}, date)
	if len(t) == 0 {
		return decimal.Zero
	}
	return t[0]
}

// DividendYear is a stock's dividends per share over the past year, set out
// for a page. The filter rules read TrailingDividend instead, which counts
// special payments.
type DividendYear struct {
	// Regular is the year's payments without the special ones (see
	// regularDividends), and Special those of the past year.
	Regular, Special decimal.Decimal
	// New is true when the stock pays now but has done so for under a year,
	// so there is no year to add up.
	New bool
	// Low and High are the least and the most of its regular payments within
	// recentDays, and Payments how many its record holds.
	Low, High decimal.Decimal
	Payments  int
}

// Uneven reports whether the year's payments say little about the next: one
// is over twice another, so it may be a one-off that regularDividends could
// not tell apart, or there is only one on record.
func (d DividendYear) Uneven() bool {
	return d.Payments == 1 || d.High.GreaterThan(d.Low.Mul(decimal.NewFromInt(2)))
}

// PastDividends sets out r's dividends for the year to date.
func PastDividends(r *Research, date time.Time) DividendYear {
	var out DividendYear
	if r == nil {
		return out
	}
	regular, special := regularDividends(r.Dividends)
	for _, d := range special {
		if date.Sub(d.ExDate) < days(yearDays) {
			out.Special = out.Special.Add(d.Amount)
		}
	}
	if !paying(regular, date) {
		return out
	}
	out.Payments = len(regular)
	for i := len(regular) - 1; i >= 0 && date.Sub(regular[i].ExDate) <= days(recentDays); i-- {
		a := regular[i].Amount
		if out.High.IsZero() || a.LessThan(out.Low) {
			out.Low = a
		}
		out.High = decimal.Max(out.High, a)
	}
	if t := yearTotals(regular, time.Time{}, date); len(t) > 0 {
		out.Regular = t[0]
	} else {
		out.New = true
	}
	return out
}

// DividendCut looks for a year of the last years whose regular dividends came
// to at least a hundredth less than the year before, and returns both sums.
// Smaller drops are left out: payments adjusted for a split are rounded.
// DividendNoCut allows no drop at all.
func DividendCut(r *Research, date time.Time, years int) (now, before decimal.Decimal, cut bool) {
	if r == nil || r.DividendsFrom.IsZero() {
		return now, before, false
	}
	regular, _ := regularDividends(r.Dividends)
	totals := yearTotals(regular, r.DividendsFrom, date)
	kept := decimal.RequireFromString("0.99")
	for k := 0; k < years && k+1 < len(totals); k++ {
		if totals[k+1].IsPositive() && totals[k].LessThanOrEqual(totals[k+1].Mul(kept)) {
			return totals[k], totals[k+1], true
		}
	}
	return now, before, false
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

// current returns a figure a filter reads, or the reason it fails: the
// filings do not give it, or its period ended more than staleAfterMonths
// before the trading date. what names the figure for the reason.
func current(in Input, v *decimal.Decimal, end time.Time, what string) (decimal.Decimal, string) {
	if v == nil {
		return decimal.Decimal{}, "its filings give no " + what
	}
	if end.Before(today(in).AddDate(0, -staleAfterMonths, 0)) {
		return decimal.Decimal{}, fmt.Sprintf("its latest %s is for a period ending %s, more than %d months ago",
			what, end.Format(time.DateOnly), staleAfterMonths)
	}
	return *v, ""
}

// ratio writes a decimal to at most two places for a reason.
func ratio(d decimal.Decimal) string { return d.Round(2).String() }
