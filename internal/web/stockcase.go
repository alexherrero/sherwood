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
	// oneOff is the special dividends of the past year, which yield and payout
	// leave out. fullYield and fullPayout count them, as the rules do.
	oneOff                  *decimal.Decimal
	fullYield, fullPayout   *decimal.Decimal
	yearTo                  string // the latest fiscal year's last month
	loss, noEquity, checked bool
	none                    string
	closeDate, periodEnd    time.Time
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
		d, all := rules.RegularDividend(r, bar.date), rules.TrailingDividend(r, bar.date)
		paid = &d
		f.yield = over(paid, &price)
		if extra := all.Sub(d); extra.IsPositive() {
			f.oneOff, f.fullYield, allPaid = &extra, over(&all, &price), &all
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
	f.loss = income != nil && !income.IsPositive()
	f.noEquity = equity != nil && !equity.IsPositive()
	f.pe = over(&price, eps)
	f.roe = over(income, equity)
	if equity != nil {
		f.debt = over(debt, fu.DebtRatioEquity())
	}
	f.payout, f.fullPayout = over(paid, eps), over(allPaid, eps)
	f.margin = over(income, fresh(fu.Revenue, fu.Ends.Revenue))
	if !fu.Ends.OperatingCashFlow.Before(oldest) && !fu.Ends.CapitalSpending.Before(oldest) {
		f.freeCash = fu.FreeCashFlow
	}

	years := fu.Years
	n := len(years)
	if n == 0 || years[n-1].End.Before(bar.date.AddDate(0, -fitYearMonths, 0)) {
		return f
	}
	last := years[n-1]
	f.lastCash, f.yearTo = last.FreeCashFlow, last.End.UTC().Format("Jan 2006")
	for i := n - 1; i >= 0 && years[i].FreeCashFlow != nil && years[i].FreeCashFlow.IsPositive(); i-- {
		f.cashYears++
	}
	// Growth is against the year that ended a year before. A company that
	// changed its fiscal year may have none.
	for _, before := range years[:n-1] {
		if gap := last.End.Sub(before.End).Hours() / 24; gap > 350 && gap < 380 {
			f.salesGrowth = growth(before.Revenue, last.Revenue)
			f.epsGrowth = growth(before.EPS, last.EPS)
		}
	}
	return f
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

	tested := map[string]bool{}
	if def != nil {
		v.Strategy = def.Name
		v.test(f, def, tested)
	}
	if x := f.oneOff; x != nil {
		v.Note = "It also paid a one-off dividend of " + perShare(*x) + " a share in the past year, which these figures leave out."
		if tested[config.RuleMinDividendYield] {
			v.Weigh = append(v.Weigh, fmt.Sprintf("The %s yield it was tested on counts a one-off payment of %s a share. Without that it yields %s.",
				yieldWords(*f.fullYield), perShare(*x), yieldWords(*f.yield)))
		}
		if tested[config.RuleMaxPayoutRatio] && f.payout != nil {
			v.Weigh = append(v.Weigh, fmt.Sprintf("The %s payout it was tested on counts a one-off payment of %s a share. Without that it pays out %s.",
				whole(*f.fullPayout), perShare(*x), whole(*f.payout)))
		}
	}
	v.judge(f, tested)
	v.list(f, tested)
	return v
}

// test runs def's filter rules on the stock, and notes which it has in tested.
func (v *stockCase) test(f *stockFigures, def *config.StrategyDef, tested map[string]bool) {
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
		tested[filter.Type()] = true
		t, near := f.test(filter)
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
	pct := func(d decimal.Decimal) string { return d.Shift(2).String() + "%" }
	one := decimal.NewFromInt(1)
	tighter, looser := one.Sub(yardCloseLimits), one.Add(yardCloseLimits)
	t := caseTest{Name: capital(strings.ReplaceAll(filter.Type(), "_", " "))}
	// known is false when the figure is missing, so a failed test is only a
	// gap in the data; strict is the same rule with its limit drawn in.
	known, strict, limit := true, rules.FilterRule(nil), ""
	switch r := filter.(type) {
	case rules.DividendHistory:
		t.Name, t.Need = "Dividend record", fmt.Sprintf("at least %d", r.Years)
		known = f.yield != nil
	case rules.DividendNoCut:
		t.Name = "No dividend cut"
		known = f.yield != nil
	case rules.MinDividendYield:
		t.Name, t.Need = "Dividend yield", "at least "+pct(r.Min)
		limit = pct(r.Min)
		known, strict = f.yield != nil, rules.MinDividendYield{Min: r.Min.Mul(looser)}
	case rules.MaxPayoutRatio:
		t.Name, t.Need = "Payout ratio", "at most "+pct(r.Max)
		limit = pct(r.Max)
		known, strict = f.payout != nil || f.loss, rules.MaxPayoutRatio{Max: r.Max.Mul(tighter)}
	case rules.MaxPE:
		t.Name, t.Need = "Price to earnings", "at most "+r.Max.String()
		limit = r.Max.String()
		known, strict = f.pe != nil || f.loss, rules.MaxPE{Max: r.Max.Mul(tighter)}
	case rules.MinReturnOnEquity:
		t.Name, t.Need = "Return on equity", "at least "+pct(r.Min)
		limit = pct(r.Min)
		known, strict = f.roe != nil || f.noEquity, rules.MinReturnOnEquity{Min: r.Min.Mul(looser)}
	case rules.MaxDebtToEquity:
		t.Name, t.Need = "Debt to equity", "at most "+r.Max.String()
		limit = r.Max.String()
		known, strict = f.debt != nil || f.noEquity, rules.MaxDebtToEquity{Max: r.Max.Mul(tighter)}
	case rules.PositiveFreeCashFlow:
		t.Name, t.Need = "Free cash flow", fmt.Sprint(r.Years)
		known = f.lastCash != nil
	}
	ok, why := filter.Pass(f.in)
	// A test it passes shows the figure alone, short enough to scan. One it
	// misses, or that cannot be run, keeps the rule's own words.
	t.Got = capital(why)
	if ok {
		if got := f.got(filter); got != "" {
			t.Got = got
		}
	}
	if !ok {
		t.Need = ""
	}
	switch {
	case ok:
		t.Outcome, t.Badge = fitPassed, "badge--passed"
	case known:
		t.Outcome, t.Badge = fitFailed, "badge--blocked"
	default:
		t.Outcome = fitUnknown
	}
	if ok && strict != nil {
		if clear, _ := strict.Pass(f.in); !clear {
			return t, fmt.Sprintf("Its %s of %s is close to the strategy's limit of %s.", strings.ToLower(t.Name), t.Got, limit)
		}
	}
	return t, ""
}

// got is the figure a passed filter read, or "" to keep the rule's words.
func (f *stockFigures) got(filter rules.FilterRule) string {
	show := func(d *decimal.Decimal, words func(decimal.Decimal) string) string {
		if d == nil {
			return ""
		}
		return words(*d)
	}
	switch r := filter.(type) {
	case rules.DividendHistory:
		return fmt.Sprintf("%d years running", rules.YearsPaid(f.in.Research, f.closeDate))
	case rules.MinDividendYield:
		if f.oneOff != nil {
			return show(f.fullYield, yieldWords) // what the rule read
		}
		return show(f.yield, yieldWords)
	case rules.MaxPayoutRatio:
		if f.oneOff != nil {
			return show(f.fullPayout, whole)
		}
		return show(f.payout, whole)
	case rules.MaxPE:
		return show(f.pe, func(d decimal.Decimal) string { return d.Round(1).String() })
	case rules.MinReturnOnEquity:
		return show(f.roe, share)
	case rules.MaxDebtToEquity:
		return show(f.debt, func(d decimal.Decimal) string { return times(d) + "×" })
	case rules.PositiveFreeCashFlow:
		return fmt.Sprintf("%d years above zero", max(f.cashYears, r.Years))
	}
	return ""
}

// judge sorts the figures the strategy does not test into For and Weigh.
func (v *stockCase) judge(f *stockFigures, tested map[string]bool) {
	good := func(format string, args ...any) { v.For = append(v.For, fmt.Sprintf(format, args...)) }
	weigh := func(format string, args ...any) { v.Weigh = append(v.Weigh, fmt.Sprintf(format, args...)) }

	if g := f.salesGrowth; g != nil {
		switch {
		case g.Cmp(yardGrowth) >= 0:
			good("Sales grew %s in the year to %s.", share(*g), f.yearTo)
		case g.IsNegative():
			weigh("Sales fell %s in the year to %s.", share(g.Abs()), f.yearTo)
		}
	}
	if f.loss {
		weigh("It made a loss over its last twelve months.")
	} else if g := f.epsGrowth; g != nil {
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
	if f.noEquity {
		weigh("It owes more than it owns, so its return on equity and debt to equity can't be worked out.")
	}
	if r := f.roe; r != nil && !f.loss && !tested[config.RuleMinReturnOnEquity] {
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
	if d := f.debt; d != nil && !tested[config.RuleMaxDebtToEquity] {
		switch {
		case d.Cmp(yardDebt) <= 0:
			good("It has little long-term debt: %s times its equity.", times(*d))
		case d.Cmp(yardHighDebt) > 0:
			weigh("It has a lot of long-term debt: %s times its equity.", times(*d))
		}
	}
	if !tested[config.RulePositiveFreeCash] {
		switch {
		case f.cashYears >= yardCashYears:
			good("It had free cash flow in each of its last %d fiscal years.", f.cashYears)
		case f.lastCash != nil && !f.lastCash.IsPositive():
			weigh("It spent more cash than it took in during the year to %s.", f.yearTo)
		}
	}
	if p := f.pe; p != nil && !tested[config.RuleMaxPE] {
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
	if !tested[config.RuleMinDividendYield] && f.yield.Cmp(yardYield) >= 0 {
		good("Its dividend yields %s.", yieldWords(*f.yield))
	}
	if p := f.payout; p != nil && !tested[config.RuleMaxPayoutRatio] && p.Cmp(yardHighPayout) > 0 {
		weigh("It pays out %s of its earnings as dividends.", whole(*p))
	}
	if !tested[config.RuleDividendNoCut] {
		if ok, why := (rules.DividendNoCut{Years: yardUncutYears}).Pass(f.in); !ok && strings.HasPrefix(why, "cut ") {
			weigh("It %s.", why)
		}
	}
}

// list sets out the key figures, and picks the few to show before a tap: those
// the strategy tests first.
func (v *stockCase) list(f *stockFigures, tested map[string]bool) {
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
			if tested[x.rule] {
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
func share(d decimal.Decimal) string { return d.Shift(2).Round(1).String() + "%" }

// yieldWords writes a yield to two places, as the rules do.
func yieldWords(d decimal.Decimal) string { return d.Shift(2).Round(2).String() + "%" }

// whole writes a fraction to the nearest whole percent, as the rules do a
// payout ratio.
func whole(d decimal.Decimal) string { return d.Shift(2).Round(0).String() + "%" }

// times writes a ratio to two places.
func times(d decimal.Decimal) string { return d.Round(2).String() }

// change writes a year's growth with its sign.
func change(d decimal.Decimal) string {
	if d.IsNegative() {
		return "−" + share(d.Abs())
	}
	return "+" + share(d)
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
