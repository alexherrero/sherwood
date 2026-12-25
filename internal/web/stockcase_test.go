package web

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/shopspring/decimal"

	"github.com/alexherrero/sherwood/internal/config"
	"github.com/alexherrero/sherwood/internal/money"
	"github.com/alexherrero/sherwood/internal/rules"
	"github.com/alexherrero/sherwood/internal/signals"
)

// Every company, figure and strategy below is made up.

func num(s string) *decimal.Decimal {
	d := decimal.RequireFromString(s)
	return &d
}

// caseDay is the close every made-up case rests on.
var caseDay = time.Date(2026, 11, 13, 0, 0, 0, 0, time.UTC)

// sound is a company that does well on every figure: $20.00 a share, $2.00 of
// earnings and four regular dividends of 15 cents.
func sound() *rules.Research {
	end := time.Date(2026, 9, 30, 0, 0, 0, 0, time.UTC)
	r := &rules.Research{DividendsFrom: caseDay.AddDate(-20, 0, 0)}
	for m := 3 * 4 * 12; m > 0; m -= 3 {
		r.Dividends = append(r.Dividends, rules.Dividend{ExDate: caseDay.AddDate(0, -m+1, 0), Amount: decimal.RequireFromString("0.15")})
	}
	r.Fundamentals = &rules.Fundamentals{PeriodEnd: end, Filed: end.AddDate(0, 1, 0),
		Revenue: num("1000"), NetIncome: num("200"), EPS: num("2.00"), Equity: num("1000"), LongTermDebt: num("400"),
		OperatingCashFlow: num("250"), CapitalSpending: num("50"), FreeCashFlow: num("200"),
		Ends: rules.FigureEnds{Revenue: end, NetIncome: end, EPS: end, Equity: end, LongTermDebt: end, OperatingCashFlow: end, CapitalSpending: end}}
	for i := 5; i >= 0; i-- {
		grown := decimal.NewFromInt(int64(1000 - 100*i))
		eps := decimal.NewFromInt(int64(20 - i)).Shift(-1)
		r.Fundamentals.Years = append(r.Fundamentals.Years, rules.FiscalYear{End: time.Date(2025-i, 12, 31, 0, 0, 0, 0, time.UTC),
			Revenue: &grown, EPS: &eps, FreeCashFlow: num("100")})
	}
	return r
}

func made(t *testing.T, r *rules.Research, price string, def *config.StrategyDef) *stockCase {
	t.Helper()
	return caseFor(figuresOf("AAAA", storedBar{date: caseDay, close: money.MustParsePrice(price)}, true, r), def)
}

func oneRule(kind string, settings ...string) *config.StrategyDef {
	return &config.StrategyDef{Name: "example", Rules: []config.Rule{rule(kind, settings...)}}
}

// says reports whether a line of list holds want.
func says(list []string, want string) bool {
	return slices.ContainsFunc(list, func(s string) bool { return strings.Contains(s, want) })
}

func TestASoundCompanyHasOnlyPluses(t *testing.T) {
	c := made(t, sound(), "20.00", nil)
	want := []string{
		"Sales grew 11.1% in the year to Dec 2025.",
		"Earnings per share grew 5.3% in the year to Dec 2025.",
		"It keeps 20% of its sales as profit.",
		"It earns 20% a year on its shareholders' equity.",
		"It has little long-term debt: 0.4 times its equity.",
		"It had free cash flow in each of its last 6 fiscal years.",
		"Its price is low for what it earns: 10 times earnings.",
		"Its dividend yields 3%.",
	}
	if !slices.Equal(c.For, want) {
		t.Errorf("for = %q\nwant %q", c.For, want)
	}
	if len(c.Weigh) > 0 {
		t.Errorf("weigh = %q, want none", c.Weigh)
	}
	if c.Gist != "P/E 10 · ROE 20% · Debt 0.4×" || c.Tally != "8 pluses" {
		t.Errorf("gist %q, tally %q", c.Gist, c.Tally)
	}
}

func TestWeakFiguresAreToWeigh(t *testing.T) {
	for name, x := range map[string]struct {
		edit  func(*rules.Research)
		price string
		want  string
		// not is a plus the case must not also claim.
		not string
	}{
		"sales fell":    {edit: func(r *rules.Research) { r.Fundamentals.Years[5].Revenue = num("810") }, want: "Sales fell 10% in the year to Dec 2025.", not: "Sales grew"},
		"earnings fell": {edit: func(r *rules.Research) { r.Fundamentals.Years[5].EPS = num("0.95") }, want: "Earnings per share fell 50%", not: "Earnings per share grew"},
		"a loss": {edit: func(r *rules.Research) { r.Fundamentals.NetIncome, r.Fundamentals.EPS = num("-10"), num("-0.10") },
			want: "It made no profit over its last twelve months.", not: "Earnings per share grew"},
		"thin margin":          {edit: func(r *rules.Research) { r.Fundamentals.Revenue = num("10000") }, want: "It keeps only 2% of its sales as profit."},
		"weak return":          {edit: func(r *rules.Research) { r.Fundamentals.Equity = num("4000") }, want: "It earns only 5% a year"},
		"more owed than owned": {edit: func(r *rules.Research) { r.Fundamentals.Equity = num("-5") }, want: "It owes more than it owns", not: "equity."},
		"high debt":            {edit: func(r *rules.Research) { r.Fundamentals.LongTermDebt = num("1600") }, want: "a lot of long-term debt: 1.6 times", not: "a year on its shareholders' equity"},
		"spent cash":           {edit: func(r *rules.Research) { r.Fundamentals.Years[5].FreeCashFlow = num("-1") }, want: "It spent more cash than it took in", not: "had free cash flow"},
		"spent cash since":     {edit: func(r *rules.Research) { r.Fundamentals.FreeCashFlow = num("-40") }, want: "It spent more cash than it took in over its last twelve months.", not: "had free cash flow"},
		"high price":           {price: "60.00", want: "Its price is high for what it earns: 30 times earnings."},
		"high payout":          {edit: func(r *rules.Research) { r.Fundamentals.EPS = num("0.70") }, want: "It pays out 86% of its earnings as dividends."},
		"a cut": {edit: func(r *rules.Research) {
			for i := len(r.Dividends) - 8; i < len(r.Dividends)-4; i++ {
				r.Dividends[i].Amount = decimal.RequireFromString("0.20")
			}
		}, want: "It cut its dividend in the past 5 years: to $0.6000 a share in a year, from $0.8000."},
	} {
		t.Run(name, func(t *testing.T) {
			r := sound()
			if x.edit != nil {
				x.edit(r)
			}
			price := x.price
			if price == "" {
				price = "20.00"
			}
			c := made(t, r, price, nil)
			if !says(c.Weigh, x.want) {
				t.Errorf("weigh = %q, want %q", c.Weigh, x.want)
			}
			if x.not != "" && says(c.For, x.not) {
				t.Errorf("for = %q, which claims %q too", c.For, x.not)
			}
		})
	}
}

// Each test shows its figure and its limit, a figure is judged once, and one
// near the limit is still worth weighing.
func TestACaseRunsTheStrategysOwnTests(t *testing.T) {
	for name, x := range map[string]struct {
		def                  *config.StrategyDef
		price                string
		got, need, out, near string
	}{
		"clear of its limit": {def: oneRule("max_pe", "max", "25"), got: "10", need: "at most 25", out: fitPassed},
		"near its limit":     {def: oneRule("max_pe", "max", "25"), price: "46.00", got: "23", need: "at most 25", out: fitPassed, near: "Its price to earnings of 23 is close to the strategy's limit of 25."},
		"over its limit":     {def: oneRule("max_pe", "max", "25"), price: "60.00", got: "30", need: "at most 25", out: fitFailed},
		"yield":              {def: oneRule("min_dividend_yield", "min", "0.025"), got: "3%", need: "at least 2.5%", out: fitPassed},
		"yield near":         {def: oneRule("min_dividend_yield", "min", "0.029"), got: "3%", need: "at least 2.9%", out: fitPassed, near: "Its dividend yield of 3% is close to the strategy's limit of 2.9%."},
		"payout":             {def: oneRule("max_payout_ratio", "max", "0.8"), got: "30%", need: "at most 80%", out: fitPassed},
		"return":             {def: oneRule("min_return_on_equity", "min", "0.15"), got: "20%", need: "at least 15%", out: fitPassed},
		"debt":               {def: oneRule("max_debt_to_equity", "max", "1.5"), got: "0.4×", need: "at most 1.5", out: fitPassed},
		"cash":               {def: oneRule("positive_free_cash_flow", "years", "3"), got: "6 years above zero", need: "3", out: fitPassed},
		"record":             {def: oneRule("dividend_history", "years", "10"), got: "11 years running", need: "at least 10", out: fitPassed},
		"no cut":             {def: oneRule("dividend_no_cut", "years", "5"), got: "Has not cut its dividend in 5 years", out: fitPassed},
	} {
		t.Run(name, func(t *testing.T) {
			price := x.price
			if price == "" {
				price = "20.00"
			}
			c := made(t, sound(), price, x.def)
			if len(c.Tests) != 1 {
				t.Fatalf("tests = %+v", c.Tests)
			}
			if got := c.Tests[0]; got.Got != x.got || got.Need != x.need || got.Outcome != x.out {
				t.Errorf("test = %+v, want %q, %q, %q", got, x.got, x.need, x.out)
			}
			if x.near == "" && len(c.Weigh) > 0 || x.near != "" && !slices.Equal(c.Weigh, []string{x.near}) {
				t.Errorf("weigh = %q, want %q", c.Weigh, x.near)
			}
		})
	}
	if c := made(t, sound(), "20.00", oneRule("max_pe", "max", "25")); says(c.For, "Its price is") {
		t.Errorf("for = %q repeats the tested price to earnings", c.For)
	}
}

// A one-off dividend is no yield to expect. The rule reads it, so a strategy
// that tests the yield says so.
func TestAOneOffDividendIsLeftOut(t *testing.T) {
	r := sound()
	r.Dividends = append(r.Dividends, rules.Dividend{ExDate: r.Dividends[len(r.Dividends)-1].ExDate.AddDate(0, 0, 10), Amount: decimal.RequireFromString("3.00")})
	c := made(t, r, "20.00", nil)
	if !strings.Contains(c.Note, "a one-off dividend of $3.00 a share") || !says(c.For, "Its dividend yields 3%.") || says(c.Weigh, "pays out") {
		t.Errorf("note %q, for %q, weigh %q", c.Note, c.For, c.Weigh)
	}
	c = made(t, r, "20.00", oneRule("min_dividend_yield", "min", "0.025"))
	if c.Tests[0].Got != "18%" || !says(c.Weigh, "The 18% yield it was tested on counts a one-off payment of $3.00 a share. Without that it yields 3%.") {
		t.Errorf("tests %+v, weigh %q", c.Tests, c.Weigh)
	}
	// 3.60 of 4.00 a share is near a limit of 95%, and 15% without the one-off.
	r.Fundamentals.EPS = num("4.00")
	c = made(t, r, "20.00", oneRule("max_payout_ratio", "max", "0.95"))
	if c.Tests[0].Got != "90%" || !says(c.Weigh, "Its payout ratio of 90% is close to the strategy's limit of 95%.") || !says(c.Weigh, "Without that it pays out 15%.") {
		t.Errorf("tests %+v, weigh %q", c.Tests, c.Weigh)
	}
}

// A gap in the data is never a weakness.
func TestAMissingFigureIsNotKnown(t *testing.T) {
	r := sound()
	r.Fundamentals.EPS = nil
	r.Fundamentals.Ends.LongTermDebt = caseDay.AddDate(-2, 0, 0)
	c := made(t, r, "20.00", &config.StrategyDef{Rules: []config.Rule{
		rule("max_pe", "max", "25"), rule("max_debt_to_equity", "max", "1.5")}})
	for _, x := range c.Tests {
		if x.Outcome != fitUnknown || x.Badge != "" {
			t.Errorf("%s = %+v, want not known", x.Name, x)
		}
	}
	for _, label := range []string{"Price to earnings", "Debt to equity"} {
		if !slices.Contains(c.Figures, factLine{Label: label, Value: "Not known"}) {
			t.Errorf("figures = %+v, want %s not known", c.Figures, label)
		}
	}
	if len(c.Weigh) > 0 {
		t.Errorf("weigh = %q", c.Weigh)
	}

	old := sound()
	old.Fundamentals.PeriodEnd = caseDay.AddDate(-2, 0, 0)
	if c := made(t, old, "20.00", nil); !strings.Contains(c.None, "too long ago to use") || says(c.For, "Sales") {
		t.Errorf("with old filings: none %q, for %q", c.None, c.For)
	}
	if c := made(t, &rules.Research{NoFundamentals: "no SEC figures: a fund"}, "20.00", nil); c.None != "No SEC figures: a fund." || c.Gist != "" || c.Tally != "" {
		t.Errorf("a fund = %+v", c)
	}
}

// Orders shows a buy's figures before a tap, then which tests it met and what
// stands for it. A sell shows figures and no tests, and other pages do no work
// for it.
func TestAnOrderShowsTheCaseForItsStock(t *testing.T) {
	f := newFixtureWith(t, config.ModePaper, func(_ *fixture, cfg *Config) {
		cfg.Strategy = &config.Strategy{Strategies: []config.StrategyDef{{Name: "steady", Stocks: []string{"AAAA"}, Rules: []config.Rule{
			rule("max_pe", "max", "25"), rule("min_return_on_equity", "min", "0.25")}}}}
	})
	f.recordPrices("2026-11-13", priceCheck{symbol: "AAAA", outcome: "agreed", close: "21.00"})
	withResearch(t, f, "AAAA")
	f.propose(signals.KindBuy, "AAAA", "10", "21.21")
	body := f.phonePage("/approvals")
	inOrder(t, body, `<span class="order-sub">Buy`, `<span class="order-gist">P/E 10 · ROE 20% · Debt 0.4×</span>`,
		`<span class="order-gist">Passes 1 of 2 tests`, `<div class="order-body">`, "Why steady wants to buy it",
		`Price to earnings<span class="row-meta">10 · needs at most 25</span>`, "Passed",
		`Return on equity<span class="row-meta">20% · needs at least 25%</span>`, "Not met",
		"Also in its favor", "Key figures", "From the close of", `href="/stock/AAAA"`, "The order", "Shares")

	f.propose(signals.KindTrim, "AAAA", "1", "")
	sell := f.phonePage("/approvals")
	inOrder(t, sell, "Why steady wants to sell it", "In its favor", "Key figures")

	wantIn(t, f.page("/stock/AAAA"), `id="case">Fundamentals</h2>`, "<strong>steady</strong>", "Passes 1 of 2 tests")
}

// An order for a stock with no stored close shows without a case.
func TestAnOrderWithNoCloseHasNoCase(t *testing.T) {
	f := newFixture(t)
	f.propose(signals.KindBuy, "AAA", "10", "12.00")
	body := f.phonePage("/approvals")
	wantIn(t, body, "The order")
	wantNotIn(t, body, "order-gist", "Key figures")
}

// pays is a dividend of amount that went ex so many days before caseDay.
func pays(ago int, amount string) rules.Dividend {
	return rules.Dividend{ExDate: caseDay.AddDate(0, 0, -ago), Amount: decimal.RequireFromString(amount)}
}

// A payment that cannot be told from a one-off makes no yield to count on.
func TestUnevenDividendsAreNoPlus(t *testing.T) {
	annual := []rules.Dividend{pays(0, "3.00")}
	for y := range 10 {
		annual = append([]rules.Dividend{pays(36+365*y, "0.10")}, annual...)
	}
	for name, x := range map[string]struct {
		paid []rules.Dividend
		want string
	}{
		"the only payment": {[]rules.Dividend{pays(90, "3.00")}, "only one dividend on record, of $3.00 a share"},
		"annual and extra": {annual, "ran from $0.1000 to $3.00 a share"},
		"a new payer":      {[]rules.Dividend{pays(100, "0.10"), pays(9, "0.10")}, "less than a year"},
	} {
		r := sound()
		r.Dividends = x.paid
		if c := made(t, r, "20.00", nil); says(c.For, "yields") || !strings.Contains(c.Note, x.want) {
			t.Errorf("%s: for %q, note %q", name, c.For, c.Note)
		}
		c := made(t, r, "20.00", oneRule("min_dividend_yield", "min", "0.025"))
		if name == "a new payer" {
			if c.Tests[0].Outcome != fitUnknown || c.Tests[0].Got != "Has paid dividends for less than a year" {
				t.Errorf("%s: %+v", name, c.Tests[0])
			}
		} else if !says(c.Weigh, x.want) {
			t.Errorf("%s: weigh %q", name, c.Weigh)
		}
	}
}

// A test the stock fell short on is not met, and one that could not be
// measured is not known, whatever its other figures say.
func TestNotMetAndNotKnownAreToldApart(t *testing.T) {
	f := func(edit func(*rules.Fundamentals)) func(*rules.Research) {
		return func(r *rules.Research) { edit(r.Fundamentals) }
	}
	for name, x := range map[string]struct {
		edit func(*rules.Research)
		rule []string
		out  string
	}{
		"earnings below zero":      {f(func(x *rules.Fundamentals) { x.EPS = num("-0.10") }), []string{"max_pe", "max", "25"}, fitFailed},
		"payout on no earnings":    {f(func(x *rules.Fundamentals) { x.EPS = num("0") }), []string{"max_payout_ratio", "max", "0.8"}, fitFailed},
		"no equity at debt's date": {f(func(x *rules.Fundamentals) { x.EquityAtDebt = num("-5") }), []string{"max_debt_to_equity", "max", "1.5"}, fitFailed},
		"no equity":                {f(func(x *rules.Fundamentals) { x.Equity = num("-5") }), []string{"min_return_on_equity", "min", "0.15"}, fitFailed},
		"a year short of cash":     {f(func(x *rules.Fundamentals) { x.Years[4].FreeCashFlow = num("-9") }), []string{"positive_free_cash_flow", "years", "3"}, fitFailed},
		"pays nothing":             {func(r *rules.Research) { r.Dividends = nil }, []string{"min_dividend_yield", "min", "0.025"}, fitFailed},
		"too short a run":          {func(r *rules.Research) { r.Dividends = r.Dividends[20:] }, []string{"dividend_history", "years", "10"}, fitFailed},
		"too much debt":            {f(func(x *rules.Fundamentals) { x.LongTermDebt = num("1600") }), []string{"max_debt_to_equity", "max", "1.5"}, fitFailed},
		"a loss, no earnings":      {f(func(x *rules.Fundamentals) { x.EPS, x.NetIncome = nil, num("-5") }), []string{"max_pe", "max", "25"}, fitUnknown},
		"no debt figure":           {f(func(x *rules.Fundamentals) { x.LongTermDebt, x.Equity = nil, num("-5") }), []string{"max_debt_to_equity", "max", "1.5"}, fitUnknown},
		"no income figure":         {f(func(x *rules.Fundamentals) { x.NetIncome, x.Equity = nil, num("-5") }), []string{"min_return_on_equity", "min", "0.15"}, fitUnknown},
		"a short record":           {func(r *rules.Research) { r.DividendsFrom = caseDay.AddDate(-4, 0, 0) }, []string{"dividend_history", "years", "10"}, fitUnknown},
		"a year's cash missing":    {f(func(x *rules.Fundamentals) { x.Years[4].FreeCashFlow = nil }), []string{"positive_free_cash_flow", "years", "3"}, fitUnknown},
		"too few years":            {f(func(x *rules.Fundamentals) { x.Years = x.Years[4:] }), []string{"positive_free_cash_flow", "years", "3"}, fitUnknown},
		"too few to compare":       {func(r *rules.Research) { r.Dividends = r.Dividends[36:] }, []string{"dividend_no_cut", "years", "5"}, fitUnknown},
		"no dividends fetched":     {func(r *rules.Research) { r.DividendsFrom = time.Time{} }, []string{"min_dividend_yield", "min", "0.025"}, fitUnknown},
	} {
		r := sound()
		x.edit(r)
		if got := made(t, r, "20.00", oneRule(x.rule[0], x.rule[1:]...)).Tests[0]; got.Outcome != x.out {
			t.Errorf("%s: %+v, want %s", name, got, x.out)
		}
	}
}

// Figures near a limit show which side they are on, and the same weakness is
// not said twice.
func TestAFigureAgreesWithItsResult(t *testing.T) {
	r := sound()
	if got := made(t, r, "50.08", oneRule("max_pe", "max", "25")).Tests[0]; got.Got != "25.04" || got.Outcome != fitFailed {
		t.Errorf("over the limit = %+v", got)
	}
	if got := made(t, r, "49.98", oneRule("max_pe", "max", "25")).Tests[0]; got.Got != "24.99" || got.Outcome != fitPassed {
		t.Errorf("under the limit = %+v", got)
	}
	r.Fundamentals.Years[5].Revenue = num("899.7")
	c := made(t, r, "20.00", nil)
	if says(c.Weigh, "Sales") || !slices.Contains(c.Figures, factLine{Label: "Sales growth", Value: "0%"}) {
		t.Errorf("weigh %q, figures %v", c.Weigh, c.Figures)
	}

	r = sound()
	r.Fundamentals.EPS, r.Fundamentals.NetIncome, r.Fundamentals.Equity = num("-1"), num("-100"), num("-5")
	c = made(t, r, "20.00", &config.StrategyDef{Rules: []config.Rule{rule("max_pe", "max", "25"), rule("min_return_on_equity", "min", "0.15")}})
	if len(c.Weigh) > 0 || !strings.HasPrefix(c.Tally, "Passes 0 of 2 tests") {
		t.Errorf("weigh %q, tally %q", c.Weigh, c.Tally)
	}
	r = sound()
	r.Fundamentals.EPS = num("-0.10")
	if c := made(t, r, "20.00", nil); !says(c.Weigh, "no earnings per share") || says(c.For, "Earnings per share") {
		t.Errorf("for %q, weigh %q", c.For, c.Weigh)
	}
}

// Each near-limit warning is on the passing side of its own rule.
func TestNearALimitIsOnTheRightSide(t *testing.T) {
	for _, x := range []struct {
		rule []string
		near bool
	}{
		{[]string{"max_debt_to_equity", "max", "0.42"}, true}, {[]string{"max_debt_to_equity", "max", "0.5"}, false},
		{[]string{"min_return_on_equity", "min", "0.19"}, true}, {[]string{"min_return_on_equity", "min", "0.15"}, false},
		{[]string{"max_payout_ratio", "max", "0.32"}, true}, {[]string{"max_payout_ratio", "max", "0.4"}, false},
	} {
		if c := made(t, sound(), "20.00", oneRule(x.rule[0], x.rule[1:]...)); says(c.Weigh, "is close to the strategy's limit") != x.near {
			t.Errorf("%v: weigh %q, want near %v", x.rule, c.Weigh, x.near)
		}
	}
}

// Twelve months to a quarter's end, often without sales, is no fiscal year.
func TestOnlyFiscalYearsAreCounted(t *testing.T) {
	r := sound()
	y := r.Fundamentals.Years
	r.Fundamentals.Years = append(slices.Clone(y),
		rules.FiscalYear{End: time.Date(2026, 3, 31, 0, 0, 0, 0, time.UTC), NetIncome: num("1"), FreeCashFlow: num("-5")},
		rules.FiscalYear{End: time.Date(2026, 9, 30, 0, 0, 0, 0, time.UTC), NetIncome: num("1"), FreeCashFlow: num("-5")})
	if c := made(t, r, "20.00", nil); !says(c.For, "each of its last 6 fiscal years") || !says(c.For, "Sales grew 11.1% in the year to Dec 2025.") || len(c.Weigh) > 0 {
		t.Errorf("for %q, weigh %q", c.For, c.Weigh)
	}
	// Every quarter's twelve months, with sales: five periods, two years.
	var q []rules.FiscalYear
	for i := range 5 {
		q = append(q, rules.FiscalYear{End: time.Date(2025, time.Month(10+3*i), 0, 0, 0, 0, 0, time.UTC), Revenue: num("100"), FreeCashFlow: num("1")})
	}
	r.Fundamentals.Years = q
	c := made(t, r, "20.00", oneRule("positive_free_cash_flow", "years", "5"))
	if says(c.For, "fiscal years") || strings.Contains(c.Tests[0].Got, "above zero") {
		t.Errorf("for %q, test %+v", c.For, c.Tests[0])
	}
	// A gap of two years is no year's growth.
	r = sound()
	r.Fundamentals.Years = slices.Delete(r.Fundamentals.Years, 4, 5)
	if c := made(t, r, "20.00", nil); says(c.For, "grew") || says(c.For, "fiscal years") {
		t.Errorf("across a missing year: %q", c.For)
	}
}

func TestSmallWords(t *testing.T) {
	r := sound()
	r.Dividends = r.Dividends[len(r.Dividends)-6:]
	if got := made(t, r, "20.00", oneRule("dividend_history", "years", "1")).Tests[0].Got; got != "1 year running" {
		t.Errorf("got %q", got)
	}
	r.Fundamentals.Years[5].Revenue = num("450")
	if c := made(t, r, "20.00", nil); !slices.Contains(c.Figures, factLine{Label: "Sales growth", Value: "−50%"}) {
		t.Errorf("figures %v", c.Figures)
	}
	for _, checked := range []bool{true, false} {
		c := caseFor(figuresOf("AAAA", storedBar{date: caseDay, close: money.MustParsePrice("20.00")}, checked, sound()), nil)
		if strings.Contains(c.Basis, "has not been cross-checked") == checked {
			t.Errorf("checked %v: %q", checked, c.Basis)
		}
	}
	// Debt is measured against the equity of its own date.
	r = sound()
	r.Fundamentals.EquityAtDebt = num("200")
	if c := made(t, r, "20.00", nil); !says(c.Weigh, "long-term debt: 2 times") {
		t.Errorf("weigh %q", c.Weigh)
	}
}

func TestAnOrderByHandSaysSo(t *testing.T) {
	f := handFixture(t, false, nil)
	f.placeHand("test-hold", phoneAddr, "token-1", handSide, "buy", handSymbol, "aapl", handAmount, "100")
	body := f.phonePage("/approvals")
	wantIn(t, body, "You placed this order by hand")
	wantNotIn(t, body, "Why test-hold wants to buy it")
}

// A figure between its two yardsticks is shown and not judged.
func TestAFigureInBetweenIsNotJudged(t *testing.T) {
	r := sound()
	f := r.Fundamentals
	f.Revenue, f.Equity, f.LongTermDebt = num("2000"), num("1600"), num("1600") // a 10% margin, 12.5% on equity, debt of 1
	c := made(t, r, "40.00", nil)                                               // 20 times earnings
	for _, list := range [][]string{c.For, c.Weigh} {
		for _, words := range []string{"as profit", "shareholders' equity", "long-term debt", "times earnings"} {
			if says(list, words) {
				t.Errorf("%q judged in %q", words, list)
			}
		}
	}
	for _, x := range []factLine{{Label: "Net margin", Value: "10%"}, {Label: "Return on equity", Value: "12.5%"}, {Label: "Debt to equity", Value: "1×"}, {Label: "Price to earnings", Value: "20"}} {
		if !slices.Contains(c.Figures, x) {
			t.Errorf("figures = %v, want %v", c.Figures, x)
		}
	}
}
