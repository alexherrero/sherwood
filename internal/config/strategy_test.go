package config

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/alexherrero/sherwood/internal/money"
)

// validStrategy is a complete, valid strategy file with placeholder values.
// Each limit sits on its own line so a test can remove one.
const validStrategy = `version: 1
limits:
  max_stock_share: 0.10
  max_order_value: "100.00"
  max_orders_per_day: 3
  daily_loss_limit: "50.00"
  max_loss_from_peak: 0.15
  max_sector_share: 0.30
  max_limit_distance: 0.05
  buy_limit_margin: 0.01
  fractional_shares: false
  price_cross_check_tolerance: 0.02
  min_paper_weeks: 4
watchlist: [AAPL, MSFT, BRK.B]
sectors:
  AAPL: technology
  MSFT: technology
  BRK.B: financials
strategies:
  - name: alpha
    capital: "600.00"
    stocks: [AAPL]
    limits:
      max_holdings: 20
    rules:
      - type: moving_average_cross
        settings: {fast_days: 20, slow_days: 50}
      - type: fixed_stop
        settings: {distance: 0.08}
  - name: beta
    capital: "400.00"
    stocks: [MSFT, BRK.B]
    limits:
      max_holdings: 5
      max_order_value: "40.00"
      max_loss_from_peak: 0.10
    rules:
      - type: breakout
`

// requiredLimits is every limit the strategy file must set.
var requiredLimits = []string{
	"max_stock_share",
	"max_order_value",
	"max_orders_per_day",
	"daily_loss_limit",
	"max_limit_distance",
	"buy_limit_margin",
	"fractional_shares",
	"price_cross_check_tolerance",
	"min_paper_weeks",
}

// withoutLine drops the line starting with prefix, failing if there is none.
func withoutLine(t *testing.T, doc, prefix string) string {
	t.Helper()
	lines := strings.Split(doc, "\n")
	out := lines[:0]
	found := false
	for _, l := range lines {
		if strings.HasPrefix(l, prefix) {
			found = true
			continue
		}
		out = append(out, l)
	}
	if !found {
		t.Fatalf("no line starts with %q", prefix)
	}
	return strings.Join(out, "\n")
}

// replaced replaces old with new exactly once, failing if old is absent.
func replaced(t *testing.T, doc, old, new string) string {
	t.Helper()
	if strings.Count(doc, old) != 1 {
		t.Fatalf("want exactly one %q in the document", old)
	}
	return strings.Replace(doc, old, new, 1)
}

// refuse parses doc and requires a ValidationError naming every want. It
// returns the reported problems.
func refuse(t *testing.T, doc string, want ...string) []string {
	t.Helper()
	s, err := ParseStrategy([]byte(doc))
	if err == nil {
		t.Fatalf("ParseStrategy accepted the file: %+v", s)
	}
	if !errors.Is(err, ErrInvalid) {
		t.Errorf("error does not wrap ErrInvalid: %v", err)
	}
	var ve *ValidationError
	if !errors.As(err, &ve) {
		t.Fatalf("error is %T, want *ValidationError: %v", err, err)
	}
	for _, w := range want {
		if !strings.Contains(err.Error(), w) {
			t.Errorf("error does not mention %q:\n%v", w, err)
		}
	}
	return ve.Problems
}

func TestValidStrategyParses(t *testing.T) {
	s, err := ParseStrategy([]byte(validStrategy))
	if err != nil {
		t.Fatal(err)
	}
	l := s.Limits
	checks := []struct{ name, got, want string }{
		{"max_stock_share", l.MaxStockShare.String(), "0.10"},
		{"max_order_value", l.MaxOrderValue.String(), "100.00"},
		{"daily_loss_limit", l.DailyLossLimit.String(), "50.00"},
		{"max_limit_distance", l.MaxLimitDistance.String(), "0.05"},
		{"buy_limit_margin", l.BuyLimitMargin.String(), "0.01"},
		{"price_cross_check_tolerance", l.PriceCrossCheckTolerance.String(), "0.02"},
	}
	for _, c := range checks {
		if c.got != c.want {
			t.Errorf("%s = %q, want %q (decimals must keep their written text)", c.name, c.got, c.want)
		}
	}
	if !l.MaxOrderValue.Equal(money.Cents(10000)) || !l.DailyLossLimit.Equal(money.Cents(5000)) {
		t.Errorf("amounts = %s and %s, want 100.00 and 50.00", l.MaxOrderValue, l.DailyLossLimit)
	}
	if l.MaxSectorShare == nil || l.MaxSectorShare.String() != "0.30" {
		t.Errorf("max_sector_share = %v, want 0.30", l.MaxSectorShare)
	}
	if l.MaxOrdersPerDay != 3 || l.MinPaperWeeks != 4 || l.FractionalShares {
		t.Errorf("integer and boolean limits wrong: %+v", l)
	}
	if got := strings.Join(s.Watchlist, ","); got != "AAPL,MSFT,BRK.B" {
		t.Errorf("watchlist = %s", got)
	}
	if len(s.Strategies) != 2 || s.Strategies[0].Name != "alpha" || s.Strategies[1].Name != "beta" {
		t.Fatalf("strategies = %+v", s.Strategies)
	}
	r := s.Strategies[0].Rules[0]
	if r.Type != RuleMovingAverageCross || r.Settings["fast_days"].String() != "20" {
		t.Errorf("first rule = %+v", r)
	}
	if got := s.Strategies[0].Rules[1].Settings["distance"].String(); got != "0.08" {
		t.Errorf("fixed_stop distance = %q, want the text 0.08", got)
	}
	if s.Strategies[1].Rules[0].Settings != nil {
		t.Errorf("a rule with no settings should have nil settings")
	}
}

func TestEachMissingLimitIsRefusedByName(t *testing.T) {
	for _, name := range requiredLimits {
		t.Run(name, func(t *testing.T) {
			doc := withoutLine(t, validStrategy, "  "+name+":")
			got := refuse(t, doc, "limits."+name+" is missing")
			if len(got) != 1 {
				t.Errorf("want only the missing limit reported, got %q", got)
			}
		})
	}
}

func TestEveryMissingLimitIsReportedAtOnce(t *testing.T) {
	doc := validStrategy
	for _, name := range requiredLimits {
		doc = withoutLine(t, doc, "  "+name+":")
	}
	got := refuse(t, doc)
	if len(got) != len(requiredLimits) {
		t.Errorf("got %d problems, want %d: %q", len(got), len(requiredLimits), got)
	}
	for _, name := range requiredLimits {
		if !slices.Contains(got, "limits."+name+" is missing") {
			t.Errorf("%s not reported", name)
		}
	}
}

func TestEmptyLimitValueCountsAsMissing(t *testing.T) {
	doc := replaced(t, validStrategy, "max_order_value: \"100.00\"", "max_order_value:")
	refuse(t, doc, "limits.max_order_value is missing")
}

func TestMissingLimitsBlockIsRefused(t *testing.T) {
	doc := validStrategy
	doc = withoutLine(t, doc, "limits:")
	for _, name := range append(slices.Clone(requiredLimits), "max_sector_share", "max_loss_from_peak") {
		doc = withoutLine(t, doc, "  "+name+":")
	}
	refuse(t, doc, "limits is missing", "limits.max_stock_share is missing", "limits.min_paper_weeks is missing")
}

func TestSectorShareIsOptional(t *testing.T) {
	doc := withoutLine(t, validStrategy, "  max_sector_share:")
	s, err := ParseStrategy([]byte(doc))
	if err != nil {
		t.Fatal(err)
	}
	if s.Limits.MaxSectorShare != nil {
		t.Errorf("max_sector_share = %v, want nil when left out", s.Limits.MaxSectorShare)
	}
}

func TestUnknownRuleTypeIsRefused(t *testing.T) {
	doc := replaced(t, validStrategy, "type: breakout", "type: moon_shot")
	refuse(t, doc, `strategy "beta"`, `unknown rule type "moon_shot"`)
}

func TestEveryRegisteredRuleTypeIsAccepted(t *testing.T) {
	want := []string{
		"moving_average_cross", "breakout", "momentum_ranking", "pullback",
		"fixed_stop", "trailing_stop", "size_fixed_amount", "size_by_risk", "overnight_hold",
		"buy_and_hold", "dividend_history", "dividend_no_cut", "min_dividend_yield", "max_payout_ratio",
		"max_pe", "min_return_on_equity", "max_debt_to_equity", "positive_free_cash_flow", "size_share_of_capital",
		"trend_blend",
	}
	if got := RuleTypes(); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("RuleTypes() = %v, want %v", got, want)
	}
	for _, rt := range want {
		doc := replaced(t, validStrategy, "type: breakout", "type: "+rt)
		if _, err := ParseStrategy([]byte(doc)); err != nil {
			t.Errorf("rule type %s refused: %v", rt, err)
		}
	}
}

// TestCapitalReplacesPortfolioShare: each strategy gives its capital in
// dollars, and a file still giving a portfolio_share is told what replaces
// it.
func TestCapitalReplacesPortfolioShare(t *testing.T) {
	s, err := ParseStrategy([]byte(validStrategy))
	if err != nil {
		t.Fatal(err)
	}
	if a, b := s.Strategies[0].Capital, s.Strategies[1].Capital; a.String() != "600.00" || !b.Equal(money.Cents(40000)) {
		t.Errorf("capital = %s and %s, want 600.00 and 400.00", a, b)
	}
	// Capital is not a share: the strategies' capital may add up to any sum.
	if _, err := ParseStrategy([]byte(replaced(t, validStrategy, `capital: "600.00"`, `capital: "1000000.00"`))); err != nil {
		t.Errorf("a large capital was refused: %v", err)
	}
	problems := refuse(t, replaced(t, validStrategy, `capital: "400.00"`, "portfolio_share: 0.40"),
		`strategy "beta": portfolio_share is no longer used: each strategy is given a dollar amount at the start. `+
			`Replace portfolio_share with capital, such as capital: "1000.00", the dollars it starts with from the unassigned cash`)
	if len(problems) != 1 {
		t.Errorf("problems %q, want only the portfolio_share one", problems)
	}
	// Both at once is still refused, naming portfolio_share.
	refuse(t, replaced(t, validStrategy, `capital: "400.00"`, "capital: \"400.00\"\n    portfolio_share: 0.40"),
		`strategy "beta": portfolio_share is no longer used`)
	refuse(t, withoutLine(t, validStrategy, `    capital: "400.00"`),
		`strategy "beta": capital is missing; give the dollars the strategy starts with, such as capital: "1000.00"`)
}

func TestBadValuesAreRefusedByName(t *testing.T) {
	tests := []struct {
		name, old, new, want string
	}{
		{"stock share zero", "max_stock_share: 0.10", "max_stock_share: 0", "limits.max_stock_share is 0, but it must be greater than 0"},
		{"stock share as percent", "max_stock_share: 0.10", "max_stock_share: 10", "limits.max_stock_share is 10, but it must be at most 1"},
		{"order value negative", `max_order_value: "100.00"`, `max_order_value: "-1"`, "limits.max_order_value is -1, but it must be greater than 0"},
		{"order value sub-cent", `max_order_value: "100.00"`, `max_order_value: "100.001"`, "limits.max_order_value is 100.001, but an amount has at most 2 decimal places"},
		{"loss limit zero", `daily_loss_limit: "50.00"`, `daily_loss_limit: "0.00"`, "limits.daily_loss_limit is 0.00"},
		{"loss limit negative zero", `daily_loss_limit: "50.00"`, `daily_loss_limit: -0`, "limits.daily_loss_limit is -0, but it must be greater than 0"},
		{"loss limit sub-cent unquoted", `daily_loss_limit: "50.00"`, `daily_loss_limit: 0.005`, "limits.daily_loss_limit is 0.005, but an amount has at most 2 decimal places"},
		{"amount exponent", `max_order_value: "100.00"`, `max_order_value: 1e2`, "expected a plain decimal number such as 0.05 or 250"},
		{"amount word", `max_order_value: "100.00"`, `max_order_value: "a hundred"`, "expected a plain decimal number"},
		{"amount with dollar sign", `daily_loss_limit: "50.00"`, `daily_loss_limit: "$50"`, "expected a plain decimal number"},
		{"amount as list", `max_order_value: "100.00"`, `max_order_value: [100]`, "expected a single value"},
		{"orders per day zero", "max_orders_per_day: 3", "max_orders_per_day: 0", "limits.max_orders_per_day is 0"},
		{"holdings over 50", "max_holdings: 20", "max_holdings: 51", `strategy "alpha": limits.max_holdings is 51, but it must be from 1 to 50`},
		{"holdings zero", "max_holdings: 20", "max_holdings: 0", `strategy "alpha": limits.max_holdings is 0`},
		{"loss from peak 1", "max_loss_from_peak: 0.15", "max_loss_from_peak: 1", "limits.max_loss_from_peak is 1, but it must be less than 1"},
		{"strategy loss from peak zero", "max_loss_from_peak: 0.10", "max_loss_from_peak: 0", `strategy "beta": limits.max_loss_from_peak is 0, but it must be greater than 0`},
		{"strategy order value sub-cent", `max_order_value: "40.00"`, `max_order_value: "40.001"`, `strategy "beta": limits.max_order_value is 40.001, but an amount has at most 2 decimal places`},
		{"sector share over 1", "max_sector_share: 0.30", "max_sector_share: 1.5", "limits.max_sector_share is 1.5"},
		{"limit distance 1", "max_limit_distance: 0.05", "max_limit_distance: 1", "limits.max_limit_distance is 1, but it must be less than 1"},
		{"margin negative", "buy_limit_margin: 0.01", "buy_limit_margin: -0.01", "limits.buy_limit_margin is -0.01, but it must not be negative"},
		{"margin beyond distance", "buy_limit_margin: 0.01", "buy_limit_margin: 0.06", "limits.buy_limit_margin (0.06) is larger than limits.max_limit_distance (0.05)"},
		{"tolerance zero", "price_cross_check_tolerance: 0.02", "price_cross_check_tolerance: 0", "limits.price_cross_check_tolerance is 0"},
		{"paper weeks zero", "min_paper_weeks: 4", "min_paper_weeks: 0", "limits.min_paper_weeks is 0, but it must be at least 1"},
		{"capital zero", `capital: "400.00"`, `capital: "0.00"`, `strategy "beta": capital is 0.00, but it must be greater than 0`},
		{"capital sub-cent", `capital: "400.00"`, `capital: "400.001"`, `strategy "beta": capital is 400.001, but an amount has at most 2 decimal places`},
		{"capital with dollar sign", `capital: "400.00"`, `capital: "$400"`, "expected a plain decimal number"},
		{"strategy daily loss zero", `max_loss_from_peak: 0.10`, "max_loss_from_peak: 0.10\n      daily_loss_limit: \"0\"", `strategy "beta": limits.daily_loss_limit is 0, but it must be greater than 0`},
		{"strategy sector share over 1", `max_loss_from_peak: 0.10`, "max_loss_from_peak: 0.10\n      max_sector_share: 2", `strategy "beta": limits.max_sector_share is 2, but it must be at most 1`},
		{"exponent", "max_stock_share: 0.10", "max_stock_share: 1e-1", "expected a plain decimal number"},
		{"infinity", "max_stock_share: 0.10", "max_stock_share: .inf", "expected a plain decimal number"},
		{"word", "max_stock_share: 0.10", "max_stock_share: ten", "expected a plain decimal number"},
		{"list as decimal", "max_stock_share: 0.10", "max_stock_share: [0.1]", "expected a single value"},
		{"fractional not bool", "fractional_shares: false", "fractional_shares: maybe", "cannot unmarshal"},
		{"orders per day not int", "max_orders_per_day: 3", "max_orders_per_day: 3.5", "expected a whole number"},
		{"bad watchlist symbol", "watchlist: [AAPL, MSFT, BRK.B]", "watchlist: [AAPL, msft, BRK.B]", `watchlist[1] is "msft"`},
		{"long symbol", "watchlist: [AAPL, MSFT, BRK.B]", "watchlist: [AAPL, ABCDEFGHIJK, BRK.B]", `watchlist[1] is "ABCDEFGHIJK"`},
		{"repeated watchlist symbol", "watchlist: [AAPL, MSFT, BRK.B]", "watchlist: [AAPL, MSFT, AAPL]", "watchlist lists AAPL more than once"},
		{"bad strategy stock", "stocks: [AAPL]", "stocks: [$AAPL]", `strategy "alpha": stocks[0] is "$AAPL"`},
		{"empty stocks", "stocks: [AAPL]", "stocks: []", `strategy "alpha": stocks is missing or empty`},
		{"duplicate name", "name: beta", "name: alpha", `strategy name "alpha" is used more than once`},
		{"reserved name", "name: beta", "name: unassigned", `strategy name "unassigned" is reserved`},
		{"missing name", "  - name: beta\n    capital: \"400.00\"", "  - capital: \"400.00\"", "strategies[1].name is missing"},
		{"version wrong", "version: 1", "version: 2", "version is 2, but this build reads version 1"},
		{"unknown limit", "  min_paper_weeks: 4", "  min_paper_weeks: 4\n  max_leverage: 2", "field max_leverage not found"},
		{"unknown top-level field", "version: 1", "version: 1\naccount: x", "field account not found"},
		{"rule setting is a list", "settings: {distance: 0.08}", "settings: {distance: [1, 2]}", "expected a single value"},
		{"rule type missing", "      - type: breakout", "      - settings: {x: 1}", `strategy "beta": rules[0].type is missing`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			refuse(t, replaced(t, validStrategy, tc.old, tc.new), tc.want)
		})
	}
}

func TestAmountsAreReadExactlyAsMoney(t *testing.T) {
	// Unquoted, these would be floats to the YAML library; 0.29 and 100.10
	// have no exact float form. They must arrive as exact money.
	doc := replaced(t, validStrategy, `max_order_value: "100.00"`, "max_order_value: 100.10")
	doc = replaced(t, doc, `daily_loss_limit: "50.00"`, "daily_loss_limit: 0.29")
	s, err := ParseStrategy([]byte(doc))
	if err != nil {
		t.Fatal(err)
	}
	if got := s.Limits.MaxOrderValue; !got.Equal(money.Cents(10010)) || got.String() != "100.10" {
		t.Errorf("max_order_value = %s, want exactly 100.10", got)
	}
	if got := s.Limits.DailyLossLimit; !got.Equal(money.Cents(29)) || got.String() != "0.29" {
		t.Errorf("daily_loss_limit = %s, want exactly 0.29", got)
	}

	doc = replaced(t, validStrategy, `max_order_value: "100.00"`, "max_order_value: 250")
	s, err = ParseStrategy([]byte(doc))
	if err != nil {
		t.Fatal(err)
	}
	if got := s.Limits.MaxOrderValue; !got.Equal(money.Cents(25000)) {
		t.Errorf("max_order_value = %s, want 250", got)
	}
}

func TestStructuralProblemsAreRefused(t *testing.T) {
	tests := []struct{ name, doc, want string }{
		{"empty file", "", "the file is empty"},
		{"comment only", "# nothing here\n", "the file is empty"},
		{"two documents", validStrategy + "---\nversion: 1\n", "more than one YAML document"},
		{"repeated key", replaced(t, validStrategy, "  max_orders_per_day: 3\n", "  max_orders_per_day: 3\n  max_orders_per_day: 5\n"), "already defined"},
		{"not yaml", "limits: [\n", "yaml:"},
		{"no version", withoutLine(t, validStrategy, "version:"), "version is missing"},
		{"no strategies", validStrategy[:strings.Index(validStrategy, "strategies:")], "strategies is missing or empty"},
		{"no rules", replaced(t, validStrategy, "    rules:\n      - type: breakout\n", ""), `strategy "beta": rules is missing or empty`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			refuse(t, tc.doc, tc.want)
		})
	}
}

func TestHashIsSHA256OfTheFileBytes(t *testing.T) {
	data := []byte(validStrategy)
	s, err := ParseStrategy(data)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(data)
	if want := hex.EncodeToString(sum[:]); s.Hash != want {
		t.Errorf("Hash = %s, want %s", s.Hash, want)
	}
	if len(s.Hash) != 64 {
		t.Errorf("Hash has %d characters, want 64", len(s.Hash))
	}

	// Any change to the bytes, even a comment, changes the hash.
	s2, err := ParseStrategy(append([]byte("# edited\n"), data...))
	if err != nil {
		t.Fatal(err)
	}
	if s2.Hash == s.Hash {
		t.Error("a comment changed the file but not its hash")
	}
	// The same bytes always give the same hash.
	s3, err := ParseStrategy(data)
	if err != nil {
		t.Fatal(err)
	}
	if s3.Hash != s.Hash {
		t.Error("the same bytes gave two hashes")
	}
}

func TestLoadStrategyReadsAFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "strategy.yaml")
	if err := os.WriteFile(path, []byte(validStrategy), 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := LoadStrategy(path)
	if err != nil {
		t.Fatal(err)
	}
	if s.Hash != HashBytes([]byte(validStrategy)) {
		t.Error("LoadStrategy hash differs from the file's bytes")
	}
	if _, err := LoadStrategy(filepath.Join(t.TempDir(), "missing.yaml")); err == nil || !errors.Is(err, os.ErrNotExist) {
		t.Errorf("missing file: err = %v, want one wrapping os.ErrNotExist", err)
	}
}

func TestStrategyExampleValidates(t *testing.T) {
	s, err := LoadStrategy(filepath.Join("..", "..", "strategy.example.yaml"))
	if err != nil {
		t.Fatalf("strategy.example.yaml does not validate: %v", err)
	}
	if len(s.Strategies) == 0 || len(s.Watchlist) == 0 {
		t.Error("the example should show at least one strategy and a watchlist")
	}
	if s.Limits.MaxSectorShare == nil {
		t.Error("the example should show the optional sector limit")
	}
}

func TestDecimal(t *testing.T) {
	for _, ok := range []string{"0", "0.10", "250", "-1.5", "007"} {
		d, err := ParseDecimal(ok)
		if err != nil || d.String() != ok {
			t.Errorf("ParseDecimal(%q) = %v, %v", ok, d, err)
		}
	}
	for _, bad := range []string{"", ".5", "5.", "1e3", "NaN", "+1", "0x10", "1,000", " 1"} {
		if _, err := ParseDecimal(bad); err == nil {
			t.Errorf("ParseDecimal(%q) accepted", bad)
		}
	}
	if got := MustDecimal("0.125").Places(); got != 3 {
		t.Errorf("Places = %d, want 3", got)
	}
	if got := MustDecimal("0.10").Rat().RatString(); got != "1/10" {
		t.Errorf("Rat = %s, want 1/10", got)
	}
	if !(Decimal{}).IsZero() || MustDecimal("0").IsZero() {
		t.Error("IsZero should mean unset, not zero-valued")
	}
}

func TestSectorsAreRead(t *testing.T) {
	s, err := ParseStrategy([]byte(validStrategy))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"AAPL": "technology", "MSFT": "technology", "BRK.B": "financials"}
	if len(s.Sectors) != len(want) {
		t.Fatalf("sectors = %v, want %v", s.Sectors, want)
	}
	for sym, sector := range want {
		if s.Sectors[sym] != sector {
			t.Errorf("sectors[%s] = %q, want %q", sym, s.Sectors[sym], sector)
		}
	}
}

func TestSectorsNeededWhenTheSectorLimitIsSet(t *testing.T) {
	cases := []struct {
		name, old, new, want string
	}{
		{"section missing", "sectors:\n  AAPL: technology\n  MSFT: technology\n  BRK.B: financials\n", "",
			`sectors is missing, but max_sector_share is set for strategy "alpha", so each of its stocks needs a sector`},
		{"alpha's stock missing", "  AAPL: technology\n", "",
			`sectors has no sector for AAPL, but max_sector_share is set for strategy "alpha"`},
		{"beta's stock missing", "  BRK.B: financials\n", "",
			`sectors has no sector for BRK.B, but max_sector_share is set for strategy "beta"`},
		{"empty sector", "BRK.B: financials", `BRK.B: ""`, "sectors.BRK.B is empty"},
		{"spaces round a sector", "BRK.B: financials", `BRK.B: " financials"`, "starts or ends with a space"},
		{"long sector", "BRK.B: financials", "BRK.B: " + strings.Repeat("x", 41), "sectors.BRK.B is not a sector name"},
		{"two-line sector", "BRK.B: financials", `BRK.B: "fin\nancials"`, "sectors.BRK.B is not a sector name"},
		{"bad symbol", "BRK.B: financials", "BRK.B: financials\n  aapl: technology", `sectors has "aapl", which is not a stock symbol`},
		{"list for a sector", "BRK.B: financials", "BRK.B: [financials]", "line"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if !strings.Contains(validStrategy, c.old) {
				t.Fatalf("fixture has no %q", c.old)
			}
			doc := strings.Replace(validStrategy, c.old, c.new, 1)
			_, err := ParseStrategy([]byte(doc))
			if err == nil || !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), c.want) {
				t.Errorf("err = %v, want one containing %q", err, c.want)
			}
		})
	}
}

func TestSectorsOptionalWithoutTheSectorLimit(t *testing.T) {
	doc := withoutLine(t, validStrategy, "  max_sector_share:")
	doc = strings.Replace(doc, "sectors:\n  AAPL: technology\n  MSFT: technology\n  BRK.B: financials\n", "", 1)
	s, err := ParseStrategy([]byte(doc))
	if err != nil {
		t.Fatalf("no sector limit and no sectors refused: %v", err)
	}
	if len(s.Sectors) != 0 {
		t.Errorf("sectors = %v, want none", s.Sectors)
	}
	// A partial map is fine without the limit, but still checked.
	doc = withoutLine(t, validStrategy, "  max_sector_share:")
	if _, err := ParseStrategy([]byte(strings.Replace(doc, "  AAPL: technology\n", "", 1))); err != nil {
		t.Errorf("partial sectors without the limit refused: %v", err)
	}
	if _, err := ParseStrategy([]byte(strings.Replace(doc, "BRK.B: financials", `BRK.B: ""`, 1))); err == nil {
		t.Error("an empty sector was accepted without the limit")
	}
}

// TestSectorsNeededOnlyForStrategiesWithTheLimit: with no top-level sector
// limit, only the stocks of a strategy that sets its own need a sector, and
// the watchlist's only when that strategy includes it.
func TestSectorsNeededOnlyForStrategiesWithTheLimit(t *testing.T) {
	doc := withoutLine(t, validStrategy, "  max_sector_share:")
	doc = replaced(t, doc, "      max_loss_from_peak: 0.10\n", "      max_loss_from_peak: 0.10\n      max_sector_share: 0.50\n")
	doc = replaced(t, doc, "watchlist: [AAPL, MSFT, BRK.B]", "watchlist: [AAPL, MSFT, BRK.B, KO]")
	// alpha has no sector limit, so AAPL needs none; KO is only on the
	// watchlist, which beta does not include.
	noAAPL := replaced(t, doc, "  AAPL: technology\n", "")
	s, err := ParseStrategy([]byte(noAAPL))
	if err != nil {
		t.Fatalf("a stock of a strategy without the limit needed a sector: %v", err)
	}
	if s.Strategies[0].Limits.MaxSectorShare != nil || s.Strategies[1].Limits.MaxSectorShare.String() != "0.50" {
		t.Errorf("sector limits = %v and %v, want none and 0.50", s.Strategies[0].Limits.MaxSectorShare, s.Strategies[1].Limits.MaxSectorShare)
	}
	refuse(t, replaced(t, noAAPL, "  - name: beta\n", "  - name: beta\n    include_watchlist: true\n"),
		`sectors has no sector for KO, but max_sector_share is set for strategy "beta"`)
	refuse(t, replaced(t, noAAPL, "  BRK.B: financials\n", ""),
		`sectors has no sector for BRK.B, but max_sector_share is set for strategy "beta"`)
}

func TestIncludeWatchlistIsOptionalAndOffByDefault(t *testing.T) {
	s, err := ParseStrategy([]byte(validStrategy))
	if err != nil {
		t.Fatal(err)
	}
	if s.Strategies[0].IncludeWatchlist || s.Strategies[1].IncludeWatchlist {
		t.Error("a strategy without include_watchlist should not run over the watchlist")
	}
	doc := replaced(t, validStrategy, "  - name: beta\n", "  - name: beta\n    include_watchlist: true\n")
	if s, err = ParseStrategy([]byte(doc)); err != nil {
		t.Fatal(err)
	}
	if s.Strategies[0].IncludeWatchlist || !s.Strategies[1].IncludeWatchlist {
		t.Errorf("include_watchlist = %v, %v; want only beta's on",
			s.Strategies[0].IncludeWatchlist, s.Strategies[1].IncludeWatchlist)
	}
	refuse(t, replaced(t, validStrategy, "  - name: beta\n", "  - name: beta\n    include_watchlist: often\n"),
		"into bool")
}

func TestWithWatchlistExtendsOnlyTheStrategiesThatOptIn(t *testing.T) {
	doc := replaced(t, validStrategy, "  - name: beta\n", "  - name: beta\n    include_watchlist: true\n")
	s, err := ParseStrategy([]byte(doc))
	if err != nil {
		t.Fatal(err)
	}
	w := s.WithWatchlist([]string{"AAPL", "MSFT", "BRK.B", "NEWA"})
	if got := strings.Join(w.Watchlist, ","); got != "AAPL,MSFT,BRK.B,NEWA" {
		t.Errorf("watchlist = %s, want the one given", got)
	}
	if got := strings.Join(w.Strategies[0].Stocks, ","); got != "AAPL" {
		t.Errorf("alpha's stocks = %s, want only its own", got)
	}
	if got := strings.Join(w.Strategies[1].Stocks, ","); got != "MSFT,BRK.B,AAPL,NEWA" {
		t.Errorf("beta's stocks = %s, want its own and then the watched stocks it lacks", got)
	}
	if w.Hash != s.Hash || w.Limits.MaxOrdersPerDay != s.Limits.MaxOrdersPerDay {
		t.Error("the copy should keep the file's hash and limits")
	}
	if got := strings.Join(s.Strategies[1].Stocks, ","); got != "MSFT,BRK.B" || len(s.Watchlist) != 3 {
		t.Errorf("the original changed: beta's stocks %s, watchlist %v", got, s.Watchlist)
	}
}

func TestValidSymbol(t *testing.T) {
	for _, ok := range []string{"AAPL", "BRK.B", "BF-B", "A1"} {
		if !ValidSymbol(ok) {
			t.Errorf("ValidSymbol(%q) = false", ok)
		}
	}
	for _, bad := range []string{"", "aapl", "<b>", "A B", "ABCDEFGHIJK", ".A", "A.B.C"} {
		if ValidSymbol(bad) {
			t.Errorf("ValidSymbol(%q) = true", bad)
		}
	}
}

// TestEachStrategysLimitsFallBackToTheTopLevel is task 008's fallback check:
// beta sets max_holdings, max_order_value and max_loss_from_peak, and takes
// max_stock_share and max_orders_per_day from the top level.
func TestEachStrategysLimitsFallBackToTheTopLevel(t *testing.T) {
	s, err := ParseStrategy([]byte(validStrategy))
	if err != nil {
		t.Fatal(err)
	}
	alpha, beta := s.Strategies[0].Limits, s.Strategies[1].Limits
	for _, c := range []struct{ name, got, want string }{
		{"alpha max_holdings", strconv.Itoa(alpha.MaxHoldings), "20"},
		{"alpha max_order_value", alpha.MaxOrderValue.String(), "100.00"},
		{"alpha max_stock_share", alpha.MaxStockShare.String(), "0.10"},
		{"alpha max_orders_per_day", strconv.Itoa(alpha.MaxOrdersPerDay), "3"},
		{"alpha max_loss_from_peak", alpha.MaxLossFromPeak.String(), "0.15"},
		{"alpha daily_loss_limit", alpha.DailyLossLimit.String(), "50.00"},
		{"alpha max_sector_share", alpha.MaxSectorShare.String(), "0.30"},
		{"alpha own", strings.Join(alpha.Own, ","), "max_holdings"},
		{"beta max_holdings", strconv.Itoa(beta.MaxHoldings), "5"},
		{"beta max_order_value", beta.MaxOrderValue.String(), "40.00"},
		{"beta max_stock_share", beta.MaxStockShare.String(), "0.10"},
		{"beta max_orders_per_day", strconv.Itoa(beta.MaxOrdersPerDay), "3"},
		{"beta max_loss_from_peak", beta.MaxLossFromPeak.String(), "0.10"},
		{"beta daily_loss_limit", beta.DailyLossLimit.String(), "50.00"},
		{"beta own", strings.Join(beta.Own, ","), "max_holdings,max_order_value,max_loss_from_peak"},
	} {
		if c.got != c.want {
			t.Errorf("%s = %q, want %q", c.name, c.got, c.want)
		}
	}
	// With no top-level max_loss_from_peak, alpha, which sets none, is
	// refused; beta, which sets its own, is not.
	problems := refuse(t, withoutLine(t, validStrategy, "  max_loss_from_peak:"),
		`strategy "alpha": limits.max_loss_from_peak is missing; set it in the strategy's limits or in the file's top-level limits`)
	if len(problems) != 1 {
		t.Errorf("problems %q, want only alpha's", problems)
	}
	// A strategy's own daily loss limit and sector share replace the top
	// level's, and Under keeps them while giving the others the top level's.
	own := replaced(t, validStrategy, "      max_loss_from_peak: 0.10\n",
		"      max_loss_from_peak: 0.10\n      daily_loss_limit: \"20.00\"\n      max_sector_share: 0.25\n")
	s, err = ParseStrategy([]byte(own))
	if err != nil {
		t.Fatal(err)
	}
	beta = s.Strategies[1].Limits
	if beta.DailyLossLimit.String() != "20.00" || beta.MaxSectorShare.String() != "0.25" ||
		strings.Join(beta.Own, ",") != "max_holdings,max_order_value,daily_loss_limit,max_sector_share,max_loss_from_peak" {
		t.Errorf("beta's own limits = %s, %s, own %v", beta.DailyLossLimit, beta.MaxSectorShare, beta.Own)
	}
	top := s.Limits
	top.DailyLossLimit = money.Cents(1000)
	tighter := MustDecimal("0.20")
	top.MaxSectorShare = &tighter
	if a := s.Strategies[0].Limits.Under(top); a.DailyLossLimit.String() != "10.00" || a.MaxSectorShare.String() != "0.20" {
		t.Errorf("alpha under the tightened top level = %s, %s; want 10.00 and 0.20", a.DailyLossLimit, a.MaxSectorShare)
	}
	if b := beta.Under(top); b.DailyLossLimit.String() != "20.00" || b.MaxSectorShare.String() != "0.25" {
		t.Errorf("beta under the top level = %s, %s; want its own 20.00 and 0.25", b.DailyLossLimit, b.MaxSectorShare)
	}
	// Every strategy sets its own max_holdings.
	refuse(t, withoutLine(t, validStrategy, "      max_holdings: 5"),
		`strategy "beta": limits.max_holdings is missing; each strategy sets its own, from 1 to 50`)
}

// TestTheOldPortfolioWideHoldingsLimitIsRefused: a file written before task
// 008 says where max_holdings now goes.
func TestTheOldPortfolioWideHoldingsLimitIsRefused(t *testing.T) {
	refuse(t, replaced(t, validStrategy, "  max_loss_from_peak: 0.15\n", "  max_loss_from_peak: 0.15\n  max_holdings: 12\n"),
		"limits.max_holdings is no longer set for the whole portfolio: each strategy sets its own, from 1 to 50. "+
			"Move it into each strategy as limits: max_holdings: 12, and delete it from the top-level limits")
}

// TestAFileHoldsAtMostTenStrategies covers 10 strategies passing and an
// 11th refused.
func TestAFileHoldsAtMostTenStrategies(t *testing.T) {
	head, _, _ := strings.Cut(validStrategy, "strategies:\n")
	file := func(n int) string {
		var b strings.Builder
		b.WriteString(head + "strategies:\n")
		for i := range n {
			fmt.Fprintf(&b, "  - name: s%d\n    capital: \"100.00\"\n    stocks: [AAPL]\n    limits:\n      max_holdings: 50\n    rules:\n      - type: breakout\n", i)
		}
		return b.String()
	}
	if s, err := ParseStrategy([]byte(file(10))); err != nil || len(s.Strategies) != 10 {
		t.Fatalf("10 strategies: %v", err)
	}
	problems := refuse(t, file(11), "strategies lists 11 strategies, but a strategy file may hold at most 10")
	if len(problems) != 1 {
		t.Errorf("problems %q, want only the count", problems)
	}
}

func TestAssetClassesAreReadAndDefaultToStock(t *testing.T) {
	doc := replaced(t, validStrategy, "watchlist: [AAPL, MSFT, BRK.B]\n",
		"watchlist: [AAPL, MSFT, BRK.B, VTI, BND]\nasset_classes:\n  VTI: etf\n  BND: bond_etf\n  AAPL: stock\n")
	s, err := ParseStrategy([]byte(doc))
	if err != nil {
		t.Fatal(err)
	}
	for sym, want := range map[string]AssetClass{"VTI": ClassETF, "BND": ClassBondETF, "AAPL": ClassStock, "MSFT": ClassStock} {
		if got := s.ClassOf(sym); got != want {
			t.Errorf("ClassOf(%s) = %q, want %q", sym, got, want)
		}
	}
	if ClassETF.Label() != "ETF" || ClassBondETF.Label() != "Bond ETF" || ClassStock.Label() != "" {
		t.Errorf("labels %q %q %q", ClassETF.Label(), ClassBondETF.Label(), ClassStock.Label())
	}
}

func TestAnUnknownAssetClassIsRefused(t *testing.T) {
	refuse(t, replaced(t, validStrategy, "sectors:\n", "asset_classes:\n  VTI: mutual_fund\nsectors:\n"),
		`asset_classes.VTI is "mutual_fund"; give stock, etf or bond_etf`)
	refuse(t, replaced(t, validStrategy, "sectors:\n", "asset_classes:\n  vti: etf\nsectors:\n"),
		`asset_classes has "vti", which is not a symbol`)
}

// An ETF or bond ETF with no sector counts under its class name for the
// sector limit, so a strategy with a sector limit may hold one without a
// sectors entry; a stock still needs one.
func TestAFundWithNoSectorCountsUnderItsClass(t *testing.T) {
	doc := replaced(t, validStrategy, "    stocks: [MSFT, BRK.B]\n", "    stocks: [MSFT, BRK.B, BND, VTI]\n")
	doc = replaced(t, doc, "sectors:\n", "asset_classes:\n  BND: bond_etf\n  VTI: etf\nsectors:\n  VTI: broad-market\n")
	s, err := ParseStrategy([]byte(doc))
	if err != nil {
		t.Fatal(err)
	}
	if s.Sectors["BND"] != "bond_etf" || s.Sectors["VTI"] != "broad-market" {
		t.Errorf("sectors BND %q, VTI %q; want bond_etf and the file's broad-market", s.Sectors["BND"], s.Sectors["VTI"])
	}
	refuse(t, replaced(t, validStrategy, "    stocks: [MSFT, BRK.B]\n", "    stocks: [MSFT, BRK.B, KO]\n"),
		`sectors has no sector for KO, but max_sector_share is set for strategy "beta"`)
}
