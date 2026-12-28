package rules

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/alexherrero/sherwood/internal/clock"
	"github.com/alexherrero/sherwood/internal/config"
)

// Definition describes one rule type: its name, its kind, what it does and
// the settings it takes.
type Definition struct {
	Type     string
	Kind     Kind
	Summary  string
	Settings []Setting
	// build turns parsed settings into the rule, adding any problem that
	// involves more than one setting to v.
	build func(v *values) Rule
}

// definitions is the registry, in the same order as config.RuleTypes.
var definitions = []Definition{
	{
		Type:     config.RuleMovingAverageCross,
		Kind:     KindSignal,
		Summary:  "Buys when the fast average of closes crosses above the slow one, and sells a holding when it crosses below.",
		Settings: movingAverageCrossSettings,
		build:    newMovingAverageCross,
	},
	{
		Type:     config.RuleBreakout,
		Kind:     KindSignal,
		Summary:  "Buys when a close clears the highest high of the previous days, and sells a holding when a close falls through the lowest low of the previous exit days.",
		Settings: breakoutSettings,
		build:    newBreakout,
	},
	{
		Type:     config.RuleMomentumRanking,
		Kind:     KindRanking,
		Summary:  "Ranks the strategy's stocks by their change in close; buys those that move into the top ranks, trims holdings that fall out of them and sells holdings that fall below the exit rank.",
		Settings: momentumRankingSettings,
		build:    newMomentumRanking,
	},
	{
		Type:     config.RulePullback,
		Kind:     KindSignal,
		Summary:  "Buys a close some way below its recent high close while it is still above its trend average, and sells a holding when a close falls below that average.",
		Settings: pullbackSettings,
		build:    newPullback,
	},
	{
		Type:     config.RuleFixedStop,
		Kind:     KindStop,
		Summary:  "Sets a holding's stop a fixed share below its average cost, and sells it when it closes at or below the stop.",
		Settings: fixedStopSettings,
		build:    newFixedStop,
	},
	{
		Type:     config.RuleTrailingStop,
		Kind:     KindStop,
		Summary:  "Sets a holding's stop a fixed share below its highest close since it was bought, never lowering it, and sells it when it closes at or below the stop.",
		Settings: trailingStopSettings,
		build:    newTrailingStop,
	},
	{
		Type:     config.RuleSizeFixedAmount,
		Kind:     KindSizing,
		Summary:  "Sizes each buy to spend at most a fixed dollar amount, rounded down to the share policy.",
		Settings: sizeFixedAmountSettings,
		build:    newSizeFixedAmount,
	},
	{
		Type:     config.RuleSizeByRisk,
		Kind:     KindSizing,
		Summary:  "Sizes each buy so that a fall from its price to its stop loses at most a share of the strategy's capital, rounded down to the share policy.",
		Settings: sizeByRiskSettings,
		build:    newSizeByRisk,
	},
	{
		Type:     config.RuleOvernightHold,
		Kind:     KindSignal,
		Summary:  "Holds a stock or coin between two of its strategy's runs: buys at the buy_at run when it is not held and sells at the sell_at run when it is, such as a coin bought near the US close and sold before the next US open.",
		Settings: overnightHoldSettings,
		build:    newOvernightHold,
	},
	{
		Type:     config.RuleBuyAndHold,
		Kind:     KindSignal,
		Summary:  "Holds every stock on the strategy's list: buys each one it does not hold, never adds or trims, and sells a holding only when the stock leaves the list. Stop rules still sell; after any sell it waits before buying that stock again.",
		Settings: buyAndHoldSettings,
		build:    newBuyAndHold,
	},
	{
		Type:     config.RuleDividendHistory,
		Kind:     KindFilter,
		Summary:  "Lets a stock be bought only if it has paid a cash dividend at least every 400 days, without a break, for at least the set number of years.",
		Settings: dividendHistorySettings,
		build:    newDividendHistory,
	},
	{
		Type:     config.RuleDividendNoCut,
		Kind:     KindFilter,
		Summary:  "Lets a stock be bought only if, over the set number of years, no year's dividends per share were lower than the year before's.",
		Settings: dividendNoCutSettings,
		build:    newDividendNoCut,
	},
	{
		Type:     config.RuleMinDividendYield,
		Kind:     KindFilter,
		Summary:  "Lets a stock be bought only if its last year's dividends are at least min of its latest close.",
		Settings: minDividendYieldSettings,
		build:    newMinDividendYield,
	},
	{
		Type:     config.RuleMaxPayoutRatio,
		Kind:     KindFilter,
		Summary:  "Lets a stock be bought only if its last year's dividends per share are at most max of its earnings per share over the last twelve months.",
		Settings: maxPayoutRatioSettings,
		build:    newMaxPayoutRatio,
	},
	{
		Type:     config.RuleMaxPE,
		Kind:     KindFilter,
		Summary:  "Lets a stock be bought only if its latest close is at most max times its earnings per share over the last twelve months.",
		Settings: maxPESettings,
		build:    newMaxPE,
	},
	{
		Type:     config.RuleMinReturnOnEquity,
		Kind:     KindFilter,
		Summary:  "Lets a stock be bought only if its net income over the last twelve months is at least min of its shareholders' equity.",
		Settings: minReturnOnEquitySettings,
		build:    newMinReturnOnEquity,
	},
	{
		Type:     config.RuleMaxDebtToEquity,
		Kind:     KindFilter,
		Summary:  "Lets a stock be bought only if its long-term debt is at most max times its shareholders' equity.",
		Settings: maxDebtToEquitySettings,
		build:    newMaxDebtToEquity,
	},
	{
		Type:     config.RulePositiveFreeCash,
		Kind:     KindFilter,
		Summary:  "Lets a stock be bought only if its free cash flow (operating cash flow less capital spending) was above zero in each of its latest fiscal years, as many as set.",
		Settings: positiveFreeCashFlowSettings,
		build:    newPositiveFreeCashFlow,
	},
	{
		Type:     config.RuleSizeShareOfCapital,
		Kind:     KindSizing,
		Summary:  "Sizes each buy to spend at most a fixed share of the strategy's capital, rounded down to the share policy, so a strategy can weight its stocks equally.",
		Settings: sizeShareOfCapitalSettings,
		build:    newSizeShareOfCapital,
	},
	{
		Type:     config.RuleTrendBlend,
		Kind:     KindSignal,
		Summary:  "Holds more of one stock or fund the more of its trends point up, and less when its price swings widely. It sizes its own orders: each day it works out the share of the strategy's capital to hold and trades only the difference.",
		Settings: trendBlendSettings,
		build:    newTrendBlend,
	},
}

// Definitions returns every rule type, in the same order as
// config.RuleTypes.
func Definitions() []Definition {
	out := make([]Definition, len(definitions))
	for i, d := range definitions {
		d.Settings = slices.Clone(d.Settings)
		out[i] = d
	}
	return out
}

// Types returns the rule type names this package implements, in order.
func Types() []string {
	out := make([]string, len(definitions))
	for i, d := range definitions {
		out[i] = d.Type
	}
	return out
}

// Lookup returns the definition of the named rule type.
func Lookup(name string) (Definition, bool) {
	for _, d := range definitions {
		if d.Type == name {
			d.Settings = slices.Clone(d.Settings)
			return d, true
		}
	}
	return Definition{}, false
}

// Parse reads one rule entry from the strategy file: it looks up the rule
// type, parses and checks every setting, and returns the rule. A bad setting
// gives a *SettingsError listing every problem, each naming its setting.
func Parse(r config.Rule) (Rule, error) {
	def, ok := Lookup(r.Type)
	if !ok {
		return nil, fmt.Errorf("rules: unknown rule type %q (known types: %s)", r.Type, strings.Join(Types(), ", "))
	}
	v := parseSettings(def.Settings, r.Settings)
	rule := def.build(v)
	if err := v.err(def.Type); err != nil {
		return nil, err
	}
	return rule, nil
}

// Validate parses every rule of every strategy in s and checks the rules of
// each strategy fit together: at most one sizing rule, a stop rule beside
// size_by_risk, a momentum_ranking top below the number of stocks, and
// trend_blend alone, over one stock. It
// returns a *config.ValidationError listing every problem, so errors.Is(err,
// config.ErrInvalid) is true and sherwood refuses to start on it.
func Validate(s *config.Strategy) error {
	var problems []string
	for _, def := range s.Strategies {
		var sizing, entries []string
		hasStop, needsStop, buyHold, blend := false, "", "", ""
		for i, entry := range def.Rules {
			where := fmt.Sprintf("strategy %q: rules[%d] (%s)", def.Name, i, entry.Type)
			rule, err := Parse(entry)
			if err != nil {
				var se *SettingsError
				if errors.As(err, &se) {
					for _, p := range se.Problems {
						problems = append(problems, where+": "+p)
					}
				} else {
					problems = append(problems, where+": "+err.Error())
				}
				continue
			}
			switch rule.Kind() {
			case KindSizing:
				sizing = append(sizing, fmt.Sprintf("rules[%d]", i))
				if rule.Type() == config.RuleSizeByRisk {
					needsStop = where
				}
			case KindStop:
				hasStop = true
			case KindSignal:
				switch rule.(type) {
				case BuyAndHold:
					buyHold = where
				case TrendBlend:
					blend = where
				default:
					entries = append(entries, fmt.Sprintf("rules[%d] (%s)", i, entry.Type))
				}
				if o, ok := rule.(OvernightHold); ok {
					for _, at := range []clock.TimeOfDay{o.BuyAt, o.SellAt} {
						if !slices.Contains(def.Runs, at) {
							problems = append(problems, fmt.Sprintf("%s: %s is not one of the strategy's runs; add it to runs", where, at))
						}
					}
				}
			case KindRanking:
				entries = append(entries, fmt.Sprintf("rules[%d] (%s)", i, entry.Type))
				if m, ok := rule.(MomentumRanking); ok && m.Top >= len(def.Stocks) {
					problems = append(problems, fmt.Sprintf("%s: top is %d, but the strategy has %d stocks; it must be fewer",
						where, m.Top, len(def.Stocks)))
				}
			}
		}
		if buyHold != "" && len(entries) > 0 {
			problems = append(problems, fmt.Sprintf("%s: buys and holds the whole list, so it cannot sit beside other signal or ranking rules (%s)",
				buyHold, strings.Join(entries, ", ")))
		}
		if buyHold != "" && def.IncludeWatchlist {
			problems = append(problems, buyHold+": would buy every stock on the watchlist; a strategy using it cannot set include_watchlist")
		}
		if blend != "" {
			if len(def.Rules) > 1 {
				problems = append(problems, blend+": decides how much to hold by itself, so it must be its strategy's only rule")
			}
			if len(def.Stocks) != 1 || def.IncludeWatchlist {
				problems = append(problems, blend+": holds one stock or fund; the strategy must list exactly one and cannot set include_watchlist")
			}
			if def.HoldsCrypto() || def.Scheduled() {
				problems = append(problems, blend+": decides on a stock or fund's checked daily close, so its strategy cannot hold a coin or set runs")
			}
		}
		if len(sizing) > 1 {
			problems = append(problems, fmt.Sprintf("strategy %q has %d sizing rules (%s); it may have at most one",
				def.Name, len(sizing), strings.Join(sizing, ", ")))
		}
		if needsStop != "" && !hasStop {
			problems = append(problems, needsStop+": needs a fixed_stop or trailing_stop rule in the same strategy")
		}
	}
	if len(problems) == 0 {
		return nil
	}
	return &config.ValidationError{File: "strategy file", Problems: problems}
}
