package web

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/shopspring/decimal"

	"github.com/alexherrero/sherwood/internal/coins"
	"github.com/alexherrero/sherwood/internal/config"
	"github.com/alexherrero/sherwood/internal/research"
	"github.com/alexherrero/sherwood/internal/rules"
)

// The case for a stock: how it does on a strategy's own tests, its key
// figures, and which of those speak for it or against it. Sherwood works all
// of it out from the dividends, prices and SEC filings it fetched itself, the
// same data the rules read. No AI has a part in it.
//
// It is reading material. Nothing here decides an order: the tests are the
// strategy's own filter rules run again, and the yardsticks below are only for
// this page.

// Yardsticks for a figure the strategy does not test itself. Between the two
// of a pair a figure is shown and not judged.
var (
	yardGrowth      = decimal.RequireFromString("0.05") // sales or earnings, over a year
	yardMargin      = decimal.RequireFromString("0.15")
	yardThinMargin  = decimal.RequireFromString("0.05")
	yardEquity      = decimal.RequireFromString("0.15")
	yardWeakEquity  = decimal.RequireFromString("0.10")
	yardDebt        = decimal.RequireFromString("0.5")
	yardHighDebt    = decimal.RequireFromString("1.5")
	yardLowPE       = decimal.RequireFromString("15")
	yardHighPE      = decimal.RequireFromString("25")
	yardYield       = decimal.RequireFromString("0.025")
	yardHighPayout  = decimal.RequireFromString("0.80")
	yardCashYears   = 5
	yardUncutYears  = 5
	yardCloseLimits = decimal.RequireFromString("0.10") // how near a strategy's limit counts as close
)

// yardstickWords says how the figures are judged, for More info.
func yardstickWords() string {
	pct := func(d decimal.Decimal) string { return d.Shift(2).String() + "%" }
	return fmt.Sprintf("A strategy's own limits come first. A figure it doesn't test counts in the stock's favor when sales or earnings grew at least %s in a year, "+
		"profit is at least %s of sales, return on equity at least %s without heavy debt behind it, long-term debt at most %s times equity, the price at most %s times earnings, "+
		"the dividend yield at least %s, or free cash flow above zero %d years running. It's worth weighing when sales or earnings fell, "+
		"profit is under %s of sales, return on equity under %s, debt over %s times equity, the price over %s times earnings, dividends over %s of earnings, "+
		"or a dividend was cut in the past %d years. Anything between is shown and not judged.",
		pct(yardGrowth), pct(yardMargin), pct(yardEquity), yardDebt, yardLowPE, pct(yardYield), yardCashYears,
		pct(yardThinMargin), pct(yardWeakEquity), yardHighDebt, yardHighPE, pct(yardHighPayout), yardUncutYears)
}

// stockCase is the case for one stock, for one strategy or, with no Strategy,
// on its figures alone.
type stockCase struct {
	Strategy string
	// Tests are the strategy's own, and Words sums them up; both are empty
	// for a strategy that tests no figures.
	Tests []caseTest
	Words string
	// Figures are the key ones, each only when known.
	Figures []factLine
	// For and Weigh are the figures in the stock's favor and those to weigh,
	// each a sentence. A figure in Tests is left out unless it is near its
	// limit.
	For, Weigh []string
	// Note is something the figures leave out, or "".
	Note string
	// Gist is the few figures to show before a tap, and Tally how many stand
	// for and against.
	Gist, Tally string
	// None is why there are no company figures, or "".
	None string
	// Basis says what the figures rest on.
	Basis string
	// Yardsticks says how the figures are judged.
	Yardsticks string
}

// caseTest is one of a strategy's tests: its name, how the stock does and, for
// one it passes, what the strategy asks.
type caseTest struct {
	Name, Got, Need string
	Outcome         string
	Badge           string
}

// stockFigures is a stock's figures as known at its latest close. A figure
// that is missing, too old or cannot be worked out is nil.
type stockFigures struct {
	in   rules.Input
	pe   *decimal.Decimal
	roe  *decimal.Decimal
	debt *decimal.Decimal
	// yield is zero for a stock that pays nothing, and nil when its record is
	// not known.
	yield, payout          *decimal.Decimal
	salesGrowth, epsGrowth *decimal.Decimal
	margin, freeCash       *decimal.Decimal
	cashYears              int // fiscal years in a row with free cash flow, back from the latest
	lastCash               *decimal.Decimal
	// dividends is the past year's payments. yield and payout count its
	// regular ones; ruleYield and rulePayout count them all, as the rules do.
	dividends             rules.DividendYear
	ruleYield, rulePayout *decimal.Decimal
	yearTo                string // the latest fiscal year's last month
	// loss is no earnings per share or no net income, and noProfit the latter.
	loss, noProfit, noEquity, checked bool
	none                              string
	closeDate, periodEnd              time.Time
}

// figuresFor reads the figures of each stock with a stored close. Coins have
// none.
func figuresFor(ctx context.Context, tx *sql.Tx, symbols []string) (map[string]*stockFigures, error) {
	out := map[string]*stockFigures{}
	for _, sym := range symbols {
		if _, done := out[sym]; done || coins.IsSymbol(sym) {
			continue
		}
		bar, checked, err := latestBar(ctx, tx, sym)
		if err != nil {
			return nil, err
		}
		if bar == nil {
			continue
		}
		data, err := research.Load(ctx, tx, bar.primary, []string{sym})
		if err != nil {
			return nil, err
		}
		out[sym] = figuresOf(sym, *bar, checked, data[sym].View(bar.date))
	}
	return out, nil
}

// figuresOf works out the figures from a stock's research and its close.
func figuresOf(sym string, bar storedBar, checked bool, r *rules.Research) *stockFigures {
	f := &stockFigures{checked: checked, closeDate: bar.date, in: rules.Input{Symbol: sym, Research: r,
		Bars: []rules.Bar{{Date: bar.date, High: bar.close, Low: bar.close, Close: bar.close}}}}
	price := bar.close.Decimal()
	over := func(a, b *decimal.Decimal) *decimal.Decimal {
		if a == nil || b == nil || !b.IsPositive() {
			return nil
		}
		v := a.DivRound(*b, 6)
		return &v
	}
	var paid, allPaid *decimal.Decimal
	if !r.DividendsFrom.IsZero() {
		f.dividends = rules.PastDividends(r, bar.date)
		all := rules.TrailingDividend(r, bar.date)
		allPaid = &all
		f.ruleYield = over(allPaid, &price)
		if !f.dividends.New {
			paid = &f.dividends.Regular
			f.yield = over(paid, &price)
		}
	}

	fu := r.Fundamentals
	if fu == nil {
		f.none = sentence(r.NoFundamentals)
		return f
	}
	oldest := bar.date.AddDate(0, -fitResultsMonths, 0)
	if fu.PeriodEnd.Before(oldest) {
		f.none = "Its latest SEC figures are for a period that ended " + dateOnly(fu.PeriodEnd) + ", too long ago to use."
		return f
	}
	f.periodEnd = fu.PeriodEnd
	fresh := func(v *decimal.Decimal, end time.Time) *decimal.Decimal {
		if end.Before(oldest) {
			return nil
		}
		return v
	}
	eps, income := fresh(fu.EPS, fu.Ends.EPS), fresh(fu.NetIncome, fu.Ends.NetIncome)
	equity, debt := fresh(fu.Equity, fu.Ends.Equity), fresh(fu.LongTermDebt, fu.Ends.LongTermDebt)
	f.noProfit = income != nil && !income.IsPositive()
	f.loss = f.noProfit || eps != nil && !eps.IsPositive()
	f.noEquity = equity != nil && !equity.IsPositive()
	f.pe = over(&price, eps)
	f.roe = over(income, equity)
	if equity != nil {
		f.debt = over(debt, fu.DebtRatioEquity())
	}
	f.payout, f.rulePayout = over(paid, eps), over(allPaid, eps)
	f.margin = over(income, fresh(fu.Revenue, fu.Ends.Revenue))
	if !fu.Ends.OperatingCashFlow.Before(oldest) && !fu.Ends.CapitalSpending.Before(oldest) {
		f.freeCash = fu.FreeCashFlow
	}

	years := fiscalYears(fu.Years)
	n := len(years)
	if n == 0 || years[n-1].End.Before(bar.date.AddDate(0, -fitYearMonths, 0)) {
		return f
	}
	last := years[n-1]
	f.lastCash, f.yearTo = last.FreeCashFlow, last.End.UTC().Format("Jan 2006")
	for i := n - 1; i >= 0 && years[i].FreeCashFlow != nil && years[i].FreeCashFlow.IsPositive(); i-- {
		if i < n-1 && !yearApart(years[i], years[i+1]) {
			break
		}
		f.cashYears++
	}
	if n > 1 && yearApart(years[n-2], last) {
		f.salesGrowth = growth(years[n-2].Revenue, last.Revenue)
		f.epsGrowth = growth(years[n-2].EPS, last.EPS)
	}
	return f
}

// fiscalYears picks a company's fiscal years, oldest first, from its
// twelve-month figures. Some companies report the twelve months to each
// quarter too, often for cash and net income alone, and those overlap. It
// goes back a year at a time from the latest period with sales or earnings
// per share.
func fiscalYears(all []rules.FiscalYear) []rules.FiscalYear {
	i := len(all) - 1
	for i >= 0 && all[i].Revenue == nil && all[i].EPS == nil {
		i--
	}
	if i < 0 {
		i = len(all) - 1
	}
	var out []rules.FiscalYear
	for ; i >= 0; i-- {
		if len(out) == 0 || out[len(out)-1].End.Sub(all[i].End) > shortestYear {
			out = append(out, all[i])
		}
	}
	slices.Reverse(out)
	return out
}

// A fiscal year ends 52 or 53 weeks after the one before. A longer gap is a
// missing year or a changed one, with no year's growth in it.
const (
	shortestYear = 350 * 24 * time.Hour
	longestYear  = 380 * 24 * time.Hour
)

func yearApart(before, after rules.FiscalYear) bool {
	gap := after.End.Sub(before.End)
	return gap > shortestYear && gap < longestYear
}

// growth is the change from a to b as a share of a, or nil when either is
// missing or a is not above zero.
func growth(a, b *decimal.Decimal) *decimal.Decimal {
	if a == nil || b == nil || !a.IsPositive() {
		return nil
	}
	v := b.Sub(*a).DivRound(*a, 6)
	return &v
}

// caseFor makes the case from f, against def's tests when def is not nil.
func caseFor(f *stockFigures, def *config.StrategyDef) *stockCase {
	if f == nil {
		return nil
	}
	v := &stockCase{None: f.none, Yardsticks: yardstickWords()}
	v.Basis = "From the close of " + day(f.closeDate)
	if !f.checked {
		v.Basis += ", which has not been cross-checked"
	}
	if !f.periodEnd.IsZero() {
		v.Basis += ", and SEC filings for results to " + dateOnly(f.periodEnd)
	}
	v.Basis += ". Sherwood worked these out itself. It can't see the news or what comes next."

	tested := map[string]string{}
	if def != nil {
		v.Strategy = def.Name
		v.test(f, def, tested)
	}
	v.payments(f, tested)
	v.judge(f, tested)
	v.list(f, tested)
	return v
}

// payments says what the yield and payout leave out, and when a past year's
// dividends say little about the next. It is worth weighing for a strategy
// that tests them, and a note otherwise.
func (v *stockCase) payments(f *stockFigures, tested map[string]string) {
	d, notes := f.dividends, []string(nil)
	counts := tested[config.RuleMinDividendYield] != "" || tested[config.RuleMaxPayoutRatio] != ""
	if d.Special.IsPositive() {
		notes = append(notes, "It also paid a one-off dividend of "+perShare(d.Special)+" a share in the past year, which these figures leave out.")
		differ := func(a, b *decimal.Decimal) bool { return a != nil && b != nil && !a.Equal(*b) }
		if tested[config.RuleMinDividendYield] != "" && differ(f.ruleYield, f.yield) {
			v.Weigh = append(v.Weigh, fmt.Sprintf("The %s yield it was tested on counts a one-off payment of %s a share. Without that it yields %s.",
				yieldWords(*f.ruleYield), perShare(d.Special), yieldWords(*f.yield)))
		}
		if tested[config.RuleMaxPayoutRatio] != "" && differ(f.rulePayout, f.payout) {
			v.Weigh = append(v.Weigh, fmt.Sprintf("The %s payout it was tested on counts a one-off payment of %s a share. Without that it pays out %s.",
				whole(*f.rulePayout), perShare(d.Special), whole(*f.payout)))
		}
	}
	switch {
	case d.New:
		notes = append(notes, "It has paid dividends for less than a year, so its yield isn't known yet.")
	case d.Uneven():
		words := fmt.Sprintf("Its dividends over the past year ran from %s to %s a share, so its yield may not repeat.", perShare(d.Low), perShare(d.High))
		if d.Payments == 1 {
			words = fmt.Sprintf("It has only one dividend on record, of %s a share, so its yield may not repeat.", perShare(d.High))
		}
		if counts {
			v.Weigh = append(v.Weigh, words)
		} else {
			notes = append(notes, words)
		}
	}
	v.Note = strings.Join(notes, " ")
}

// test runs def's filter rules on the stock, and notes how each went in
// tested.
func (v *stockCase) test(f *stockFigures, def *config.StrategyDef, tested map[string]string) {
	failed, unknown := 0, 0
	for _, entry := range def.Rules {
		rule, err := rules.Parse(entry)
		if err != nil {
			continue // sherwood refuses to start on a rule that does not parse
		}
		filter, ok := rule.(rules.FilterRule)
		if !ok {
			continue
		}
		t, near := f.test(filter)
		tested[filter.Type()] = t.Outcome
		switch t.Outcome {
		case fitFailed:
			failed++
		case fitUnknown:
			unknown++
		}
		v.Tests = append(v.Tests, t)
		if near != "" {
			v.Weigh = append(v.Weigh, near)
		}
	}
	if len(v.Tests) > 0 {
		v.Words = fitWords(len(v.Tests), failed, unknown)
	}
}

// test runs one filter rule. The second result is a sentence when the stock
// passes with its figure close to the limit, or "".
func (f *stockFigures) test(filter rules.FilterRule) (caseTest, string) {
	one, hundred := decimal.NewFromInt(1), decimal.NewFromInt(100)
	tighter, looser := one.Sub(yardCloseLimits), one.Add(yardCloseLimits)
	t := caseTest{Name: capital(strings.ReplaceAll(filter.Type(), "_", " "))}
	ok, why := filter.Pass(f.in)
	t.Got = capital(why)

	// A rule with a figure and a limit shows both, short enough to scan. The
	// others, and one that could not be measured, keep the rule's own words.
	figure := func(name, bound string, value *decimal.Decimal, limit decimal.Decimal, scale decimal.Decimal, places int32, unit string) string {
		t.Name = name
		limit = limit.Mul(scale)
		words := limit.String()
		if unit == "%" {
			words += unit
		}
		if value != nil && (ok || rules.Measured(why)) {
			t.Got, t.Need = against(value.Mul(scale), limit, places)+unit, bound+" "+words
		}
		return words
	}
	// strict is the same rule with its limit drawn in.
	strict, limit := rules.FilterRule(nil), ""
	switch r := filter.(type) {
	case rules.DividendHistory:
		t.Name = "Dividend record"
		if ok {
			t.Got, t.Need = yearsWords(rules.YearsPaid(f.in.Research, f.closeDate))+" running", fmt.Sprintf("at least %d", r.Years)
		}
	case rules.DividendNoCut:
		t.Name = "No dividend cut"
	case rules.MinDividendYield:
		value := f.ruleYield
		if value != nil && value.IsZero() {
			value = nil // the rule says it pays nothing
		}
		limit = figure("Dividend yield", "at least", value, r.Min, hundred, 2, "%")
		strict = rules.MinDividendYield{Min: r.Min.Mul(looser)}
	case rules.MaxPayoutRatio:
		limit = figure("Payout ratio", "at most", f.rulePayout, r.Max, hundred, 0, "%")
		strict = rules.MaxPayoutRatio{Max: r.Max.Mul(tighter)}
	case rules.MaxPE:
		limit = figure("Price to earnings", "at most", f.pe, r.Max, one, 1, "")
		strict = rules.MaxPE{Max: r.Max.Mul(tighter)}
	case rules.MinReturnOnEquity:
		limit = figure("Return on equity", "at least", f.roe, r.Min, hundred, 1, "%")
		strict = rules.MinReturnOnEquity{Min: r.Min.Mul(looser)}
	case rules.MaxDebtToEquity:
		limit = figure("Debt to equity", "at most", f.debt, r.Max, one, 2, "×")
		strict = rules.MaxDebtToEquity{Max: r.Max.Mul(tighter)}
	case rules.PositiveFreeCashFlow:
		t.Name = "Free cash flow"
		// The rule may have read overlapping periods (see fiscalYears).
		if ok && f.cashYears >= r.Years {
			t.Got, t.Need = yearsWords(f.cashYears)+" above zero", fmt.Sprint(r.Years)
		}
	}

	switch {
	case ok:
		t.Outcome, t.Badge = fitPassed, "badge--passed"
	case !rules.Measured(why):
		t.Outcome = fitUnknown
	case f.dividends.New && f.ruleYield != nil && f.ruleYield.IsZero() && strings.HasPrefix(why, "pays no dividend"):
		// It does pay; the rule needs a full year to add up.
		t.Outcome, t.Got = fitUnknown, "Has paid dividends for less than a year"
	default:
		t.Outcome, t.Badge = fitFailed, "badge--blocked"
	}
	if ok && strict != nil {
		if clear, _ := strict.Pass(f.in); !clear {
			return t, fmt.Sprintf("Its %s of %s is close to the strategy's limit of %s.", strings.ToLower(t.Name), t.Got, limit)
		}
	}
	return t, ""
}

// against rounds v to places, or to as many more as it takes to show which
// side of limit it is on.
func against(v, limit decimal.Decimal, places int32) string {
	r := v.Round(places)
	for !v.Equal(limit) && r.Equal(limit) && places < 6 {
		places++
		r = v.Round(places)
	}
	return strings.Replace(r.String(), "-", "−", 1)
}

// yearsWords writes a number of years, such as "1 year".
func yearsWords(n int) string {
	if n == 1 {
		return "1 year"
	}
	return fmt.Sprintf("%d years", n)
}

// judge sorts the figures the strategy does not test into For and Weigh.
func (v *stockCase) judge(f *stockFigures, tested map[string]string) {
	good := func(format string, args ...any) { v.For = append(v.For, fmt.Sprintf(format, args...)) }
	weigh := func(format string, args ...any) { v.Weigh = append(v.Weigh, fmt.Sprintf(format, args...)) }

	// A change too small to show is no change.
	moved := func(g decimal.Decimal) bool { return !g.Round(3).IsZero() }
	if g := f.salesGrowth; g != nil && moved(*g) {
		switch {
		case g.Cmp(yardGrowth) >= 0:
			good("Sales grew %s in the year to %s.", share(*g), f.yearTo)
		case g.IsNegative():
			weigh("Sales fell %s in the year to %s.", share(g.Abs()), f.yearTo)
		}
	}
	switch g := f.epsGrowth; {
	case f.loss && (tested[config.RuleMaxPE] == fitFailed || tested[config.RuleMaxPayoutRatio] == fitFailed):
		// The failed test says so.
	case f.noProfit:
		weigh("It made no profit over its last twelve months.")
	case f.loss:
		weigh("It had no earnings per share over its last twelve months.")
	case g != nil && moved(*g):
		switch {
		case g.Cmp(yardGrowth) >= 0:
			good("Earnings per share grew %s in the year to %s.", share(*g), f.yearTo)
		case g.IsNegative():
			weigh("Earnings per share fell %s in the year to %s.", share(g.Abs()), f.yearTo)
		}
	}
	if m := f.margin; m != nil && !f.loss {
		switch {
		case m.Cmp(yardMargin) >= 0:
			good("It keeps %s of its sales as profit.", share(*m))
		case m.Cmp(yardThinMargin) < 0:
			weigh("It keeps only %s of its sales as profit.", share(*m))
		}
	}
	if f.noEquity && tested[config.RuleMinReturnOnEquity] != fitFailed && tested[config.RuleMaxDebtToEquity] != fitFailed {
		weigh("It owes more than it owns, so its return on equity and debt to equity can't be worked out.")
	}
	if r := f.roe; r != nil && !f.loss && tested[config.RuleMinReturnOnEquity] == "" {
		switch {
		case r.Cmp(yardEquity) >= 0:
			if f.debt != nil && f.debt.Cmp(yardHighDebt) > 0 {
				break // debt shrinks equity, which lifts the return on it
			}
			good("It earns %s a year on its shareholders' equity.", share(*r))
		case r.Cmp(yardWeakEquity) < 0:
			weigh("It earns only %s a year on its shareholders' equity.", share(*r))
		}
	}
	if d := f.debt; d != nil && tested[config.RuleMaxDebtToEquity] == "" {
		switch {
		case d.Cmp(yardDebt) <= 0:
			good("It has little long-term debt: %s times its equity.", times(*d))
		case d.Cmp(yardHighDebt) > 0:
			weigh("It has a lot of long-term debt: %s times its equity.", times(*d))
		}
	}
	if tested[config.RulePositiveFreeCash] == "" {
		switch {
		case f.freeCash != nil && !f.freeCash.IsPositive():
			weigh("It spent more cash than it took in over its last twelve months.")
		case f.cashYears >= yardCashYears:
			good("It had free cash flow in each of its last %d fiscal years.", f.cashYears)
		case f.lastCash != nil && !f.lastCash.IsPositive():
			weigh("It spent more cash than it took in during the year to %s.", f.yearTo)
		}
	}
	if p := f.pe; p != nil && tested[config.RuleMaxPE] == "" {
		switch {
		case p.Cmp(yardLowPE) <= 0:
			good("Its price is low for what it earns: %s times earnings.", p.Round(1))
		case p.Cmp(yardHighPE) > 0:
			weigh("Its price is high for what it earns: %s times earnings.", p.Round(1))
		}
	}
	if f.yield == nil || !f.yield.IsPositive() {
		return
	}
	if tested[config.RuleMinDividendYield] == "" && f.yield.Cmp(yardYield) >= 0 && !f.dividends.Uneven() {
		good("Its dividend yields %s.", yieldWords(*f.yield))
	}
	if p := f.payout; p != nil && tested[config.RuleMaxPayoutRatio] == "" && p.Cmp(yardHighPayout) > 0 {
		weigh("It pays out %s of its earnings as dividends.", whole(*p))
	}
	if tested[config.RuleDividendNoCut] == "" {
		if now, before, cut := rules.DividendCut(f.in.Research, f.closeDate, yardUncutYears); cut {
			weigh("It cut its dividend in the past %d years: to %s a share in a year, from %s.", yardUncutYears, perShare(now), perShare(before))
		}
	}
}

// list sets out the key figures, and picks the few to show before a tap: those
// the strategy tests first.
func (v *stockCase) list(f *stockFigures, tested map[string]string) {
	type figure struct {
		label, brief, value, rule string
	}
	var all []figure
	add := func(label, brief, rule string, d *decimal.Decimal, show func(decimal.Decimal) string) {
		if d != nil {
			all = append(all, figure{label, brief, show(*d), rule})
		}
	}
	// These three are always there for a company with filings, so a gap shows.
	must := func(label, brief, rule string, d *decimal.Decimal, none bool, show func(decimal.Decimal) string) {
		switch {
		case d != nil:
			add(label, brief, rule, d, show)
		case f.none != "":
		case none:
			all = append(all, figure{label: label, value: "None"})
		default:
			all = append(all, figure{label: label, value: "Not known"})
		}
	}
	must("Price to earnings", "P/E", config.RuleMaxPE, f.pe, f.loss, func(d decimal.Decimal) string { return d.Round(1).String() })
	must("Return on equity", "ROE", config.RuleMinReturnOnEquity, f.roe, f.noEquity, share)
	must("Debt to equity", "Debt", config.RuleMaxDebtToEquity, f.debt, f.noEquity, func(d decimal.Decimal) string { return times(d) + "×" })
	add("Dividend yield", "Yield", config.RuleMinDividendYield, f.yield, func(d decimal.Decimal) string {
		if d.IsZero() {
			return "None"
		}
		return yieldWords(d)
	})
	if f.yield != nil && f.yield.IsPositive() {
		add("Payout ratio", "Payout", config.RuleMaxPayoutRatio, f.payout, whole)
	}
	add("Net margin", "Margin", "", f.margin, share)
	add("Sales growth", "Sales", "", f.salesGrowth, change)
	add("Earnings growth", "Earnings", "", f.epsGrowth, change)
	add("Free cash flow", "", config.RulePositiveFreeCash, f.freeCash, bigDollars)

	for _, x := range all {
		v.Figures = append(v.Figures, factLine{Label: x.label, Value: x.value})
	}
	brief := slices.DeleteFunc(slices.Clone(all), func(x figure) bool { return x.brief == "" || x.value == "None" })
	slices.SortStableFunc(brief, func(a, b figure) int {
		rank := func(x figure) int {
			if tested[x.rule] != "" {
				return 0
			}
			return 1
		}
		return rank(a) - rank(b)
	})
	var gist []string
	for _, x := range brief[:min(len(brief), 3)] {
		gist = append(gist, x.brief+" "+x.value)
	}
	v.Gist = strings.Join(gist, " · ")

	var tally []string
	if v.Words != "" {
		tally = append(tally, v.Words)
	}
	if n := len(v.For); n > 0 {
		words := "pluses"
		if n == 1 {
			words = "plus"
		}
		tally = append(tally, fmt.Sprintf("%d %s", n, words))
	}
	if n := len(v.Weigh); n > 0 {
		tally = append(tally, fmt.Sprintf("%d to weigh", n))
	}
	v.Tally = strings.Join(tally, " · ")
}

// share writes a fraction as a percentage to one place, such as "13.6%".
func share(d decimal.Decimal) string {
	return strings.Replace(d.Shift(2).Round(1).String(), "-", "−", 1) + "%"
}

// yieldWords writes a yield to two places, as the rules do.
func yieldWords(d decimal.Decimal) string { return d.Shift(2).Round(2).String() + "%" }

// whole writes a fraction to the nearest whole percent, as the rules do a
// payout ratio.
func whole(d decimal.Decimal) string { return d.Shift(2).Round(0).String() + "%" }

// times writes a ratio to two places.
func times(d decimal.Decimal) string { return d.Round(2).String() }

// change writes a year's growth with its sign.
func change(d decimal.Decimal) string {
	if d.Round(3).IsPositive() {
		return "+" + share(d)
	}
	return share(d)
}

// addCases gives each order of p the case for its stock: a buy's with its
// strategy's tests, a sell's on the stock's figures alone. A coin has none.
func (s *Server) addCases(ctx context.Context, tx *sql.Tx, p *orderPlan) error {
	var symbols []string
	for _, g := range p.Groups {
		for _, c := range g.Cards {
			symbols = append(symbols, c.Symbol)
		}
	}
	figures, err := figuresFor(ctx, tx, symbols)
	if err != nil {
		return err
	}
	for _, g := range p.Groups {
		var def *config.StrategyDef
		for i := range s.strategy.Strategies {
			if s.strategy.Strategies[i].Name == g.Strategy {
				def = &s.strategy.Strategies[i]
			}
		}
		for i := range g.Cards {
			c := &g.Cards[i]
			if c.buy {
				c.Case = caseFor(figures[c.Symbol], def)
			} else {
				c.Case = caseFor(figures[c.Symbol], nil)
			}
		}
	}
	return nil
}

// casesOf is the case for one stock on its page: its figures judged alone,
// and how it does on the tests of each strategy that may buy it.
func (s *Server) casesOf(ctx context.Context, tx *sql.Tx, sym string, watched bool) (*stockCase, []*stockCase, error) {
	figures, err := figuresFor(ctx, tx, []string{sym})
	if err != nil || figures[sym] == nil {
		return nil, nil, err
	}
	var by []*stockCase
	for i := range s.strategy.Strategies {
		def := &s.strategy.Strategies[i]
		if !slices.Contains(def.Stocks, sym) && (!watched || !def.IncludeWatchlist) {
			continue
		}
		if c := caseFor(figures[sym], def); len(c.Tests) > 0 {
			by = append(by, c)
		}
	}
	return caseFor(figures[sym], nil), by, nil
}
