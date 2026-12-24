package web

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/shopspring/decimal"

	"github.com/alexherrero/sherwood/internal/config"
	"github.com/alexherrero/sherwood/internal/feed"
	"github.com/alexherrero/sherwood/internal/money"
	"github.com/alexherrero/sherwood/internal/rules"
)

// How an idea fits your strategies: the figures the research job found, held
// against each strategy's own filter rules. The work is done here because the
// job is never told your strategies.
//
// It is reading material. The figures are an AI's reading of public pages, so
// nothing here reaches the rules that trade: those run only on the prices and
// SEC figures sherwood fetches itself.

// fitView is one strategy, and how an idea does on its tests.
type fitView struct {
	Strategy string
	// Words sums the tests up, such as "Passes 3 of 4 tests".
	Words string
	Tests []fitTest
	// Signal says when the strategy buys, for one that waits for a move in
	// the price rather than buying what passes; "" otherwise.
	Signal string
	// Reach says whether the strategy could come to buy the stock at all.
	Reach string
	// failed and unknown count the tests, to put the closest fit first.
	failed, unknown int
}

// fitTest is one test, with what the stock's figure is.
type fitTest struct {
	Words string
	// Outcome is Passed, Not met or Not known; Badge only reinforces it, and
	// is "" for the last.
	Outcome string
	Badge   string
}

// The oldest results and fiscal years a test reads, as in the rules
// themselves; past them a figure counts as not known.
const (
	fitResultsMonths = 15
	fitYearMonths    = 18
)

// fits holds an idea's figures against every strategy that trades stocks,
// the closest fit first. It is nil for an idea without figures.
func fits(strategies []config.StrategyDef, symbol string, f *feed.Figures) []fitView {
	if f == nil {
		return nil
	}
	in, ok := fitInput(symbol, *f)
	if !ok {
		return nil
	}
	var out []fitView
	for _, def := range strategies {
		if def.HoldsCrypto() {
			continue
		}
		out = append(out, fitOf(def, in, *f))
	}
	slices.SortStableFunc(out, func(a, b fitView) int {
		// A strategy with no tests says the least, so it goes last.
		return cmp.Or(cmp.Compare(untested(a), untested(b)), cmp.Compare(a.failed, b.failed), cmp.Compare(a.unknown, b.unknown))
	})
	return out
}

func untested(v fitView) int {
	if len(v.Tests) == 0 {
		return 1
	}
	return 0
}

func fitOf(def config.StrategyDef, in rules.Input, f feed.Figures) fitView {
	v := fitView{Strategy: def.Name}
	for _, entry := range def.Rules {
		rule, err := rules.Parse(entry)
		if err != nil {
			continue // sherwood refuses to start on a rule that does not parse
		}
		if filter, ok := rule.(rules.FilterRule); ok {
			t := fitTestOf(filter, in, f)
			switch t.Outcome {
			case fitFailed:
				v.failed++
			case fitUnknown:
				v.unknown++
			}
			v.Tests = append(v.Tests, t)
			continue
		}
		if _, hold := rule.(rules.BuyAndHold); !hold && (rule.Kind() == rules.KindSignal || rule.Kind() == rules.KindRanking) {
			if d, ok := rules.Lookup(rule.Type()); ok {
				v.Signal = strings.TrimSpace(v.Signal + " " + d.Summary)
			}
		}
	}
	v.Words = fitWords(len(v.Tests), v.failed, v.unknown)
	switch {
	case slices.Contains(def.Stocks, in.Symbol):
		v.Reach = in.Symbol + " is on its list."
	case def.IncludeWatchlist:
		v.Reach = "It also runs over the watchlist, so it may buy " + in.Symbol + " if you add it."
	default:
		v.Reach = "It buys only the stocks on its own list, and " + in.Symbol + " is not on it."
	}
	return v
}

func fitWords(tests, failed, unknown int) string {
	passed := tests - failed - unknown
	switch {
	case tests == 0:
		return "Has no tests on a company's figures"
	case passed == tests && tests == 1:
		return "Passes its one test"
	case passed == tests:
		return fmt.Sprintf("Passes all %d tests", tests)
	case unknown > 0:
		return fmt.Sprintf("Passes %d of %d tests, %d not known", passed, tests, unknown)
	}
	return fmt.Sprintf("Passes %d of %d tests", passed, tests)
}

const (
	fitPassed  = "Passed"
	fitFailed  = "Not met"
	fitUnknown = "Not known"
)

// fitTestOf runs one filter. A filter fails a stock whose figure is missing,
// which is right before a buy but would mislead here, so a figure the job did
// not find is told apart as not known.
func fitTestOf(filter rules.FilterRule, in rules.Input, f feed.Figures) fitTest {
	missing := func(what string) fitTest {
		return fitTest{Words: "No " + what + " was found.", Outcome: fitUnknown}
	}
	fu := in.Research.Fundamentals
	switch r := filter.(type) {
	case rules.DividendHistory:
		// The job gives a count of years, not each payment the rule reads.
		if f.DividendYears == nil {
			return missing("count of years it has paid a dividend")
		}
		return fitYears(*f.DividendYears, r.Years, "Has paid a dividend for %s in a row")
	case rules.DividendNoCut:
		if f.DividendYearsUncut == nil {
			return missing("count of years without a dividend cut")
		}
		return fitYears(*f.DividendYearsUncut, r.Years, "Has gone %s without cutting its dividend")
	case rules.MinDividendYield:
		if f.DividendTTM == "" {
			return missing("dividend figure")
		}
	case rules.MaxPayoutRatio:
		if f.DividendTTM == "" {
			return missing("dividend figure")
		}
		if fu.EPS == nil {
			return missing("recent earnings per share")
		}
	case rules.MaxPE:
		if fu.EPS == nil {
			return missing("recent earnings per share")
		}
	case rules.MinReturnOnEquity:
		if fu.NetIncome == nil {
			return missing("recent net income")
		}
		if fu.Equity == nil {
			return missing("recent shareholders' equity")
		}
	case rules.MaxDebtToEquity:
		if fu.LongTermDebt == nil {
			return missing("recent long-term debt")
		}
		if fu.Equity == nil {
			return missing("recent shareholders' equity")
		}
	case rules.PositiveFreeCashFlow:
		if len(fu.Years) < r.Years {
			return missing(fmt.Sprintf("free cash flow for each of its last %d fiscal years", r.Years))
		}
	default:
		return fitTest{Words: "This page cannot run the " + filter.Type() + " test.", Outcome: fitUnknown}
	}
	ok, why := filter.Pass(in)
	return fitResult(ok, capital(why)+".")
}

func fitYears(got, want int, format string) fitTest {
	years := fmt.Sprintf("%d years", got)
	if got == 1 {
		years = "1 year"
	}
	words := fmt.Sprintf(format, years)
	if got < want {
		return fitResult(false, fmt.Sprintf("%s, fewer than %d.", words, want))
	}
	return fitResult(true, words+".")
}

func fitResult(ok bool, words string) fitTest {
	if ok {
		return fitTest{Words: words, Outcome: fitPassed, Badge: "badge--passed"}
	}
	return fitTest{Words: words, Outcome: fitFailed, Badge: "badge--blocked"}
}

// fitInput turns the job's figures into what a filter reads. ok is false when
// the price or a date does not parse, which feed.Check has already refused.
func fitInput(symbol string, f feed.Figures) (in rules.Input, ok bool) {
	price, err := money.ParsePrice(f.Price)
	if err != nil {
		return in, false
	}
	date, err := time.Parse(time.DateOnly, f.PriceDate)
	if err != nil {
		return in, false
	}
	end, err := time.Parse(time.DateOnly, f.PeriodEnd)
	if err != nil {
		return in, false
	}
	fu := &rules.Fundamentals{PeriodEnd: date}
	if !end.Before(date.AddDate(0, -fitResultsMonths, 0)) {
		fu.EPS, fu.NetIncome = figure(f.EPS), figure(f.NetIncome)
		fu.Equity, fu.LongTermDebt = figure(f.Equity), figure(f.LongTermDebt)
		fu.Ends = rules.FigureEnds{EPS: end, NetIncome: end, Equity: end, LongTermDebt: end}
	}
	for _, y := range f.FreeCashFlow {
		yearEnd, err := time.Parse(time.DateOnly, y.End)
		if err != nil {
			return in, false
		}
		fu.Years = append(fu.Years, rules.FiscalYear{End: yearEnd, FreeCashFlow: figure(y.Amount)})
	}
	if n := len(fu.Years); n > 0 && fu.Years[n-1].End.Before(date.AddDate(0, -fitYearMonths, 0)) {
		fu.Years = nil
	}
	res := &rules.Research{Fundamentals: fu, DividendsFrom: date.AddDate(-10, 0, 0)}
	// The rules read payments; the job gives a year's total. One payment of
	// that total in each of the last two years is the same yield and payout.
	if d := figure(f.DividendTTM); d != nil && d.IsPositive() {
		res.Dividends = []rules.Dividend{
			{ExDate: date.AddDate(0, 0, -395), Amount: *d},
			{ExDate: date.AddDate(0, 0, -30), Amount: *d},
		}
	}
	return rules.Input{Symbol: symbol, Research: res,
		Bars: []rules.Bar{{Date: date, High: price, Low: price, Close: price}}}, true
}

// figure reads one figure, or nil when it is empty or not a number.
func figure(s string) *decimal.Decimal {
	if s == "" {
		return nil
	}
	d, err := decimal.NewFromString(s)
	if err != nil {
		return nil
	}
	return &d
}
