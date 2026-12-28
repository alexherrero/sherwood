package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/shopspring/decimal"

	"github.com/alexherrero/sherwood/internal/backtest"
	"github.com/alexherrero/sherwood/internal/clock"
	"github.com/alexherrero/sherwood/internal/config"
	"github.com/alexherrero/sherwood/internal/prices"
	"github.com/alexherrero/sherwood/internal/prices/pricestest"
	"github.com/alexherrero/sherwood/internal/rules"
)

// skillDir is the setup skill's folder, relative to this package.
var skillDir = filepath.Join("..", "..", ".claude", "skills", "strategy-setup")

// fakeToken stands in for a Tiingo token. It must never reach the output.
const fakeToken = "fake-tiingo-token-for-tests-only" //nolint:gosec // a made-up value, not a credential

func runCmd(t *testing.T, e env, args ...string) (string, string, error) {
	t.Helper()
	var out, errOut bytes.Buffer
	e.args = args
	if e.getenv == nil {
		e.getenv = func(string) string { return "" }
	}
	e.stdout, e.stderr = &out, &errOut
	if e.clock == nil {
		e.clock = clock.NewFake(covered)
	}
	err := run(context.Background(), e)
	return out.String(), errOut.String(), err
}

func TestRulesListsEveryRuleType(t *testing.T) {
	out, _, err := runCmd(t, env{}, "rules")
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range rules.Definitions() {
		if !strings.Contains(out, d.Type+" ("+string(d.Kind)+" rule)") {
			t.Errorf("rules output lacks %s", d.Type)
		}
		for _, s := range d.Settings {
			if !strings.Contains(out, "  "+s.Name+" ("+s.Range()+"): ") {
				t.Errorf("rules output lacks %s's setting %s", d.Type, s.Name)
			}
		}
	}
}

func TestCheckStrategyAcceptsTheExample(t *testing.T) {
	f := writeExamples(t, nil, nil)
	out, _, err := runCmd(t, env{}, "check-strategy", "-strategy", f.strategy)
	if err != nil {
		t.Fatal(err)
	}
	s, err := config.LoadStrategy(f.strategy)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"is valid", "strategy hash: " + s.Hash, "- example-trend: capital 1000.00, stocks AAPL, MSFT",
		"limits, against example-trend's book: max_holdings 10, max_order_value 100.00 (top level)",
		"daily_loss_limit 50.00 (top level)", "max_loss_from_peak 0.10, daily_loss_limit 20.00, max_sector_share 0.30 (top level)"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "note:") {
		t.Errorf("the example should give no notes:\n%s", out)
	}
}

// A strategy file written before task 013 gives each strategy a share of the
// account; check-strategy refuses it and names capital.
func TestCheckStrategyRefusesPortfolioShare(t *testing.T) {
	f := writeExamples(t, nil, func(s string) string {
		return replaceOnce(t, s, "    capital: \"500.00\"\n", "    portfolio_share: 0.30\n")
	})
	out, _, err := runCmd(t, env{}, "check-strategy", "-strategy", f.strategy)
	if !errors.Is(err, config.ErrInvalid) {
		t.Fatalf("err = %v, want ErrInvalid", err)
	}
	if !strings.Contains(err.Error(), `strategy "example-pullback": portfolio_share is no longer used`) ||
		!strings.Contains(err.Error(), `Replace portfolio_share with capital`) {
		t.Errorf("error does not name capital: %v", err)
	}
	if out != "" {
		t.Errorf("a failed check printed %q", out)
	}
}

func TestCheckStrategyNamesBadRuleSettings(t *testing.T) {
	f := writeExamples(t, nil, func(s string) string {
		return replaceOnce(t, s, "          high_days: 20\n", "")
	})
	out, _, err := runCmd(t, env{}, "check-strategy", "-strategy", f.strategy)
	if !errors.Is(err, config.ErrInvalid) {
		t.Fatalf("err = %v, want ErrInvalid", err)
	}
	if !strings.Contains(err.Error(), `strategy "example-pullback": rules[0] (pullback): high_days is missing`) {
		t.Errorf("error does not name the setting: %v", err)
	}
	if out != "" {
		t.Errorf("a failed check printed %q", out)
	}
}

func TestCheckStrategyNotesAStrategyThatCannotBuyOrStop(t *testing.T) {
	f := writeExamples(t, nil, func(s string) string {
		s = replaceOnce(t, s, "      - type: trailing_stop\n        settings:\n          distance: 0.10\n", "")
		return replaceOnce(t, s, "      - type: size_fixed_amount\n        settings:\n          amount: \"100.00\"\n", "")
	})
	out, _, err := runCmd(t, env{}, "check-strategy", "-strategy", f.strategy)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"note: example-trend has no sizing rule, so it never buys.", "note: example-trend has no stop rule"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
}

// trend_blend sizes its own orders, so its strategy buys without a sizing rule.
func TestCheckStrategyKnowsTrendBlendSizesItself(t *testing.T) {
	path := filepath.Join(t.TempDir(), "strategy.yaml")
	if err := os.WriteFile(path, []byte(`version: 1
limits: {max_stock_share: 0.60, max_order_value: "900.00", max_orders_per_day: 5, daily_loss_limit: "100.00", max_loss_from_peak: 0.20,
  max_limit_distance: 0.05, buy_limit_margin: 0.01, fractional_shares: true, price_cross_check_tolerance: 0.02, min_paper_weeks: 4}
watchlist: []
strategies:
  - name: test-blend
    capital: "1000.00"
    stocks: [AAA]
    limits: {max_holdings: 1}
    rules:
      - type: trend_blend
        settings: {max_share: 0.50, volatility: 0.40, step: 0.05}
`), 0o600); err != nil {
		t.Fatal(err)
	}
	out, _, err := runCmd(t, env{}, "check-strategy", "-strategy", path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "never buys") || !strings.Contains(out, "note: test-blend has no stop rule") {
		t.Errorf("output:\n%s", out)
	}
}

// The skill's example output must pass the same checks start-up runs.
func TestSkillExampleStrategyValidates(t *testing.T) {
	path := filepath.Join(skillDir, "example-strategy.yaml")
	s, err := config.LoadStrategy(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := rules.Validate(s); err != nil {
		t.Fatal(err)
	}
	out, _, err := runCmd(t, env{}, "check-strategy", "-strategy", path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "note:") {
		t.Errorf("the skill's example should give no notes:\n%s", out)
	}
	// Its stocks are made-up placeholders such as TECH1, not real symbols.
	placeholder := regexp.MustCompile(`^[A-Z]{4}[0-9]$`)
	for _, def := range s.Strategies {
		for _, sym := range def.Stocks {
			if !placeholder.MatchString(sym) {
				t.Errorf("strategy %s: %q is not a placeholder symbol", def.Name, sym)
			}
		}
	}
	// The watchlist holds the same kind of placeholders.
	for _, sym := range s.Watchlist {
		if !placeholder.MatchString(sym) {
			t.Errorf("watchlist: %q is not a placeholder symbol", sym)
		}
	}
	if !strings.Contains(out, "include_watchlist: example-pullback also runs its rules over the watchlist") {
		t.Errorf("check-strategy does not show the strategy that opts in to the watchlist:\n%s", out)
	}
}

// The skill must stay in step with the rule library and the commands it runs.
func TestSkillNamesEveryRuleTypeAndCommand(t *testing.T) {
	b, err := os.ReadFile(filepath.Join(skillDir, "SKILL.md")) //nolint:gosec // a fixed file in this repo
	if err != nil {
		t.Fatal(err)
	}
	text := string(b)
	for _, name := range rules.Types() {
		if !strings.Contains(text, "`"+name+"`") {
			t.Errorf("SKILL.md does not mention rule type %s", name)
		}
	}
	for _, cmd := range []string{rulesCommand, checkStrategyCommand, fetchBarsCommand, backtestCommand} {
		if !strings.Contains(text, `"$WORK/sherwood" `+cmd) {
			t.Errorf("SKILL.md does not run sherwood %s", cmd)
		}
	}
	if !strings.Contains(text, "not financial advice") {
		t.Error("SKILL.md does not say its output is not financial advice")
	}
}

// A privacy scan of the skill: no email address, home folder, key-like
// string or broker host in anything it ships.
func TestSkillHasNothingPersonal(t *testing.T) {
	bad := map[string]*regexp.Regexp{
		"email address": regexp.MustCompile(`[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\.[A-Za-z]{2,}`),
		"home folder":   regexp.MustCompile(`/Users/[A-Za-z]|/home/[A-Za-z]`),
		"key-like text": regexp.MustCompile(`[A-Za-z0-9_\-]{32,}`),
		"broker host":   regexp.MustCompile(`(?i)robinhood\.com`),
	}
	entries, err := os.ReadDir(skillDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) == 0 {
		t.Fatal("the skill folder is empty")
	}
	for _, e := range entries {
		b, err := os.ReadFile(filepath.Join(skillDir, e.Name())) //nolint:gosec // a fixed file in this repo
		if err != nil {
			t.Fatal(err)
		}
		for what, re := range bad {
			if m := re.Find(b); m != nil {
				t.Errorf("%s holds %s: %q", e.Name(), what, m)
			}
		}
	}
}

// fakeTiingo returns an env whose fetch-bars source is src, and records the
// token it was given.
func fakeTiingo(src prices.Source, gotToken *string) env {
	return env{priceSources: func(k config.PriceKeys) (prices.Source, prices.Source) {
		*gotToken = k.TiingoToken.Reveal()
		return src, nil
	}}
}

func TestFetchBarsRoundTripsThroughTheBacktester(t *testing.T) {
	f := writeExamples(t, nil, nil)
	symbols := []string{"AAPL", "KO", "MSFT"}
	orig := filepath.Join(f.dir, "orig")
	if err := os.Mkdir(orig, 0o700); err != nil {
		t.Fatal(err)
	}
	writeBars(t, orig, symbols...)
	loaded, err := backtest.LoadCSVDir(orig, symbols)
	if err != nil {
		t.Fatal(err)
	}
	src := pricestest.New("tiingo")
	for _, sym := range symbols {
		for _, b := range loaded[sym] {
			b.Symbol = sym
			src.Add(b)
		}
	}
	var token string
	e := fakeTiingo(src, &token)
	e.getenv = func(k string) string {
		if k == envTiingoToken {
			return fakeToken
		}
		return ""
	}
	out := filepath.Join(f.dir, "bars")
	stdout, stderr, err := runCmd(t, e, "fetch-bars", "-strategy", f.strategy, "-out", out, "-from", "2024-01-01", "-to", "2024-12-31")
	if err != nil {
		t.Fatal(err)
	}
	if token != fakeToken {
		t.Errorf("source got token %q, want the environment's", token)
	}
	if strings.Contains(stdout+stderr, fakeToken) {
		t.Error("the token reached the output")
	}
	for _, sym := range symbols {
		want, _ := os.ReadFile(filepath.Join(orig, sym+".csv")) //nolint:gosec // a test temp file
		got, err := os.ReadFile(filepath.Join(out, sym+".csv")) //nolint:gosec // a test temp file
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, want) {
			t.Errorf("%s.csv differs from the bars the source gave", sym)
		}
	}
	if !strings.Contains(stdout, "wrote 3 bars files") || !strings.Contains(stdout, "AAPL: 220 bars from 2024-01-02") {
		t.Errorf("unexpected output:\n%s", stdout)
	}
	report, _, err := backtestRun(t, "-strategy", f.strategy, "-bars", out, "-capital", "10000.00")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(report, "example-trend") {
		t.Errorf("back-test report lacks the strategy:\n%s", report)
	}
}

func TestFetchBarsDefaultsToTheLastClosedDate(t *testing.T) {
	f := writeExamples(t, nil, nil)
	src := pricestest.New("tiingo")
	for _, sym := range []string{"AAPL", "KO", "MSFT"} {
		src.Add(pricestest.Bar(sym, "2026-11-13", "10.00", "10.50", "9.50", "10.25", 100))
	}
	var token string
	e := fakeTiingo(src, &token)
	e.getenv = func(k string) string {
		if k == envTiingoToken {
			return fakeToken
		}
		return ""
	}
	// covered is 10:00 Eastern on Monday 16 November 2026, before the close,
	// so the last closed date is Friday the 13th.
	if _, _, err := runCmd(t, e, "fetch-bars", "-strategy", f.strategy, "-out", filepath.Join(f.dir, "bars"), "-from", "2026-11-01"); err != nil {
		t.Fatal(err)
	}
	calls := src.Calls()
	if len(calls) != 3 {
		t.Fatalf("calls = %v, want one per stock", calls)
	}
	for _, c := range calls {
		if c.From != "2026-11-01" || c.To != "2026-11-13" {
			t.Errorf("call %+v, want 2026-11-01 to 2026-11-13", c)
		}
	}

	if got, err := lastClosedDate(covered.Add(7 * time.Hour)); err != nil || got.Format(clock.DateLayout) != "2026-11-16" {
		t.Errorf("after the close: %v, %v; want 2026-11-16", got, err)
	}
}

func TestFetchBarsTokenFile(t *testing.T) {
	f := writeExamples(t, nil, nil)
	src := pricestest.New("tiingo")
	for _, sym := range []string{"AAPL", "KO", "MSFT"} {
		src.Add(pricestest.Bar(sym, "2026-11-13", "10.00", "10.50", "9.50", "10.25", 100))
	}
	tokenFile := filepath.Join(f.dir, "tiingo-token")
	if err := os.WriteFile(tokenFile, []byte(fakeToken+"\n"), 0o644); err != nil { //nolint:gosec // testing the refusal
		t.Fatal(err)
	}
	var token string
	args := []string{"fetch-bars", "-strategy", f.strategy, "-out", filepath.Join(f.dir, "bars"), "-from", "2026-11-01", "-token-file", tokenFile}
	_, _, err := runCmd(t, fakeTiingo(src, &token), args...)
	if err == nil || !strings.Contains(err.Error(), "can be read by others") {
		t.Fatalf("err = %v, want a refusal of a readable token file", err)
	}
	if len(src.Calls()) != 0 {
		t.Error("the source was called with a refused token file")
	}
	if err := os.Chmod(tokenFile, 0o600); err != nil {
		t.Fatal(err)
	}
	stdout, stderr, err := runCmd(t, fakeTiingo(src, &token), args...)
	if err != nil {
		t.Fatal(err)
	}
	if token != fakeToken {
		t.Errorf("source got token %q, want the file's, trimmed", token)
	}
	if strings.Contains(stdout+stderr, fakeToken) {
		t.Error("the token reached the output")
	}
}

func TestFetchBarsRefusals(t *testing.T) {
	f := writeExamples(t, nil, nil)
	bars := filepath.Join(f.dir, "bars")
	withToken := func(k string) string {
		if k == envTiingoToken {
			return fakeToken
		}
		return ""
	}
	cases := []struct {
		name   string
		getenv func(string) string
		args   []string
		want   string
	}{
		{"no token", nil, []string{"-out", bars, "-from", "2026-11-01"}, "no Tiingo token"},
		{"no out", withToken, []string{"-from", "2026-11-01"}, "-out is required"},
		{"no from", withToken, []string{"-out", bars}, "-from is required"},
		{"bad date", withToken, []string{"-out", bars, "-from", "1/11/2026"}, `fetch-bars: -from "1/11/2026" is not a YYYY-MM-DD date`},
		{"backwards", withToken, []string{"-out", bars, "-from", "2026-11-10", "-to", "2026-11-01"}, "is after -to"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			src := pricestest.New("tiingo")
			var token string
			e := fakeTiingo(src, &token)
			e.getenv = c.getenv
			_, _, err := runCmd(t, e, append([]string{"fetch-bars", "-strategy", f.strategy}, c.args...)...)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("err = %v, want %q", err, c.want)
			}
			if len(src.Calls()) != 0 {
				t.Error("the source was called")
			}
		})
	}
}

func TestFetchBarsStopsOnASourceError(t *testing.T) {
	f := writeExamples(t, nil, nil)
	src := pricestest.New("tiingo")
	src.Add(pricestest.Bar("AAPL", "2026-11-13", "10.00", "10.50", "9.50", "10.25", 100))
	src.Fail("KO", prices.ErrBadResponse)
	var token string
	e := fakeTiingo(src, &token)
	e.getenv = func(k string) string {
		if k == envTiingoToken {
			return fakeToken
		}
		return ""
	}
	bars := filepath.Join(f.dir, "bars")
	_, _, err := runCmd(t, e, "fetch-bars", "-strategy", f.strategy, "-out", bars, "-from", "2026-11-01")
	if !errors.Is(err, prices.ErrBadResponse) || !strings.Contains(err.Error(), "KO") {
		t.Fatalf("err = %v, want KO's source error", err)
	}
	if _, err := os.Stat(filepath.Join(bars, "KO.csv")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("KO.csv was written after its source failed: %v", err)
	}
	entries, _ := os.ReadDir(bars)
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".bars-") {
			t.Errorf("left a temporary file %s", e.Name())
		}
	}
}

// intradayFake is a fake Tiingo that also gives a coin's intraday bars: one
// every 30 minutes, 50000.00 in the regular session and 50500.00 outside it.
// It records each range asked for. Every price is made up.
type intradayFake struct {
	*pricestest.Source
	asked [][2]string
}

func (f *intradayFake) IntradayBars(_ context.Context, symbol, freq string, from, to time.Time) ([]prices.IntradayBar, error) {
	if freq != "30min" {
		return nil, fmt.Errorf("made-up: frequency %q", freq)
	}
	f.asked = append(f.asked, [2]string{from.Format(clock.DateLayout), to.Format(clock.DateLayout)})
	var out []prices.IntradayBar
	// As Tiingo does, the end date's whole UTC day, and one bar past it.
	start := time.Date(from.Year(), from.Month(), from.Day(), 0, 0, 0, 0, time.UTC)
	end := time.Date(to.Year(), to.Month(), to.Day()+1, 0, 30, 0, 0, time.UTC)
	for at := start; at.Before(end); at = at.Add(30 * time.Minute) {
		et := at.In(clock.Eastern)
		tod := et.Hour()*60 + et.Minute()
		p := decimal.RequireFromString("50500.00")
		if tod >= 9*60+30 && tod < 16*60 {
			p = decimal.RequireFromString("50000.00")
		}
		out = append(out, prices.IntradayBar{Symbol: symbol, At: at, Open: p, High: p, Low: p, Close: p})
	}
	return out, nil
}

// fetch-bars -crypto-interval writes a coin's intraday bars, asked for a few
// days at a time, and the back-tester replays them at the strategy's runs.
func TestFetchBarsWritesACoinsIntradayBarsForTheBacktester(t *testing.T) {
	f := writeExamples(t, nil, func(s string) string {
		head, _, _ := strings.Cut(s, "\nwatchlist:\n")
		return head + `
watchlist: []
strategies:
  - name: test-overnight
    capital: "5000.00"
    stocks: [CRYPTO:BTC]
    runs: ["09:00", "09:30", "10:00", "15:00", "15:30", "16:00"]
    limits:
      max_holdings: 5
    rules:
      - type: overnight_hold
        settings:
          buy_at: "15:00"
          sell_at: "09:00"
      - type: size_fixed_amount
        settings:
          amount: "1000.00"
`
	})
	src := &intradayFake{Source: pricestest.New("tiingo")}
	var token string
	e := fakeTiingo(src, &token)
	e.getenv = func(k string) string {
		if k == envTiingoToken {
			return fakeToken
		}
		return ""
	}
	out := filepath.Join(f.dir, "bars")
	stdout, _, err := runCmd(t, e, "fetch-bars", "-strategy", f.strategy, "-out", out, "-from", "2025-03-03", "-to", "2025-03-07",
		"-crypto-interval", "30min", "-chunk-days", "2")
	if err != nil {
		t.Fatal(err)
	}
	if want := [][2]string{{"2025-03-03", "2025-03-04"}, {"2025-03-05", "2025-03-06"}, {"2025-03-07", "2025-03-07"}}; !reflect.DeepEqual(src.asked, want) {
		t.Errorf("asked for %v, want %v", src.asked, want)
	}
	b, err := os.ReadFile(filepath.Join(out, "CRYPTO:BTC.csv")) //nolint:gosec // a test temp file
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	if lines[0] != "Time,Open,High,Low,Close" || lines[1] != "2025-03-03T00:00:00Z,50500,50500,50500,50500" ||
		len(lines) != 1+5*48+1 {
		t.Errorf("the file has %d lines, starting %q", len(lines), lines[:2])
	}
	if !strings.Contains(stdout, "CRYPTO:BTC: 241 30min bars from 2025-03-03 to 2025-03-07") {
		t.Errorf("output:\n%s", stdout)
	}
	report, _, err := backtestRun(t, "-strategy", f.strategy, "-bars", out, "-from", "2025-03-03", "-trades")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(report, "Runs:             30") || !strings.Contains(report, "2025-03-04 10:00 sell") ||
		!strings.Contains(report, "Crypto fees:") {
		t.Errorf("report:\n%s", report)
	}
}

// TestFetchBarsWritesResearchFilesForTheDividends checks that a strategy
// with no filter rules gets research files too, for the dividends the
// back-test pays, without a word about the SEC contact it does not need,
// and that -no-research writes none.
func TestFetchBarsWritesResearchFilesForTheDividends(t *testing.T) {
	f := writeExamples(t, nil, nil)
	symbols := []string{"AAPL", "KO", "MSFT"}
	orig := filepath.Join(f.dir, "orig")
	if err := os.Mkdir(orig, 0o700); err != nil {
		t.Fatal(err)
	}
	writeBars(t, orig, symbols...)
	loaded, err := backtest.LoadCSVDir(orig, symbols)
	if err != nil {
		t.Fatal(err)
	}
	src := &actionSource{Source: pricestest.New("tiingo"), by: map[string][]prices.Action{}}
	for _, sym := range symbols {
		for _, b := range loaded[sym] {
			b.Symbol = sym
			src.Add(b)
		}
		day, _ := time.Parse(time.DateOnly, "2024-06-03")
		src.by[sym] = append(src.by[sym], prices.Action{Date: day, Dividend: decimal.RequireFromString("0.25")})
	}
	e := env{priceSources: func(config.PriceKeys) (prices.Source, prices.Source) { return src, nil }}
	e.getenv = func(k string) string {
		if k == envTiingoToken {
			return fakeToken
		}
		return ""
	}
	out := filepath.Join(f.dir, "bars")
	stdout, _, err := runCmd(t, e, "fetch-bars", "-strategy", f.strategy, "-out", out, "-from", "2024-01-01", "-to", "2024-12-31")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(stdout, "wrote 3 research files") || strings.Contains(stdout, "sec-contact") {
		t.Errorf("output:\n%s", stdout)
	}
	report, _, err := backtestRun(t, "-strategy", f.strategy, "-bars", out)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(report, "  Dividends:        ") || strings.Contains(report, "not counted") {
		t.Errorf("report:\n%s", report)
	}

	bare := filepath.Join(f.dir, "bare")
	stdout, _, err = runCmd(t, e, "fetch-bars", "-strategy", f.strategy, "-out", bare, "-from", "2024-01-01", "-to", "2024-12-31", "-no-research")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(stdout, "research files") {
		t.Errorf("-no-research wrote research files:\n%s", stdout)
	}
	report, _, err = backtestRun(t, "-strategy", f.strategy, "-bars", bare)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(report, "  Dividends:        not counted: no research files") {
		t.Errorf("report with -no-research:\n%s", report)
	}
}

// TestFetchBarsWritesResearchFilesForTheFilters checks that a strategy with
// filter rules gets a research file beside each stock's bars, from the
// price source's dividends and a stand-in for the SEC, and that the
// back-test reads them: the stock the SEC has figures for is bought once
// they are filed, the one it lists no company for never is, and the report
// says why.
func TestFetchBarsWritesResearchFilesForTheFilters(t *testing.T) {
	f := writeExamples(t, nil, func(s string) string {
		return strings.Replace(s, `      - type: moving_average_cross
        settings:
          fast_days: 20
          slow_days: 50
`, `      - type: buy_and_hold
        settings:
          rebuy_after_days: 30
      - type: min_dividend_yield
        settings:
          min: 0.001
      - type: max_pe
        settings:
          max: 1000
`, 1)
	})
	symbols := []string{"AAPL", "KO", "MSFT"}
	orig := filepath.Join(f.dir, "orig")
	if err := os.Mkdir(orig, 0o700); err != nil {
		t.Fatal(err)
	}
	writeBars(t, orig, symbols...)
	loaded, err := backtest.LoadCSVDir(orig, symbols)
	if err != nil {
		t.Fatal(err)
	}
	src := &actionSource{Source: pricestest.New("tiingo"), by: map[string][]prices.Action{}}
	for _, sym := range symbols {
		for _, b := range loaded[sym] {
			b.Symbol = sym
			src.Add(b)
		}
		for _, d := range []string{"2022-03-01", "2022-06-01", "2022-09-01", "2022-12-01",
			"2023-03-01", "2023-06-01", "2023-09-01", "2023-12-01"} {
			day, _ := time.Parse(time.DateOnly, d)
			src.by[sym] = append(src.by[sym], prices.Action{Date: day, Dividend: decimal.RequireFromString("0.25")})
		}
	}
	facts, err := os.ReadFile(filepath.Join("..", "..", "internal", "research", "testdata", "companyfacts.json"))
	if err != nil {
		t.Fatal(err)
	}
	const contact = "Example Name someone@example.com"
	sec := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("User-Agent") != contact {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		switch r.URL.Path {
		case "/files/company_tickers.json":
			_, _ = io.WriteString(w, `{"0":{"cik_str":1111111,"ticker":"AAPL","title":"Example Widgets Inc"}}`)
		case "/api/xbrl/companyfacts/CIK0001111111.json":
			_, _ = w.Write(facts)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer sec.Close()
	e := env{secBase: sec.URL, priceSources: func(config.PriceKeys) (prices.Source, prices.Source) { return src, nil }}
	e.getenv = func(k string) string {
		switch k {
		case envTiingoToken:
			return fakeToken
		case envSECContact:
			return contact
		}
		return ""
	}
	out := filepath.Join(f.dir, "bars")
	stdout, _, err := runCmd(t, e, "fetch-bars", "-strategy", f.strategy, "-out", out, "-from", "2024-01-01", "-to", "2024-12-31")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"AAPL: 8 dividends and 0 splits since 1999-12-31", "MSFT: 8 dividends and 0 splits since 1999-12-31, no SEC figures",
		"wrote 3 research files"} {
		if !strings.Contains(stdout, want) {
			t.Errorf("output lacks %q:\n%s", want, stdout)
		}
	}
	if strings.Contains(stdout, contact) {
		t.Error("the contact reached the output")
	}
	report, _, err := backtestRun(t, "-strategy", f.strategy, "-bars", out, "-trades")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"Filter data:      AAPL: its SEC figures start with a filing of 2024-02-15, after the first day",
		"Filter data:      MSFT: no SEC figures (the SEC lists no company under MSFT)",
		"buy  AAPL",
	} {
		if !strings.Contains(report, want) {
			t.Errorf("report lacks %q:\n%s", want, report)
		}
	}
	for _, line := range strings.Split(report, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 3 || fields[1] != "buy" {
			continue
		}
		if fields[2] != "AAPL" || fields[0] < "2024-02-15" {
			t.Errorf("bought before the filter data allowed: %s", line)
		}
	}
}
