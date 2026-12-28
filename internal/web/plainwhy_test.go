package web

import (
	"slices"
	"testing"

	"github.com/alexherrero/sherwood/internal/config"
	"github.com/alexherrero/sherwood/internal/rules"
	"github.com/alexherrero/sherwood/internal/signals"
)

func TestPlainWhyIsOneSentence(t *testing.T) {
	const sized = "; 225.00 (9% of 2500.00) at 20.20 a share buys 11.138613 shares; limit 20.20 is the close of 20.00 plus 1%"
	for _, tc := range []struct {
		kind         signals.Kind
		reason, want string
	}{
		{signals.KindBuy, "buy_and_hold: on the strategy's list and not held" + sized,
			"It's on this strategy's list, and the strategy doesn't own it yet."},
		{signals.KindAdd, "breakout: closed at 20.00, above its 55-day high of 19.00" + sized, "It closed above its recent high."},
		{signals.KindTrim, "momentum_ranking: fell to rank 6 of 20 by its 90-day change, out of the top 5; sells half the holding, 1 of 2 shares",
			"It's no longer one of this strategy's strongest performers."},
		{signals.KindAdd, "trend_blend: 20 of its 24 trend checks point up and its price swings are 41% a year, so it aims to hold 40% of the strategy's money and holds 12%; closing the gap of 700.00 at 50.50 a share buys 13.861386 shares",
			"This strategy holds less of it than its price trends and swings call for."},
		{signals.KindTrim, "trend_blend: made up", "This strategy holds more of it than its price trends and swings call for."},
		// No words for the rule, or for its kind of order: the reason's own first part.
		{signals.KindBuy, "new_rule: did something new" + sized, "Did something new."},
		{signals.KindTrim, "buy_and_hold: made up", "Made up."},
		{signals.KindBuy, "Made up in full.", "Made up in full."},
		{signals.KindBuy, "", ""},
	} {
		if got := plainWhy(tc.kind, tc.reason); got != tc.want {
			t.Errorf("plainWhy(%s, %q) = %q, want %q", tc.kind, tc.reason, got, tc.want)
		}
	}
}

// Every rule that can make an order waiting for approval has its own words, so
// a new one is not left to show its raw reason.
func TestEveryOrderingRuleHasPlainWords(t *testing.T) {
	// The rules that make no order that waits: stops, sizing and filters.
	silent := []string{config.RuleFixedStop, config.RuleTrailingStop, config.RuleSizeFixedAmount, config.RuleSizeByRisk,
		config.RuleSizeShareOfCapital, config.RuleDividendHistory, config.RuleDividendNoCut, config.RuleMinDividendYield,
		config.RuleMaxPayoutRatio, config.RuleMaxPE, config.RuleMinReturnOnEquity, config.RuleMaxDebtToEquity,
		config.RulePositiveFreeCash}
	for _, typ := range rules.Types() {
		if slices.Contains(silent, typ) {
			continue
		}
		if plainReasons[typ][signals.KindBuy] == "" || plainReasons[typ][signals.KindSell] == "" {
			t.Errorf("%s has no plain words for a buy or a sell", typ)
		}
	}
}

func TestReasonPartsArePlainSteps(t *testing.T) {
	got := reasonParts("buy_and_hold: on the strategy's list and not held; 225.00 (9% of 2500.00) at 20.20 a share buys 11.138613 shares; " +
		"limit 20.20 is the close of 20.00 plus 1%; initial stop 15.00")
	want := []string{
		"Buy and hold: on the strategy's list and not held",
		"9% of the strategy's $2,500.00 is $225.00, which buys 11.138613 shares at $20.20 each",
		"The limit of $20.20 is the close, $20.00, plus 1%",
		"Once bought, its stop starts at $15.00",
	}
	if !slices.Equal(got, want) {
		t.Errorf("reasonParts = %q, want %q", got, want)
	}
	got = reasonParts("closing the gap of 1700.00 at 50.50 a share buys 33 shares; closing the gap of 200.00 at 50.00 a share sells 4 shares")
	if want = []string{"To reach that it buys 33 shares at $50.50 each, $1,700.00 worth",
		"To reach that it sells 4 shares at $50.00 each, $200.00 worth"}; !slices.Equal(got, want) {
		t.Errorf("reasonParts = %q, want %q", got, want)
	}
	got = reasonParts("500.00 at 20.20 a share buys 24 shares; something new 1.5")
	if want = []string{"$500.00 buys 24 shares at $20.20 each", "Something new 1.5"}; !slices.Equal(got, want) {
		t.Errorf("reasonParts = %q, want %q", got, want)
	}
}
