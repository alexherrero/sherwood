package rules

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/shopspring/decimal"

	"github.com/alexherrero/sherwood/internal/config"
)

// findings start the reasons a filter gives when it read the figure and the
// stock fell short. Any other reason for failing is a gap in the data.
var findings = []string{
	"pays no dividend now", "has paid dividends for ", "cut its dividend ", "yields ", "pays out ",
	"trades at ", "returns ", "had no free cash flow ",
	"its earnings per share are not above zero", "its shareholders' equity is not above zero",
}

// Measured reports whether why, a filter's reason for failing a stock, is
// about the stock rather than about data that is missing or too old. Both
// fail the stock; a page tells them apart.
func Measured(why string) bool {
	if strings.HasPrefix(why, "has ") && strings.Contains(why, " of debt to equity, above ") {
		return true
	}
	return slices.ContainsFunc(findings, func(f string) bool { return strings.HasPrefix(why, f) })
}

// The filter rules. Each holds back a buy or an add of a stock that does not
// pass, and gives a short reason either way. A filter whose data is missing
// or stale fails: it never lets a stock through on data it does not have.

// maxDividendYears is the longest dividend record a filter may ask for. The
// long reach fetches a little more than this.
const maxDividendYears = 20

// DividendHistory passes a stock that has paid a cash dividend at least
// every 400 days, without a break, for the last Years years.
type DividendHistory struct{ Years int }

var dividendHistorySettings = []Setting{
	{Name: "years", Type: WholeNumber, Min: 1, Max: maxDividendYears, Doc: "years in a row the stock must have paid"},
}

func newDividendHistory(v *values) Rule { return DividendHistory{Years: v.whole["years"]} }

// Type returns "dividend_history".
func (DividendHistory) Type() string { return config.RuleDividendHistory }

// Kind returns KindFilter.
func (DividendHistory) Kind() Kind { return KindFilter }

// covers reports whether the dividend records reach years back from date,
// or gives the reason they do not.
func covers(in Input, years int) (bool, string) {
	r := in.Research
	date := today(in)
	if r.DividendsFrom.IsZero() {
		return false, "its dividend records have not been fetched"
	}
	if r.DividendsFrom.After(date.Add(-days(years * yearDays))) {
		return false, fmt.Sprintf("its dividend records reach back only to %s, less than %d years",
			r.DividendsFrom.Format(time.DateOnly), years)
	}
	return true, ""
}

// Pass checks the record.
func (f DividendHistory) Pass(in Input) (bool, string) {
	if in.Research == nil {
		return noData(in)
	}
	if ok, why := covers(in, f.Years); !ok {
		return false, why
	}
	paid := YearsPaid(in.Research, today(in))
	if paid < f.Years {
		if paid == 0 {
			return false, "pays no dividend now"
		}
		return false, fmt.Sprintf("has paid dividends for %d years in a row, fewer than %d", paid, f.Years)
	}
	return true, fmt.Sprintf("has paid dividends for %d years in a row", paid)
}

// DividendNoCut passes a stock whose regular dividends per share for each
// of the last Years years were no lower than the year before, each year
// counted by date back from its latest payment (see yearTotals). Special
// payments are left out (see regularDividends).
type DividendNoCut struct{ Years int }

var dividendNoCutSettings = []Setting{
	{Name: "years", Type: WholeNumber, Min: 1, Max: maxDividendYears - 1, Doc: "years back in which no year's dividends may be lower than the year before"},
}

func newDividendNoCut(v *values) Rule { return DividendNoCut{Years: v.whole["years"]} }

// Type returns "dividend_no_cut".
func (DividendNoCut) Type() string { return config.RuleDividendNoCut }

// Kind returns KindFilter.
func (DividendNoCut) Kind() Kind { return KindFilter }

// Pass compares each year's dividends with the year before.
func (f DividendNoCut) Pass(in Input) (bool, string) {
	if in.Research == nil {
		return noData(in)
	}
	if ok, why := covers(in, f.Years+1); !ok {
		return false, why
	}
	date := today(in)
	regular, special := regularDividends(in.Research.Dividends)
	totals := yearTotals(regular, in.Research.DividendsFrom, date)
	if len(totals) == 0 {
		return false, "pays no dividend now"
	}
	if len(totals) < f.Years+1 {
		return false, fmt.Sprintf("has %d years of dividends, and %d are needed to compare", len(totals), f.Years+1)
	}
	for k := range f.Years {
		if totals[k].LessThan(totals[k+1]) {
			when := "the latest year"
			if k > 0 {
				when = fmt.Sprintf("%d years back", k)
			}
			return false, fmt.Sprintf("cut its dividend %s: %s a share, down from %s", when, totals[k].String(), totals[k+1].String())
		}
	}
	why := fmt.Sprintf("has not cut its dividend in %d years", f.Years)
	// Name the special payments left out of the years compared.
	since := date.Add(-days((f.Years + 1) * yearDays))
	var left []string
	for _, d := range special {
		if d.ExDate.After(since) {
			left = append(left, fmt.Sprintf("%s a share on %s", d.Amount.String(), d.ExDate.Format(time.DateOnly)))
		}
	}
	switch len(left) {
	case 0:
	case 1:
		why += ", leaving out a special payment of " + left[0]
	default:
		why += ", leaving out special payments of " + strings.Join(left, ", ")
	}
	return true, why
}

// MinDividendYield passes a stock whose last year's dividends are at least
// Min of its latest close.
type MinDividendYield struct{ Min decimal.Decimal }

var minDividendYieldSettings = []Setting{
	{Name: "min", Type: Fraction, Doc: "least yield: the last year's dividends per share over the latest close"},
}

func newMinDividendYield(v *values) Rule { return MinDividendYield{Min: v.fraction["min"]} }

// Type returns "min_dividend_yield".
func (MinDividendYield) Type() string { return config.RuleMinDividendYield }

// Kind returns KindFilter.
func (MinDividendYield) Kind() Kind { return KindFilter }

// Pass compares dividends with Min times the close, so nothing is divided.
func (f MinDividendYield) Pass(in Input) (bool, string) {
	if in.Research == nil {
		return noData(in)
	}
	if ok, why := covers(in, 2); !ok {
		return false, why
	}
	if len(in.Bars) == 0 {
		return false, "has no close to measure a yield against"
	}
	date := today(in)
	div := TrailingDividend(in.Research, date)
	closing := in.Bars[len(in.Bars)-1].Close.Decimal()
	if div.LessThan(f.Min.Mul(closing)) {
		if div.IsZero() {
			return false, "pays no dividend now"
		}
		return false, fmt.Sprintf("yields %s, below %s", Yield(div, closing), percent(f.Min))
	}
	return true, "yields " + Yield(div, closing)
}

// Yield writes dividends over a close as a percentage to two places.
func Yield(div, closing decimal.Decimal) string {
	if !closing.IsPositive() {
		return "nothing"
	}
	return div.DivRound(closing, 6).Shift(2).Round(2).String() + "%"
}

// MaxPayoutRatio passes a stock whose last year's dividends per share are
// at most Max of its earnings per share over the last twelve months.
type MaxPayoutRatio struct{ Max decimal.Decimal }

var maxPayoutRatioSettings = []Setting{
	{Name: "max", Type: Fraction, Doc: "most of its earnings per share it may pay out in dividends"},
}

func newMaxPayoutRatio(v *values) Rule { return MaxPayoutRatio{Max: v.fraction["max"]} }

// Type returns "max_payout_ratio".
func (MaxPayoutRatio) Type() string { return config.RuleMaxPayoutRatio }

// Kind returns KindFilter.
func (MaxPayoutRatio) Kind() Kind { return KindFilter }

// Pass compares dividends with Max times earnings.
func (f MaxPayoutRatio) Pass(in Input) (bool, string) {
	fu, why := fundamentalsOf(in)
	if fu == nil {
		return false, why
	}
	if ok, why := covers(in, 2); !ok {
		return false, why
	}
	eps, why := current(in, fu.EPS, fu.Ends.EPS, "earnings per share")
	if why != "" {
		return false, why
	}
	if !eps.IsPositive() {
		return false, "its earnings per share are not above zero"
	}
	div := TrailingDividend(in.Research, today(in))
	if div.GreaterThan(f.Max.Mul(eps)) {
		return false, fmt.Sprintf("pays out %s of its earnings, above %s", PayoutRatio(div, eps), percent(f.Max))
	}
	return true, "pays out " + PayoutRatio(div, eps) + " of its earnings"
}

// PayoutRatio writes dividends over earnings as a percentage to the
// nearest whole percent.
func PayoutRatio(div, eps decimal.Decimal) string {
	return div.DivRound(eps, 6).Shift(2).Round(0).String() + "%"
}

// MaxPE passes a stock whose latest close is at most Max times its
// earnings per share over the last twelve months.
type MaxPE struct{ Max decimal.Decimal }

var maxPESettings = []Setting{
	{Name: "max", Type: Number, Doc: "highest price to earnings: the latest close over the last twelve months' earnings per share"},
}

func newMaxPE(v *values) Rule { return MaxPE{Max: v.number["max"]} }

// Type returns "max_pe".
func (MaxPE) Type() string { return config.RuleMaxPE }

// Kind returns KindFilter.
func (MaxPE) Kind() Kind { return KindFilter }

// Pass compares the close with Max times earnings.
func (f MaxPE) Pass(in Input) (bool, string) {
	fu, why := fundamentalsOf(in)
	if fu == nil {
		return false, why
	}
	eps, why := current(in, fu.EPS, fu.Ends.EPS, "earnings per share")
	if why != "" {
		return false, why
	}
	if !eps.IsPositive() {
		return false, "its earnings per share are not above zero"
	}
	if len(in.Bars) == 0 {
		return false, "has no close to measure against"
	}
	closing := in.Bars[len(in.Bars)-1].Close.Decimal()
	pe := closing.DivRound(eps, 4)
	if closing.GreaterThan(f.Max.Mul(eps)) {
		return false, fmt.Sprintf("trades at %s times earnings, above %s", pe.Round(1).String(), f.Max.String())
	}
	return true, fmt.Sprintf("trades at %s times earnings", pe.Round(1).String())
}

// MinReturnOnEquity passes a stock whose net income over the last twelve
// months is at least Min of its shareholders' equity.
type MinReturnOnEquity struct{ Min decimal.Decimal }

var minReturnOnEquitySettings = []Setting{
	{Name: "min", Type: Fraction, Doc: "least return on equity: the last twelve months' net income over shareholders' equity"},
}

func newMinReturnOnEquity(v *values) Rule { return MinReturnOnEquity{Min: v.fraction["min"]} }

// Type returns "min_return_on_equity".
func (MinReturnOnEquity) Type() string { return config.RuleMinReturnOnEquity }

// Kind returns KindFilter.
func (MinReturnOnEquity) Kind() Kind { return KindFilter }

// Pass compares net income with Min times equity.
func (f MinReturnOnEquity) Pass(in Input) (bool, string) {
	fu, why := fundamentalsOf(in)
	if fu == nil {
		return false, why
	}
	income, why := current(in, fu.NetIncome, fu.Ends.NetIncome, "net income")
	if why != "" {
		return false, why
	}
	equity, why := current(in, fu.Equity, fu.Ends.Equity, "shareholders' equity")
	if why != "" {
		return false, why
	}
	if !equity.IsPositive() {
		return false, "its shareholders' equity is not above zero"
	}
	roe := Percent(income, equity)
	if income.LessThan(f.Min.Mul(equity)) {
		return false, fmt.Sprintf("returns %s on equity, below %s", roe, percent(f.Min))
	}
	return true, "returns " + roe + " on equity"
}

// Percent writes a over b as a percentage to one place.
func Percent(a, b decimal.Decimal) string {
	if b.IsZero() {
		return "nothing"
	}
	return a.DivRound(b, 6).Shift(2).Round(1).String() + "%"
}

// MaxDebtToEquity passes a stock whose long-term debt is at most Max times
// its shareholders' equity.
type MaxDebtToEquity struct{ Max decimal.Decimal }

var maxDebtToEquitySettings = []Setting{
	{Name: "max", Type: Number, Doc: "highest long-term debt over shareholders' equity, such as 1.5"},
}

func newMaxDebtToEquity(v *values) Rule { return MaxDebtToEquity{Max: v.number["max"]} }

// Type returns "max_debt_to_equity".
func (MaxDebtToEquity) Type() string { return config.RuleMaxDebtToEquity }

// Kind returns KindFilter.
func (MaxDebtToEquity) Kind() Kind { return KindFilter }

// Pass compares debt with Max times equity.
func (f MaxDebtToEquity) Pass(in Input) (bool, string) {
	fu, why := fundamentalsOf(in)
	if fu == nil {
		return false, why
	}
	if _, why := current(in, fu.Equity, fu.Ends.Equity, "shareholders' equity"); why != "" {
		return false, why
	}
	if fu.LongTermDebt == nil {
		return false, "its filings give no long-term debt figure"
	}
	debt, why := current(in, fu.LongTermDebt, fu.Ends.LongTermDebt, "long-term debt")
	if why != "" {
		return false, why
	}
	equity := *fu.DebtRatioEquity()
	if !equity.IsPositive() {
		return false, "its shareholders' equity is not above zero"
	}
	de := debt.DivRound(equity, 4)
	if debt.GreaterThan(f.Max.Mul(equity)) {
		return false, fmt.Sprintf("has %s of debt to equity, above %s", ratio(de), f.Max.String())
	}
	return true, fmt.Sprintf("has %s of debt to equity", ratio(de))
}

// PositiveFreeCashFlow passes a stock whose free cash flow, operating cash
// flow less capital spending, was above zero in each of its last Years
// fiscal years.
type PositiveFreeCashFlow struct{ Years int }

var positiveFreeCashFlowSettings = []Setting{
	{Name: "years", Type: WholeNumber, Min: 1, Max: 10, Doc: "latest fiscal years that must each have free cash flow above zero"},
}

func newPositiveFreeCashFlow(v *values) Rule { return PositiveFreeCashFlow{Years: v.whole["years"]} }

// Type returns "positive_free_cash_flow".
func (PositiveFreeCashFlow) Type() string { return config.RulePositiveFreeCash }

// Kind returns KindFilter.
func (PositiveFreeCashFlow) Kind() Kind { return KindFilter }

// Pass checks each of the latest fiscal years.
func (f PositiveFreeCashFlow) Pass(in Input) (bool, string) {
	fu, why := fundamentalsOf(in)
	if fu == nil {
		return false, why
	}
	if len(fu.Years) < f.Years {
		return false, fmt.Sprintf("has %d fiscal years in its filings, fewer than %d", len(fu.Years), f.Years)
	}
	if last := fu.Years[len(fu.Years)-1].End; last.Before(today(in).AddDate(0, -staleYearMonths, 0)) {
		return false, fmt.Sprintf("its latest fiscal year in its filings ended %s, more than %d months ago",
			last.Format(time.DateOnly), staleYearMonths)
	}
	for _, y := range fu.Years[len(fu.Years)-f.Years:] {
		end := y.End.Format(time.DateOnly)
		if y.FreeCashFlow == nil {
			return false, "its filings give no free cash flow for the year to " + end
		}
		if !y.FreeCashFlow.IsPositive() {
			return false, "had no free cash flow in the year to " + end
		}
	}
	return true, fmt.Sprintf("had free cash flow in each of its last %d fiscal years", f.Years)
}
