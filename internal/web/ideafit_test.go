package web

import (
	"strings"
	"testing"

	"github.com/alexherrero/sherwood/internal/config"
	"github.com/alexherrero/sherwood/internal/feed"
)

// Every strategy, symbol and figure below is made up.

func rule(name string, settings ...string) config.Rule {
	r := config.Rule{Type: name, Settings: map[string]config.Scalar{}}
	for i, value := range settings {
		if i%2 == 1 {
			r.Settings[settings[i-1]] = config.NewScalar(value)
		}
	}
	return r
}

func ideaStrategies() []config.StrategyDef {
	return []config.StrategyDef{
		{Name: "trend", Stocks: []string{"AAA"}, IncludeWatchlist: true, Rules: []config.Rule{
			rule(config.RuleMovingAverageCross, "fast_days", "20", "slow_days", "50")}},
		{Name: "coins", Stocks: []string{"CRYPTO:BTC"}, Rules: []config.Rule{rule(config.RuleMaxPE, "max", "25")}},
		{Name: "income", Stocks: []string{"AAA"}, Rules: []config.Rule{
			rule(config.RuleBuyAndHold, "rebuy_after_days", "60"),
			rule(config.RuleDividendHistory, "years", "10"),
			rule(config.RuleDividendNoCut, "years", "5"),
			rule(config.RuleMinDividendYield, "min", "0.025"),
			rule(config.RuleMaxPayoutRatio, "max", "0.80"),
			rule(config.RulePositiveFreeCash, "years", "3")}},
		{Name: "quality", Stocks: []string{"CANDA"}, Rules: []config.Rule{
			rule(config.RuleBuyAndHold, "rebuy_after_days", "60"),
			rule(config.RuleMinReturnOnEquity, "min", "0.15"),
			rule(config.RuleMaxDebtToEquity, "max", "1.5"),
			rule(config.RuleMaxPE, "max", "25")}},
	}
}

func count(n int) *int { return &n }

func ideaFigures() *feed.Figures {
	return &feed.Figures{Price: "50.00", PriceDate: "2026-11-13", PeriodEnd: "2026-09-30",
		EPS: "2.50", NetIncome: "400", Equity: "2000", LongTermDebt: "1000", DividendTTM: "1.00",
		DividendYears: count(14), DividendYearsUncut: count(3),
		FreeCashFlow: []feed.CashYear{{End: "2024-12-31", Amount: "10"}, {End: "2025-12-31", Amount: "20"}}}
}

// lines writes fits as "strategy: words" and then "  outcome: test" lines.
func lines(fs []fitView) string {
	var b strings.Builder
	for _, f := range fs {
		b.WriteString(f.Strategy + ": " + f.Words + "\n")
		for _, t := range f.Tests {
			b.WriteString("  " + t.Outcome + ": " + t.Words + "\n")
		}
	}
	return b.String()
}

func TestAnIdeaIsHeldAgainstEachStrategysOwnTests(t *testing.T) {
	got := fits(ideaStrategies(), "CANDA", ideaFigures())
	want := `quality: Passes all 3 tests
  Passed: Returns 20% on equity.
  Passed: Has 0.5 of debt to equity.
  Passed: Trades at 20 times earnings.
income: Passes 2 of 5 tests, 1 not known
  Passed: Has paid a dividend for 14 years in a row.
  Not met: Has gone 3 years without cutting its dividend, fewer than 5.
  Not met: Yields 2%, below 2.5%.
  Passed: Pays out 40% of its earnings.
  Not known: No free cash flow for each of its last 3 fiscal years was found.
trend: Has no tests on a company's figures
`
	if s := lines(got); s != want {
		t.Errorf("fits:\n%s\nwant:\n%s", s, want)
	}
	if len(got) != 3 {
		t.Fatalf("%d strategies, want 3", len(got))
	}
	for i, want := range []string{"CANDA is on its list.", "It buys only the stocks on its own list, and CANDA is not on it.",
		"It also runs over the watchlist, so it may buy CANDA if you add it."} {
		if got[i].Reach != want {
			t.Errorf("%s reach = %q, want %q", got[i].Strategy, got[i].Reach, want)
		}
	}
	if got[0].Signal != "" || !strings.HasPrefix(got[2].Signal, "Buys when the fast average") {
		t.Errorf("signals = %q and %q", got[0].Signal, got[2].Signal)
	}
}

// A figure nobody found, or one from old results, is not a failed test.
func TestAMissingOrOldFigureIsNotKnown(t *testing.T) {
	bare := &feed.Figures{Price: "50.00", PriceDate: "2026-11-13", PeriodEnd: "2026-09-30"}
	old := ideaFigures()
	old.PeriodEnd, old.FreeCashFlow = "2025-06-30", []feed.CashYear{
		{End: "2022-12-31", Amount: "1"}, {End: "2023-12-31", Amount: "1"}, {End: "2024-12-31", Amount: "1"}}
	for _, f := range fits(ideaStrategies(), "CANDA", bare) {
		for _, test := range f.Tests {
			if test.Outcome != fitUnknown {
				t.Errorf("with no figures, %s says %s: %s", f.Strategy, test.Outcome, test.Words)
			}
		}
	}
	got := lines(fits(ideaStrategies(), "CANDA", old))
	for _, want := range []string{"Not known: No recent net income was found.", "Not known: No recent long-term debt was found.",
		"Not known: No recent earnings per share was found.", "Not known: No free cash flow for each"} {
		if !strings.Contains(got, want) {
			t.Errorf("old results lack %q:\n%s", want, got)
		}
	}
	if fits(ideaStrategies(), "CANDA", nil) != nil {
		t.Error("an idea with no figures was held against the strategies")
	}
}

func TestACompanyThatLosesMoneyOrPaysNothingFails(t *testing.T) {
	f := ideaFigures()
	f.EPS, f.NetIncome, f.DividendTTM, f.DividendYears = "-1", "-100", "0", count(0)
	got := lines(fits(ideaStrategies(), "CANDA", f))
	for _, want := range []string{"Not met: Returns -5% on equity, below 15%.", "Not met: Its earnings per share are not above zero.",
		"Not met: Pays no dividend now.", "Not met: Has paid a dividend for 0 years in a row, fewer than 10."} {
		if !strings.Contains(got, want) {
			t.Errorf("lacks %q:\n%s", want, got)
		}
	}
}

func TestTheWholeCaseShowsUnderAnIdea(t *testing.T) {
	f := newFixtureWith(t, config.ModePaper, func(_ *fixture, c *Config) {
		c.Strategy = &config.Strategy{Strategies: ideaStrategies()}
	})
	full := candidate("CANDA", "A made-up summary.", src("https://news.example.com/a", "A page")...)
	full.Case = &feed.Case{Why: "Why " + markup, Strengths: []string{"Strong " + markup}, Weaknesses: []string{"Weak " + markup},
		Figures: ideaFigures()}
	fund := candidate("CANDB", "A made-up fund.", src("https://news.example.com/b", "B page")...)
	fund.Case = &feed.Case{Why: "Because.", Strengths: []string{"Cheap to own."}, Weaknesses: []string{"Narrow."}}
	f.saveFeed(f.clock.Now(), full, fund, candidate("CANDC", "Summary only.", src("https://news.example.com/c", "C page")...))

	body := f.page(ideasPath)
	wantIn(t, body, "Why it came up", "What's strong", "What's not", "How it fits your strategies",
		"Why &lt;script&gt;", "Strong &lt;script&gt;", "Weak &lt;script&gt;",
		"<strong>quality</strong>", "Passes all 3 tests", "for results to 30 Sep 2026",
		`<span class="badge badge--blocked">Not met</span>`, `<span class="badge">Not known</span>`,
		"This idea came without company figures", "This idea came with its summary only.")
	wantNotIn(t, body, "<script>alert(1)", "<strong>coins</strong>")
}
