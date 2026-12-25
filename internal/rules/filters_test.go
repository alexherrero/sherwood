package rules

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/shopspring/decimal"

	"github.com/alexherrero/sherwood/internal/config"
	"github.com/alexherrero/sherwood/internal/money"
)

// Every figure in these tests is made up.

// fdate is the trading date the filter tests decide.
var fdate = time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)

func dec(s string) decimal.Decimal { return decimal.RequireFromString(s) }

func decPtr(s string) *decimal.Decimal {
	d := dec(s)
	return &d
}

// onClose is one bar on fdate at the close.
func onClose(c string) []Bar {
	p := price(c)
	return []Bar{{Date: fdate, High: p, Low: p, Close: p}}
}

// quarterly is n dividends 91 days apart, the newest 30 days before fdate,
// oldest first. amount gives each one's amount by its year back from the
// newest (0 for the latest four).
func quarterly(n int, amount func(yearBack int) string) []Dividend {
	out := make([]Dividend, n)
	for i := range n {
		back := n - 1 - i
		out[i] = Dividend{ExDate: fdate.AddDate(0, 0, -30-91*back), Amount: dec(amount(back / 4))}
	}
	return out
}

func flat(a string) func(int) string { return func(int) string { return a } }

// longRecord is research with a 20-year dividend record.
func longRecord(divs []Dividend) *Research {
	return &Research{Dividends: divs, DividendsFrom: fdate.AddDate(-20, 0, 0)}
}

func pass(t *testing.T, f FilterRule, in Input, wantOK bool, wantWhy string) {
	t.Helper()
	ok, why := f.Pass(in)
	if ok != wantOK || why != wantWhy {
		t.Errorf("%s: got %v %q\n            want %v %q", f.Type(), ok, why, wantOK, wantWhy)
	}
}

func TestDividendHistory(t *testing.T) {
	f := mustParse(t, config.RuleDividendHistory, "years", "10").(DividendHistory)
	in := func(r *Research) Input { return Input{Symbol: "AAAA", Bars: onClose("50.00"), Research: r} }
	pass(t, f, in(longRecord(quarterly(44, flat("0.25")))), true, "has paid dividends for 10 years in a row")
	pass(t, f, in(longRecord(quarterly(40, flat("0.25")))), false, "has paid dividends for 9 years in a row, fewer than 10")
	// A break of more than 400 days restarts the count.
	gap := quarterly(44, flat("0.25"))
	gap = append(gap[:20:20], gap[25:]...)
	pass(t, f, in(longRecord(gap)), false, "has paid dividends for 4 years in a row, fewer than 10")
	// Nothing paid in the last 400 days is not paying.
	old := quarterly(44, flat("0.25"))[:38]
	pass(t, f, in(longRecord(old)), false, "pays no dividend now")
	// Records that do not reach back far enough fail.
	short := &Research{Dividends: quarterly(44, flat("0.25")), DividendsFrom: fdate.AddDate(-3, 0, 0)}
	pass(t, f, in(short), false, "its dividend records reach back only to 2023-06-01, less than 10 years")
	pass(t, f, in(&Research{}), false, "its dividend records have not been fetched")
	pass(t, f, in(nil), false, "no research data for AAAA")
}

func TestDividendNoCut(t *testing.T) {
	f := mustParse(t, config.RuleDividendNoCut, "years", "3").(DividendNoCut)
	in := func(r *Research) Input { return Input{Symbol: "AAAA", Bars: onClose("50.00"), Research: r} }
	rising := func(y int) string { return []string{"0.30", "0.28", "0.26", "0.25", "0.25"}[min(y, 4)] }
	pass(t, f, in(longRecord(quarterly(20, rising))), true, "has not cut its dividend in 3 years")
	cut := func(y int) string { return []string{"0.30", "0.20", "0.26", "0.25", "0.25"}[min(y, 4)] }
	pass(t, f, in(longRecord(quarterly(20, cut))), false, "cut its dividend 1 years back: 0.8 a share, down from 1.04")
	pass(t, f, in(longRecord(quarterly(12, flat("0.25")))), false, "has 3 years of dividends, and 4 are needed to compare")
	// Two payments a year of 1.00 become four of 0.40: 2.00 a year down to
	// 1.60, a cut although each year has its usual number of payments.
	var change []Dividend
	for i := range 10 {
		change = append(change, Dividend{ExDate: fdate.AddDate(0, 0, -30-365*2-182*(9-i)), Amount: dec("1.00")})
	}
	for i := range 8 {
		change = append(change, Dividend{ExDate: fdate.AddDate(0, 0, -30-91*(7-i)), Amount: dec("0.40")})
	}
	pass(t, f, in(longRecord(change)), false, "cut its dividend 1 years back: 1.6 a share, down from 2")
	// A payment that drifts a few weeks stays in its own year.
	drift := quarterly(20, flat("0.25"))
	drift[15].ExDate = drift[15].ExDate.AddDate(0, 0, 25)
	pass(t, f, in(longRecord(drift)), true, "has not cut its dividend in 3 years")
	// Records that start partway through a year leave that year out.
	partial := &Research{Dividends: quarterly(20, rising), DividendsFrom: fdate.AddDate(-3, 0, 0)}
	pass(t, f, in(partial), false, "its dividend records reach back only to 2023-06-01, less than 4 years")
}

// withSpecial is divs with an extra payment of amount going ex ten days
// after divs[after], in date order.
func withSpecial(divs []Dividend, after int, amount string) ([]Dividend, Dividend) {
	sp := Dividend{ExDate: divs[after].ExDate.AddDate(0, 0, 10), Amount: dec(amount)}
	out := append(append(append([]Dividend{}, divs[:after+1]...), sp), divs[after+1:]...)
	return out, sp
}

// TestDividendNoCutLeavesOutSpecialPayments checks a special payment does
// not make the year after it look like a cut, a cut of the regular
// payments still fails with a special beside it, and a large raise on the
// stock's schedule is not taken for a special.
func TestDividendNoCutLeavesOutSpecialPayments(t *testing.T) {
	f := mustParse(t, config.RuleDividendNoCut, "years", "3").(DividendNoCut)
	in := func(divs []Dividend) Input {
		return Input{Symbol: "AAAA", Bars: onClose("50.00"), Research: longRecord(divs)}
	}
	rising := func(y int) string { return []string{"0.30", "0.28", "0.26", "0.25", "0.25"}[min(y, 4)] }
	// 1.00 extra two years back: that year's total of 2.04 would make the
	// next year's 1.12 a cut.
	divs, sp := withSpecial(quarterly(20, rising), 9, "1.00")
	pass(t, f, in(divs), true, "has not cut its dividend in 3 years, leaving out a special payment of 1 a share on "+
		sp.ExDate.Format(time.DateOnly))
	two, sp2 := withSpecial(divs, 15, "2.00")
	pass(t, f, in(two), true, "has not cut its dividend in 3 years, leaving out special payments of 1 a share on "+
		sp.ExDate.Format(time.DateOnly)+", 2 a share on "+sp2.ExDate.Format(time.DateOnly))
	// Older than the years compared, it is not named.
	old, _ := withSpecial(quarterly(28, rising), 1, "1.00")
	pass(t, f, in(old), true, "has not cut its dividend in 3 years")
	// The regular payments fell from 0.26 to 0.20: still a cut.
	cut := func(y int) string { return []string{"0.30", "0.20", "0.26", "0.25", "0.25"}[min(y, 4)] }
	hidden, _ := withSpecial(quarterly(20, cut), 13, "1.00")
	pass(t, f, in(hidden), false, "cut its dividend 1 years back: 0.8 a share, down from 1.04")
	// 0.25 a quarter raised to 0.65 and kept there is not special.
	raise := func(y int) string { return []string{"0.65", "0.25", "0.25", "0.25", "0.25"}[min(y, 4)] }
	pass(t, f, in(quarterly(20, raise)), true, "has not cut its dividend in 3 years")
}

// TestRegularDividends checks which payments are taken for special ones.
func TestRegularDividends(t *testing.T) {
	q := quarterly(12, flat("0.25"))
	extra, sp := withSpecial(q, 5, "3.00")
	if reg, spec := regularDividends(extra); len(spec) != 1 || !spec[0].ExDate.Equal(sp.ExDate) || len(reg) != 12 {
		t.Errorf("extra 3.00: %d regular, specials %v; want 12 and the one ten days after a payment", len(reg), spec)
	}
	// Large but on the schedule: one quarter of 3.00 in place of 0.25.
	big := quarterly(12, flat("0.25"))
	big[5].Amount = dec("3.00")
	if _, spec := regularDividends(big); len(spec) != 0 {
		t.Errorf("3.00 on the schedule taken for special: %v", spec)
	}
	// Off the schedule but small: an extra 0.40 is no special.
	small, _ := withSpecial(q, 5, "0.40")
	if _, spec := regularDividends(small); len(spec) != 0 {
		t.Errorf("extra 0.40 taken for special: %v", spec)
	}
	// Two payments of 1.00 a year become four of 0.40: none is special.
	var change []Dividend
	for i := range 6 {
		change = append(change, Dividend{ExDate: fdate.AddDate(0, 0, -30-365*2-182*(5-i)), Amount: dec("1.00")})
	}
	for i := range 8 {
		change = append(change, Dividend{ExDate: fdate.AddDate(0, 0, -30-91*(7-i)), Amount: dec("0.40")})
	}
	if _, spec := regularDividends(change); len(spec) != 0 {
		t.Errorf("schedule change taken for specials: %v", spec)
	}
	// One payment alone in its window is never special.
	if _, spec := regularDividends([]Dividend{{ExDate: fdate, Amount: dec("5")}}); len(spec) != 0 {
		t.Errorf("a lone payment taken for special: %v", spec)
	}
}

// TestTrailingDividendCountsTheYearByDate checks the trailing year is the
// payments of the year to date, whatever the count of payments in the two
// years before: a semi-annual payer whose latest is half a year old, and
// three payments over two years, still count two in the year.
func TestTrailingDividendCountsTheYearByDate(t *testing.T) {
	semi := []Dividend{
		{ExDate: fdate.AddDate(0, 0, -546), Amount: dec("1")},
		{ExDate: fdate.AddDate(0, 0, -364), Amount: dec("1")},
		{ExDate: fdate.AddDate(0, 0, -182), Amount: dec("1")},
	}
	if got := TrailingDividend(&Research{Dividends: semi}, fdate); got.String() != "2" {
		t.Errorf("semi-annual trailing = %s, want 2", got)
	}
	six := quarterly(6, flat("0.25"))
	if got := TrailingDividend(&Research{Dividends: six}, fdate); got.String() != "1" {
		t.Errorf("quarterly trailing = %s, want 1", got)
	}
	monthly := make([]Dividend, 30)
	for i := range monthly {
		monthly[i] = Dividend{ExDate: fdate.AddDate(0, -(29 - i), -3), Amount: dec("0.10")}
	}
	if got := TrailingDividend(&Research{Dividends: monthly}, fdate); got.String() != "1.2" {
		t.Errorf("monthly trailing = %s, want 1.2", got)
	}
	annual := []Dividend{{ExDate: fdate.AddDate(-1, 0, -20), Amount: dec("3")}, {ExDate: fdate.AddDate(0, 0, -20), Amount: dec("3")}}
	if got := TrailingDividend(&Research{Dividends: annual}, fdate); got.String() != "3" {
		t.Errorf("annual trailing = %s, want 3", got)
	}
}

func TestMinDividendYield(t *testing.T) {
	f := mustParse(t, config.RuleMinDividendYield, "min", "0.02").(MinDividendYield)
	r := longRecord(quarterly(12, flat("0.25"))) // 1.00 a year
	pass(t, f, Input{Symbol: "AAAA", Bars: onClose("50.00"), Research: r}, true, "yields 2%")
	pass(t, f, Input{Symbol: "AAAA", Bars: onClose("50.01"), Research: r}, false, "yields 2%, below 2%")
	pass(t, f, Input{Symbol: "AAAA", Bars: onClose("40.00"), Research: r}, true, "yields 2.5%")
	pass(t, f, Input{Symbol: "AAAA", Bars: onClose("40.00"), Research: longRecord(nil)}, false, "pays no dividend now")
}

func TestMaxPayoutRatio(t *testing.T) {
	f := mustParse(t, config.RuleMaxPayoutRatio, "max", "0.75").(MaxPayoutRatio)
	r := func(eps string) *Research {
		x := longRecord(quarterly(12, flat("0.25")))
		x.Fundamentals = dated(&Fundamentals{}, fdate.AddDate(0, -2, 0))
		if eps != "" {
			x.Fundamentals.EPS = decPtr(eps)
		}
		return x
	}
	in := func(x *Research) Input { return Input{Symbol: "AAAA", Bars: onClose("50.00"), Research: x} }
	pass(t, f, in(r("2.00")), true, "pays out 50% of its earnings")
	pass(t, f, in(r("1.34")), true, "pays out 75% of its earnings")
	pass(t, f, in(r("1.00")), false, "pays out 100% of its earnings, above 75%")
	pass(t, f, in(r("-1.00")), false, "its earnings per share are not above zero")
	pass(t, f, in(r("")), false, "its filings give no earnings per share")
}

func TestMaxPE(t *testing.T) {
	f := mustParse(t, config.RuleMaxPE, "max", "25").(MaxPE)
	in := func(eps string) Input {
		return Input{Symbol: "AAAA", Bars: onClose("100.00"), Research: &Research{
			Fundamentals: dated(&Fundamentals{EPS: decPtr(eps)}, fdate.AddDate(0, -3, 0))}}
	}
	pass(t, f, in("4.00"), true, "trades at 25 times earnings")
	pass(t, f, in("3.99"), false, "trades at 25.1 times earnings, above 25")
	pass(t, f, in("0"), false, "its earnings per share are not above zero")
}

func TestMinReturnOnEquity(t *testing.T) {
	f := mustParse(t, config.RuleMinReturnOnEquity, "min", "0.15").(MinReturnOnEquity)
	in := func(ni, eq string) Input {
		return Input{Symbol: "AAAA", Bars: onClose("10.00"), Research: &Research{
			Fundamentals: dated(&Fundamentals{NetIncome: decPtr(ni), Equity: decPtr(eq)}, fdate.AddDate(0, -3, 0))}}
	}
	pass(t, f, in("150", "1000"), true, "returns 15% on equity")
	pass(t, f, in("149", "1000"), false, "returns 14.9% on equity, below 15%")
	pass(t, f, in("150", "-10"), false, "its shareholders' equity is not above zero")
}

func TestMaxDebtToEquity(t *testing.T) {
	f := mustParse(t, config.RuleMaxDebtToEquity, "max", "1.5").(MaxDebtToEquity)
	in := func(debt string) Input {
		fu := dated(&Fundamentals{Equity: decPtr("1000")}, fdate.AddDate(0, -3, 0))
		if debt != "" {
			fu.LongTermDebt = decPtr(debt)
		}
		return Input{Symbol: "AAAA", Bars: onClose("10.00"), Research: &Research{Fundamentals: fu}}
	}
	pass(t, f, in("1500"), true, "has 1.5 of debt to equity")
	pass(t, f, in("1501"), false, "has 1.5 of debt to equity, above 1.5")
	pass(t, f, in("0"), true, "has 0 of debt to equity")
	pass(t, f, in(""), false, "its filings give no long-term debt figure")

	// Debt given only in the annual report is set against that report's
	// equity, and fails once it is too old.
	annual := in("1400")
	annual.Research.Fundamentals.EquityAtDebt = decPtr("700")
	pass(t, f, annual, false, "has 2 of debt to equity, above 1.5")
	annual.Research.Fundamentals.EquityAtDebt = decPtr("1000")
	annual.Research.Fundamentals.Ends.LongTermDebt = fdate.AddDate(0, -16, 0)
	if ok, why := f.Pass(annual); ok || !strings.Contains(why, "its latest long-term debt is for a period ending") {
		t.Errorf("old debt: %v %q", ok, why)
	}
}

func TestPositiveFreeCashFlow(t *testing.T) {
	f := mustParse(t, config.RulePositiveFreeCash, "years", "3").(PositiveFreeCashFlow)
	year := func(y int, fcf string) FiscalYear {
		fy := FiscalYear{End: time.Date(y, 12, 31, 0, 0, 0, 0, time.UTC)}
		if fcf != "" {
			fy.FreeCashFlow = decPtr(fcf)
		}
		return fy
	}
	in := func(years ...FiscalYear) Input {
		return Input{Symbol: "AAAA", Bars: onClose("10.00"), Research: &Research{
			Fundamentals: dated(&Fundamentals{Years: years}, fdate.AddDate(0, -3, 0))}}
	}
	pass(t, f, in(year(2022, "-5"), year(2023, "1"), year(2024, "2"), year(2025, "3")), true,
		"had free cash flow in each of its last 3 fiscal years")
	pass(t, f, in(year(2023, "1"), year(2024, "0"), year(2025, "3")), false, "had no free cash flow in the year to 2024-12-31")
	pass(t, f, in(year(2023, "1"), year(2024, ""), year(2025, "3")), false, "its filings give no free cash flow for the year to 2024-12-31")
	pass(t, f, in(year(2024, "1"), year(2025, "3")), false, "has 2 fiscal years in its filings, fewer than 3")
}

// TestFundamentalsFiltersFailClosed checks every SEC-figure filter fails
// without figures, and with figures older than 15 months.
func TestFundamentalsFiltersFailClosed(t *testing.T) {
	filters := []FilterRule{
		mustParse(t, config.RuleMaxPayoutRatio, "max", "0.75").(FilterRule),
		mustParse(t, config.RuleMaxPE, "max", "25").(FilterRule),
		mustParse(t, config.RuleMinReturnOnEquity, "min", "0.15").(FilterRule),
		mustParse(t, config.RuleMaxDebtToEquity, "max", "1").(FilterRule),
		mustParse(t, config.RulePositiveFreeCash, "years", "1").(FilterRule),
	}
	none := Input{Symbol: "AAAA", Bars: onClose("10.00"), Research: &Research{NoFundamentals: "no SEC figures: an ETF, a fund or a foreign filer"}}
	stale := Input{Symbol: "AAAA", Bars: onClose("10.00"), Research: &Research{
		Fundamentals: dated(&Fundamentals{EPS: decPtr("1"), NetIncome: decPtr("1"), Equity: decPtr("1")}, fdate.AddDate(0, -16, 0))}}
	for _, f := range filters {
		if ok, why := f.Pass(none); ok || !strings.Contains(why, "no SEC figures") {
			t.Errorf("%s without figures: %v %q", f.Type(), ok, why)
		}
		if ok, why := f.Pass(stale); ok || !strings.Contains(why, "more than 15 months ago") {
			t.Errorf("%s with stale figures: %v %q", f.Type(), ok, why)
		}
		if ok, _ := f.Pass(Input{Symbol: "AAAA", Bars: onClose("10.00")}); ok {
			t.Errorf("%s with no research passed", f.Type())
		}
	}
}

// TestAFailingFilterHoldsBackOnlyEntries checks that a failing filter turns
// any signal rule's buy into no change with the filter's reason, gives a
// holding's hold the reason it no longer passes, and never stops a sell or
// a stop.
func TestAFailingFilterHoldsBackOnlyEntries(t *testing.T) {
	def := config.StrategyDef{Name: "s", Stocks: []string{"AAAA"}, Rules: []config.Rule{
		{Type: config.RuleBuyAndHold, Settings: settings("rebuy_after_days", "5")},
		{Type: config.RuleMinDividendYield, Settings: settings("min", "0.02")},
		{Type: config.RuleFixedStop, Settings: settings("distance", "0.10")},
	}}
	set, err := ParseSet(def)
	if err != nil {
		t.Fatal(err)
	}
	poor := longRecord(quarterly(12, flat("0.01")))
	rich := longRecord(quarterly(12, flat("0.50")))
	run := func(in Input) Verdict {
		t.Helper()
		v, err := set.Combine([]Input{in}, nil)
		if err != nil {
			t.Fatal(err)
		}
		return v[0]
	}
	v := run(Input{Symbol: "AAAA", Bars: onClose("50.00"), Research: poor})
	if v.Action != ActionNone || v.Rule != config.RuleMinDividendYield || v.Reason != "min_dividend_yield: yields 0.08%, below 2%" {
		t.Errorf("held-back buy = %+v", v)
	}
	v = run(Input{Symbol: "AAAA", Bars: onClose("50.00"), Research: rich})
	if v.Action != ActionEntry || v.Outcome != Buy {
		t.Errorf("passing buy = %+v", v)
	}
	v = run(Input{Symbol: "AAAA", Bars: onClose("50.00"), Research: poor, Holding: held("50.00")})
	if v.Action != ActionNone || v.Reason != "min_dividend_yield: no longer passes: yields 0.08%, below 2%" {
		t.Errorf("held stock failing = %+v", v)
	}
	v = run(Input{Symbol: "AAAA", Bars: onClose("40.00"), Research: poor, Holding: held("50.00")})
	if v.Action != ActionStopSell {
		t.Errorf("stop sell was filtered: %+v", v)
	}
	v = run(Input{Symbol: "AAAA", Bars: onClose("50.00"), Research: poor, Holding: held("50.00"), Unlisted: true})
	if v.Action != ActionSell {
		t.Errorf("leave-the-list sell was filtered: %+v", v)
	}
}

func TestSizeShareOfCapital(t *testing.T) {
	r := mustParse(t, config.RuleSizeShareOfCapital, "share", "0.045").(SizeShareOfCapital)
	whole, err := r.Size(SizeInput{Symbol: "AAAA", Price: price("10.00"), Capital: money.MustParseMoney("2500.00"), Policy: money.WholeShares})
	if err != nil {
		t.Fatal(err)
	}
	if whole.Quantity.String() != "11" || whole.Reason != "112.50 (4.5% of 2500.00) at 10.00 a share buys 11 shares" {
		t.Errorf("size = %s %q", whole.Quantity, whole.Reason)
	}
	none, err := r.Size(SizeInput{Symbol: "AAAA", Price: price("10.00"), Policy: money.WholeShares})
	if err != nil || !none.Quantity.IsZero() {
		t.Errorf("no capital: %v %v", none, err)
	}
	if _, err := r.Size(SizeInput{Symbol: "AAAA", Capital: money.MustParseMoney("100.00"), Policy: money.WholeShares}); err == nil {
		t.Error("a zero price was accepted")
	}
}

func TestNumberSetting(t *testing.T) {
	for _, bad := range []string{"0", "-1", "1001", "1e3", "abc"} {
		if _, err := Parse(config.Rule{Type: config.RuleMaxPE, Settings: settings("max", bad)}); err == nil {
			t.Errorf("max_pe max %q was accepted", bad)
		}
	}
	if _, err := Parse(config.Rule{Type: config.RuleMaxPE, Settings: settings("max", "1000")}); err != nil {
		t.Error(err)
	}
}

// dated sets a Fundamentals' PeriodEnd and every figure's end to end.
func dated(fu *Fundamentals, end time.Time) *Fundamentals {
	fu.PeriodEnd = end
	fu.Ends = FigureEnds{Revenue: end, NetIncome: end, GrossProfit: end, OperatingIncome: end,
		OperatingCashFlow: end, CapitalSpending: end, EPS: end, Equity: end, LongTermDebt: end, SharesOutstanding: end}
	return fu
}

// TestEachFigureMustBeCurrent checks a filter fails on an old figure even
// when another figure, and so PeriodEnd, is recent: a company can stop
// tagging one figure and go on filing the rest.
func TestEachFigureMustBeCurrent(t *testing.T) {
	recent, old := fdate.AddDate(0, -3, 0), fdate.AddDate(0, -30, 0)
	fu := dated(&Fundamentals{EPS: decPtr("10"), NetIncome: decPtr("500"), Equity: decPtr("1000"), LongTermDebt: decPtr("10")}, recent)
	fu.Ends.EPS, fu.Ends.NetIncome = old, old
	in := Input{Symbol: "AAAA", Bars: onClose("10.00"), Research: &Research{Fundamentals: fu}}
	want := "for a period ending 2023-12-01, more than 15 months ago"
	for _, f := range []FilterRule{MaxPE{Max: decimal.NewFromInt(25)}, MinReturnOnEquity{Min: decimal.RequireFromString("0.15")}} {
		if ok, why := f.Pass(in); ok || !strings.Contains(why, want) {
			t.Errorf("%s: %v %q", f.Type(), ok, why)
		}
	}
	if ok, why := (MaxDebtToEquity{Max: decimal.NewFromInt(1)}).Pass(in); !ok {
		t.Errorf("max_debt_to_equity reads only recent figures, and failed: %q", why)
	}
	fu.Years = []FiscalYear{{End: time.Date(2024, 9, 30, 0, 0, 0, 0, time.UTC), FreeCashFlow: decPtr("1")}}
	if ok, why := (PositiveFreeCashFlow{Years: 1}).Pass(in); ok || !strings.Contains(why, "ended 2024-09-30, more than 18 months ago") {
		t.Errorf("positive_free_cash_flow on an old year: %v %q", ok, why)
	}
}

// TestPastDividends checks a one-off payment is set apart by its own amount,
// and that a year of unlike payments, a lone one and a new payer are marked.
func TestPastDividends(t *testing.T) {
	paid, _ := withSpecial(quarterly(12, flat("0.25")), 10, "3.00")
	extra := &Research{Dividends: paid}
	if got := TrailingDividend(extra, fdate); got.String() != "4" {
		t.Errorf("trailing = %s, want 4", got)
	}
	// The same payment halfway between two others is not told apart.
	q := quarterly(12, flat("0.25"))
	mid := Dividend{ExDate: q[10].ExDate.Add(q[11].ExDate.Sub(q[10].ExDate) / 2), Amount: dec("3.00")}
	between := slices.Insert(slices.Clone(q), 11, mid)
	for name, x := range map[string]struct {
		r                *Research
		regular, special string
		uneven, isNew    bool
	}{
		"quarterly":       {&Research{Dividends: q}, "1", "0", false, false},
		"with a one-off":  {extra, "1", "3", false, false},
		"one-off between": {&Research{Dividends: between}, "4", "0", true, false},
		"one payment":     {&Research{Dividends: q[11:]}, "0.25", "0", true, false},
		"new payer":       {&Research{Dividends: q[10:]}, "0", "0", false, true},
		"stopped paying":  {&Research{Dividends: q[:4]}, "0", "0", false, false},
		"none":            {&Research{}, "0", "0", false, false},
		"no research":     {nil, "0", "0", false, false},
	} {
		got := PastDividends(x.r, fdate)
		if got.Regular.String() != x.regular || got.Special.String() != x.special || got.Uneven() != x.uneven || got.New != x.isNew {
			t.Errorf("%s = %+v (uneven %v), want %+v", name, got, got.Uneven(), x)
		}
	}
}

// TestDividendCut checks a real cut shows and the rounding of a split does not.
func TestDividendCut(t *testing.T) {
	latest := func(before, after string) *Research {
		return &Research{DividendsFrom: fdate.AddDate(-20, 0, 0), Dividends: quarterly(12, func(yearBack int) string {
			if yearBack > 0 {
				return before
			}
			return after
		})}
	}
	if now, before, cut := DividendCut(latest("0.25", "0.20"), fdate, 2); !cut || now.String() != "0.8" || before.String() != "1" {
		t.Errorf("a cut = %s from %s, %v", now, before, cut)
	}
	first := &Research{DividendsFrom: fdate.AddDate(-20, 0, 0), Dividends: append([]Dividend{{ExDate: fdate.AddDate(-12, 0, 0), Amount: dec("5")}}, quarterly(4, flat("0.25"))...)}
	for name, r := range map[string]*Research{"split rounding": latest("0.0833333333", "0.0833"), "a raise": latest("0.20", "0.25"), "a first dividend after years of none": first, "no record": {}, "no research": nil} {
		if _, _, cut := DividendCut(r, fdate, 2); cut {
			t.Errorf("%s taken for a cut", name)
		}
	}
}
