package config

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"math/big"
	"os"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"github.com/alexherrero/sherwood/internal/clock"
	"github.com/alexherrero/sherwood/internal/coins"
	"github.com/alexherrero/sherwood/internal/money"
)

// StrategyVersion is the only strategy file format version this build reads.
const StrategyVersion = 1

// UnassignedBook names the book of shares and cash that no strategy owns
// yet, so no strategy may take that name.
const UnassignedBook = "unassigned"

// MaxHoldings is the design's hard ceiling on one strategy's holdings. A
// strategy's max_holdings may be lower, never higher.
const MaxHoldings = 50

// MaxStrategies is the most strategies one strategy file may hold.
const MaxStrategies = 10

// Rule type names: the one list the strategy file is checked against. The
// rule library in internal/rules gives each name its implementation; it reads
// config's types, so it cannot be imported here, and a test there fails if
// the two lists disagree.
const (
	RuleMovingAverageCross = "moving_average_cross"
	RuleBreakout           = "breakout"
	RuleMomentumRanking    = "momentum_ranking"
	RulePullback           = "pullback"
	RuleFixedStop          = "fixed_stop"
	RuleTrailingStop       = "trailing_stop"
	RuleSizeFixedAmount    = "size_fixed_amount"
	RuleSizeByRisk         = "size_by_risk"
	RuleOvernightHold      = "overnight_hold"
	RuleBuyAndHold         = "buy_and_hold"
	RuleDividendHistory    = "dividend_history"
	RuleDividendNoCut      = "dividend_no_cut"
	RuleMinDividendYield   = "min_dividend_yield"
	RuleMaxPayoutRatio     = "max_payout_ratio"
	RuleMaxPE              = "max_pe"
	RuleMinReturnOnEquity  = "min_return_on_equity"
	RuleMaxDebtToEquity    = "max_debt_to_equity"
	RulePositiveFreeCash   = "positive_free_cash_flow"
	RuleSizeShareOfCapital = "size_share_of_capital"
	RuleTrendBlend         = "trend_blend"
)

var ruleTypes = []string{
	RuleMovingAverageCross,
	RuleBreakout,
	RuleMomentumRanking,
	RulePullback,
	RuleFixedStop,
	RuleTrailingStop,
	RuleSizeFixedAmount,
	RuleSizeByRisk,
	RuleOvernightHold,
	RuleBuyAndHold,
	RuleDividendHistory,
	RuleDividendNoCut,
	RuleMinDividendYield,
	RuleMaxPayoutRatio,
	RuleMaxPE,
	RuleMinReturnOnEquity,
	RuleMaxDebtToEquity,
	RulePositiveFreeCash,
	RuleSizeShareOfCapital,
	RuleTrendBlend,
}

// RuleTypes returns the known rule type names, in a fixed order.
func RuleTypes() []string { return slices.Clone(ruleTypes) }

// KnownRuleType reports whether name is a rule type sherwood has.
func KnownRuleType(name string) bool { return slices.Contains(ruleTypes, name) }

// symbolText is the accepted form of a stock symbol: capital letters, digits,
// and a dot or dash for share classes (for example BRK.B).
var symbolText = regexp.MustCompile(`^[A-Z][A-Z0-9]*([.-][A-Z0-9]+)?$`)

// maxSymbolLen bounds a symbol's length.
const maxSymbolLen = 10

// Strategy is a validated strategy file.
type Strategy struct {
	// Hash is the hex SHA-256 of the file's bytes. Each signal records it.
	Hash       string
	Limits     Limits
	Watchlist  []string
	Strategies []StrategyDef
	// Sectors gives each stock's sector, for the sector limit. It must cover
	// every stock of each strategy whose sector limit is set (and the
	// watchlist, when that strategy includes it); otherwise it may be empty.
	// Sector names are compared exactly as written.
	Sectors map[string]string
	// AssetClasses gives the class of each symbol the file names under
	// asset_classes; a symbol it leaves out is a stock (see ClassOf). An ETF
	// or bond ETF with no entry in sectors counts under its class name for
	// the sector limit, and Sectors carries that entry.
	AssetClasses map[string]AssetClass
}

// Limits are the file's top-level limits. Every field except MaxSectorShare
// and MaxLossFromPeak is required in the file; the code holds no default
// values. MaxStockShare, MaxOrderValue, MaxOrdersPerDay, MaxLossFromPeak,
// DailyLossLimit and MaxSectorShare are each strategy's limit unless the
// strategy sets its own: the risk check reads them from StrategyDef.Limits,
// never from here.
type Limits struct {
	// MaxStockShare is a strategy's largest share of its own book (0 to 1)
	// in one stock after a buy fills.
	MaxStockShare Decimal
	// MaxOrderValue is the largest value of a single order, in dollars, at
	// most two decimal places.
	MaxOrderValue money.Money
	// MaxOrdersPerDay is the most orders a strategy sends in one trading
	// day, protective sells aside.
	MaxOrdersPerDay int
	// MaxLossFromPeak is how far (above 0 and below 1) a strategy's book
	// may fall below its highest recorded value before the strategy pauses.
	// Nil means each strategy sets its own.
	MaxLossFromPeak *Decimal
	// DailyLossLimit is a strategy's loss over one trading day, in dollars,
	// at which its trading stops for the next session, at most two decimal
	// places.
	DailyLossLimit money.Money
	// MaxSectorShare is the largest share of a strategy's book (0 to 1) in
	// one sector. Nil means no sector limit.
	MaxSectorShare *Decimal
	// MaxLimitDistance is how far (0 to 1, as a share of the last close) a
	// buy's limit price may sit from the last close.
	MaxLimitDistance Decimal
	// BuyLimitMargin is the margin (0 to 1, as a share of the previous close)
	// above the previous close at which a buy's limit price is set.
	BuyLimitMargin Decimal
	// FractionalShares turns fractional share counts on.
	FractionalShares bool
	// PriceCrossCheckTolerance is how far (0 to 1) the two price sources may
	// disagree on a stock before it gets no signals that day.
	PriceCrossCheckTolerance Decimal
	// MinPaperWeeks is the fewest weeks of paper trading before live mode
	// may be turned on.
	MinPaperWeeks int
}

// StrategyDef is one named strategy.
type StrategyDef struct {
	Name string
	// Capital is the dollars the strategy is given at the start, from the
	// unassigned book's cash.
	Capital money.Money
	Stocks  []string
	// IncludeWatchlist is the file's include_watchlist: when true, the
	// strategy's rules also run over every stock on the watchlist in force,
	// the file's watchlist plus the stocks added from the phone app (see
	// WithWatchlist).
	IncludeWatchlist bool
	Rules            []Rule
	// Limits are the strategy's own limits, checked against its book: those
	// it sets, and the file's top-level ones for the rest.
	Limits StrategyLimits
	// Runs are the strategy's run times, US Eastern, in the file's order:
	// at each it checks a current price, sends the orders approved since
	// its last run and runs its rules. Empty means the default schedule:
	// the after-close run, with orders sent at 09:35 ET.
	Runs []clock.TimeOfDay
	// Days is the days the runs are held on: DaysTradingDays (the default)
	// or DaysEveryDay. It is empty when Runs is.
	Days Days
	// PaperOnly keeps the strategy on the paper broker even when the
	// settings file's mode is live: its orders never reach the live broker.
	PaperOnly bool
	// CryptoFees is how the strategy's crypto trades are charged in paper
	// fills and the back-test; coins.DefaultFeeModel when the file names
	// none.
	CryptoFees coins.FeeModel
}

// HoldsCrypto reports whether the strategy lists a coin among its stocks.
func (d StrategyDef) HoldsCrypto() bool {
	return slices.ContainsFunc(d.Stocks, coins.IsSymbol)
}

// HoldsStocks reports whether the strategy lists a stock, ETF or bond ETF,
// or takes the watchlist's stocks.
func (d StrategyDef) HoldsStocks() bool {
	return d.IncludeWatchlist || slices.ContainsFunc(d.Stocks, func(s string) bool { return !coins.IsSymbol(s) })
}

// Days says which days a strategy's runs are held on.
type Days string

// The days a strategy file may name.
const (
	// DaysTradingDays holds the runs on the exchange's trading days. A run
	// in the night session (21:00 ET or later) is held the evening before
	// its trading day.
	DaysTradingDays Days = "trading_days"
	// DaysEveryDay holds the runs on every calendar day, for a market open
	// every day.
	DaysEveryDay Days = "every_day"
)

// MaxRuns is the most run times one strategy may set.
const MaxRuns = 6

// Scheduled reports whether the strategy sets its own runs.
func (d StrategyDef) Scheduled() bool { return len(d.Runs) > 0 }

// Market is the market whose hours the strategy's runs keep: crypto for a
// strategy that holds only coins, which may run at any hour on any day, and
// the US stock session for every other one. A strategy that mixes coins and
// stocks keeps the stock market's hours, the narrower of the two, so none
// of its runs falls when its stocks cannot trade.
func (d StrategyDef) Market() clock.Market {
	if d.HoldsCrypto() && !d.HoldsStocks() {
		return clock.Crypto
	}
	return clock.Stocks
}

// MarketOf is the market a symbol trades in.
func MarketOf(sym string) clock.Market {
	if coins.IsSymbol(sym) {
		return clock.Crypto
	}
	return clock.Stocks
}

// StrategyLimits are one strategy's limits, as in force for it.
type StrategyLimits struct {
	// MaxHoldings is the most stocks the strategy's book may hold after a
	// buy fills, 1 to MaxHoldings. Each strategy sets its own.
	MaxHoldings int
	// MaxOrderValue is the largest value of one of the strategy's orders.
	MaxOrderValue money.Money
	// MaxStockShare is the largest share of the strategy's book (0 to 1) in
	// one stock after a buy fills.
	MaxStockShare Decimal
	// MaxOrdersPerDay is the most orders the strategy sends in one trading
	// day, protective sells aside.
	MaxOrdersPerDay int
	// MaxLossFromPeak is how far (above 0 and below 1) the strategy's book
	// may fall below its highest recorded value before the strategy pauses.
	MaxLossFromPeak Decimal
	// DailyLossLimit is the strategy's loss over one trading day, in
	// dollars, at which its trading stops for the next session.
	DailyLossLimit money.Money
	// MaxSectorShare is the largest share of the strategy's book (0 to 1) in
	// one sector after a buy fills. Nil means no sector limit.
	MaxSectorShare *Decimal
	// Own lists the limits the strategy sets itself, by their names in the
	// file, such as max_order_value; the rest come from the top level.
	Own []string
}

// Under returns l with each limit the strategy does not set itself taken
// from top: the top-level limits in force, which the phone app may have
// tightened since the file was read.
func (l StrategyLimits) Under(top Limits) StrategyLimits {
	own := func(name string) bool { return slices.Contains(l.Own, name) }
	if !own("max_order_value") {
		l.MaxOrderValue = top.MaxOrderValue
	}
	if !own("max_stock_share") {
		l.MaxStockShare = top.MaxStockShare
	}
	if !own("max_orders_per_day") {
		l.MaxOrdersPerDay = top.MaxOrdersPerDay
	}
	if !own("max_loss_from_peak") && top.MaxLossFromPeak != nil {
		l.MaxLossFromPeak = *top.MaxLossFromPeak
	}
	if !own("daily_loss_limit") {
		l.DailyLossLimit = top.DailyLossLimit
	}
	if !own("max_sector_share") {
		l.MaxSectorShare = clonePtr(top.MaxSectorShare)
	}
	return l
}

// clonePtr copies the value d points to, so a strategy's limits never share
// one with the top level.
func clonePtr(d *Decimal) *Decimal {
	if d == nil {
		return nil
	}
	c := *d
	return &c
}

// Rule is one rule entry: a rule type and its settings as written.
type Rule struct {
	Type     string
	Settings map[string]Scalar
}

// The file types mirror the YAML. Pointer fields tell a missing value from a
// zero one, so a missing limit is reported by name.
type strategyFile struct {
	Version    *wholeNumber      `yaml:"version"`
	Limits     *limitsFile       `yaml:"limits"`
	Watchlist  []string          `yaml:"watchlist"`
	Strategies []strategyDefFile `yaml:"strategies"`
	Sectors    map[string]string `yaml:"sectors"`
	// AssetClasses maps a symbol to stock, etf or bond_etf.
	AssetClasses map[string]string `yaml:"asset_classes"`
}

type limitsFile struct {
	MaxStockShare            *Decimal     `yaml:"max_stock_share"`
	MaxOrderValue            *amountText  `yaml:"max_order_value"`
	MaxOrdersPerDay          *wholeNumber `yaml:"max_orders_per_day"`
	MaxLossFromPeak          *Decimal     `yaml:"max_loss_from_peak"`
	DailyLossLimit           *amountText  `yaml:"daily_loss_limit"`
	MaxHoldings              *wholeNumber `yaml:"max_holdings"`
	MaxSectorShare           *Decimal     `yaml:"max_sector_share"`
	MaxLimitDistance         *Decimal     `yaml:"max_limit_distance"`
	BuyLimitMargin           *Decimal     `yaml:"buy_limit_margin"`
	FractionalShares         *bool        `yaml:"fractional_shares"`
	PriceCrossCheckTolerance *Decimal     `yaml:"price_cross_check_tolerance"`
	MinPaperWeeks            *wholeNumber `yaml:"min_paper_weeks"`
}

type strategyDefFile struct {
	Name             string              `yaml:"name"`
	Capital          *amountText         `yaml:"capital"`
	PortfolioShare   *Decimal            `yaml:"portfolio_share"`
	Stocks           []string            `yaml:"stocks"`
	IncludeWatchlist bool                `yaml:"include_watchlist"`
	Rules            []ruleFile          `yaml:"rules"`
	Limits           *strategyLimitsFile `yaml:"limits"`
	Runs             []string            `yaml:"runs"`
	Days             string              `yaml:"days"`
	PaperOnly        bool                `yaml:"paper_only"`
	CryptoFees       string              `yaml:"crypto_fees"`
}

// strategyLimitsFile is a strategy's own limits: the ones a strategy may set
// for itself.
type strategyLimitsFile struct {
	MaxHoldings     *wholeNumber `yaml:"max_holdings"`
	MaxOrderValue   *amountText  `yaml:"max_order_value"`
	MaxStockShare   *Decimal     `yaml:"max_stock_share"`
	MaxOrdersPerDay *wholeNumber `yaml:"max_orders_per_day"`
	MaxLossFromPeak *Decimal     `yaml:"max_loss_from_peak"`
	DailyLossLimit  *amountText  `yaml:"daily_loss_limit"`
	MaxSectorShare  *Decimal     `yaml:"max_sector_share"`
}

type ruleFile struct {
	Type     string            `yaml:"type"`
	Settings map[string]Scalar `yaml:"settings"`
}

// LoadStrategy reads and validates the strategy file at path.
func LoadStrategy(path string) (*Strategy, error) {
	data, err := os.ReadFile(path) //nolint:gosec // the path is the operator's own configured file
	if err != nil {
		return nil, fmt.Errorf("reading strategy file: %w", err)
	}
	return ParseStrategy(data)
}

// ParseStrategy validates strategy file bytes and returns the strategy with
// the bytes' hash. Every problem found is reported, each naming its field.
func ParseStrategy(data []byte) (*Strategy, error) {
	var f strategyFile
	if err := decodeStrict(data, &f); err != nil {
		return nil, &ValidationError{File: "strategy file", Problems: []string{err.Error()}}
	}
	p := &problems{file: "strategy file"}
	s := &Strategy{Hash: HashBytes(data)}

	switch {
	case f.Version == nil:
		p.add("version is missing")
	case int(*f.Version) != StrategyVersion:
		p.add("version is %d, but this build reads version %d", *f.Version, StrategyVersion)
	}

	if f.Limits == nil {
		p.add("limits is missing")
		f.Limits = &limitsFile{}
	}
	s.Limits = checkLimits(p, f.Limits)
	s.Watchlist = checkSymbols(p, "watchlist", f.Watchlist, false)
	s.Strategies = checkStrategies(p, f.Strategies, s.Limits)
	s.AssetClasses = checkAssetClasses(p, f.AssetClasses)
	s.Sectors = checkSectors(p, f.Sectors, s)

	if err := p.err(); err != nil {
		return nil, err
	}
	return s, nil
}

// HashBytes returns the hex SHA-256 of data, the form recorded on signals.
func HashBytes(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

var (
	ratZero = new(big.Rat)
	ratOne  = big.NewRat(1, 1)
)

// share checks a fraction of the whole. With allowZero false it must be above
// 0; it must be at most 1, or below 1 when below is set.
func share(p *problems, field string, d Decimal, allowZero, below bool) {
	r := d.Rat()
	if allowZero && r.Cmp(ratZero) < 0 || !allowZero && r.Cmp(ratZero) <= 0 {
		if allowZero {
			p.add("%s is %s, but it must not be negative", field, d)
		} else {
			p.add("%s is %s, but it must be greater than 0", field, d)
		}
		return
	}
	if below && r.Cmp(ratOne) >= 0 {
		p.add("%s is %s, but it must be less than 1 (it is a share, so 0.05 means 5%%)", field, d)
	} else if !below && r.Cmp(ratOne) > 0 {
		p.add("%s is %s, but it must be at most 1 (it is a share, so 0.10 means 10%%)", field, d)
	}
}

// amount checks a positive dollar amount with at most two decimal places and
// returns it. Problems quote the amount as it was written in the file.
func amount(p *problems, field string, a amountText) money.Money {
	if !a.m.IsPositive() {
		p.add("%s is %s, but it must be greater than 0", field, a.text)
	} else if !a.m.IsCents() {
		p.add("%s is %s, but an amount has at most 2 decimal places", field, a.text)
	}
	return a.m
}

func checkLimits(p *problems, f *limitsFile) Limits {
	var l Limits
	missing := func(name string) { p.add("limits.%s is missing", name) }

	if f.MaxStockShare == nil {
		missing("max_stock_share")
	} else {
		l.MaxStockShare = *f.MaxStockShare
		share(p, "limits.max_stock_share", l.MaxStockShare, false, false)
	}
	if f.MaxOrderValue == nil {
		missing("max_order_value")
	} else {
		l.MaxOrderValue = amount(p, "limits.max_order_value", *f.MaxOrderValue)
	}
	if f.MaxOrdersPerDay == nil {
		missing("max_orders_per_day")
	} else {
		l.MaxOrdersPerDay = int(*f.MaxOrdersPerDay)
		if l.MaxOrdersPerDay < 1 {
			p.add("limits.max_orders_per_day is %d, but it must be at least 1", l.MaxOrdersPerDay)
		}
	}
	if f.DailyLossLimit == nil {
		missing("daily_loss_limit")
	} else {
		l.DailyLossLimit = amount(p, "limits.daily_loss_limit", *f.DailyLossLimit)
	}
	if f.MaxHoldings != nil {
		p.add("limits.max_holdings is no longer set for the whole portfolio: each strategy sets its own, from 1 to %d. "+
			"Move it into each strategy as limits: max_holdings: %d, and delete it from the top-level limits",
			MaxHoldings, int(*f.MaxHoldings))
	}
	if f.MaxLossFromPeak != nil {
		d := *f.MaxLossFromPeak
		l.MaxLossFromPeak = &d
		share(p, "limits.max_loss_from_peak", d, false, true)
	}
	if f.MaxSectorShare != nil {
		d := *f.MaxSectorShare
		l.MaxSectorShare = &d
		share(p, "limits.max_sector_share", d, false, false)
	}
	if f.MaxLimitDistance == nil {
		missing("max_limit_distance")
	} else {
		l.MaxLimitDistance = *f.MaxLimitDistance
		share(p, "limits.max_limit_distance", l.MaxLimitDistance, false, true)
	}
	if f.BuyLimitMargin == nil {
		missing("buy_limit_margin")
	} else {
		l.BuyLimitMargin = *f.BuyLimitMargin
		share(p, "limits.buy_limit_margin", l.BuyLimitMargin, true, true)
	}
	if f.MaxLimitDistance != nil && f.BuyLimitMargin != nil &&
		l.BuyLimitMargin.Rat().Cmp(l.MaxLimitDistance.Rat()) > 0 {
		p.add("limits.buy_limit_margin (%s) is larger than limits.max_limit_distance (%s), so every buy would be refused",
			l.BuyLimitMargin, l.MaxLimitDistance)
	}
	if f.FractionalShares == nil {
		missing("fractional_shares")
	} else {
		l.FractionalShares = *f.FractionalShares
	}
	if f.PriceCrossCheckTolerance == nil {
		missing("price_cross_check_tolerance")
	} else {
		l.PriceCrossCheckTolerance = *f.PriceCrossCheckTolerance
		share(p, "limits.price_cross_check_tolerance", l.PriceCrossCheckTolerance, false, true)
	}
	if f.MinPaperWeeks == nil {
		missing("min_paper_weeks")
	} else {
		l.MinPaperWeeks = int(*f.MinPaperWeeks)
		if l.MinPaperWeeks < 1 {
			p.add("limits.min_paper_weeks is %d, but it must be at least 1", l.MinPaperWeeks)
		}
	}
	return l
}

// ValidSymbol reports whether sym is written as a stock symbol: capital
// letters, digits, and one dot or dash for a share class, at most 10
// characters.
func ValidSymbol(sym string) bool { return len(sym) <= maxSymbolLen && symbolText.MatchString(sym) }

// ValidAnySymbol reports whether sym is a stock symbol or a coin on the
// allowed list, CRYPTO:<code>.
func ValidAnySymbol(sym string) bool {
	if _, ok := coins.Of(sym); ok {
		return true
	}
	return ValidSymbol(sym)
}

// WithWatchlist returns a copy of s whose watchlist is watched, the
// watchlist in force, and in which each strategy with IncludeWatchlist runs
// its rules over its own stocks followed by every watched stock it does not
// already list. s itself is left as it is; the copy keeps s's hash, limits
// and sectors.
func (s *Strategy) WithWatchlist(watched []string) *Strategy {
	out := *s
	out.Watchlist = slices.Clone(watched)
	out.Strategies = make([]StrategyDef, len(s.Strategies))
	for i, def := range s.Strategies {
		def.Stocks = slices.Clone(def.Stocks)
		if def.IncludeWatchlist {
			for _, sym := range watched {
				if !slices.Contains(def.Stocks, sym) {
					def.Stocks = append(def.Stocks, sym)
				}
			}
		}
		out.Strategies[i] = def
	}
	return &out
}

// WithoutScheduled returns a copy of s holding only the strategies with no
// runs of their own: the ones the after-close job evaluates. A scheduled
// strategy's rules run at its own runs instead.
func (s *Strategy) WithoutScheduled() *Strategy {
	out := *s
	out.Strategies = slices.DeleteFunc(slices.Clone(s.Strategies), func(d StrategyDef) bool { return d.Scheduled() })
	return &out
}

// checkSymbols checks a list of symbols: well formed and not repeated. With
// crypto set it also takes a coin, CRYPTO:<code>, from the allowed list
// (package coins); the watchlist holds stocks only.
func checkSymbols(p *problems, field string, symbols []string, crypto bool) []string {
	seen := make(map[string]bool, len(symbols))
	for i, sym := range symbols {
		if coins.IsSymbol(sym) {
			switch _, ok := coins.Of(sym); {
			case !crypto:
				p.add("%s[%d] is %s, a coin; the watchlist holds stocks only, so list a coin in a strategy's stocks", field, i, sym)
				continue
			case !ok:
				p.add("%s[%d] is %s, which is not on sherwood's allowed coin list (%s)", field, i, sym,
					strings.Join(coins.Symbols(), ", "))
				continue
			}
		} else if len(sym) > maxSymbolLen || !symbolText.MatchString(sym) {
			p.add("%s[%d] is %q, which is not a stock symbol (capital letters, digits, and one . or - for a share class)", field, i, sym)
			continue
		}
		if seen[sym] {
			p.add("%s lists %s more than once", field, sym)
		}
		seen[sym] = true
	}
	return slices.Clone(symbols)
}

func checkStrategies(p *problems, defs []strategyDefFile, top Limits) []StrategyDef {
	if len(defs) == 0 {
		p.add("strategies is missing or empty")
		return nil
	}
	if len(defs) > MaxStrategies {
		p.add("strategies lists %d strategies, but a strategy file may hold at most %d", len(defs), MaxStrategies)
	}
	out := make([]StrategyDef, 0, len(defs))
	names := make(map[string]bool, len(defs))
	for i, f := range defs {
		where := fmt.Sprintf("strategies[%d]", i)
		if f.Name == "" {
			p.add("%s.name is missing", where)
		} else {
			where = fmt.Sprintf("strategy %q", f.Name)
			if f.Name == UnassignedBook {
				p.add("strategy name %q is reserved for the shares and cash no strategy owns; choose another name", f.Name)
			}
			if names[f.Name] {
				p.add("strategy name %q is used more than once", f.Name)
			}
			names[f.Name] = true
		}
		def := StrategyDef{Name: f.Name, IncludeWatchlist: f.IncludeWatchlist}
		switch {
		case f.PortfolioShare != nil:
			p.add("%s: portfolio_share is no longer used: each strategy is given a dollar amount at the start. "+
				"Replace portfolio_share with capital, such as capital: \"1000.00\", the dollars it starts with from the unassigned cash", where)
		case f.Capital == nil:
			p.add("%s: capital is missing; give the dollars the strategy starts with, such as capital: \"1000.00\"", where)
		default:
			def.Capital = amount(p, where+": capital", *f.Capital)
		}
		if len(f.Stocks) == 0 {
			p.add("%s: stocks is missing or empty", where)
		}
		def.Stocks = checkSymbols(p, where+": stocks", f.Stocks, true)
		if len(f.Rules) == 0 {
			p.add("%s: rules is missing or empty", where)
		}
		for j, r := range f.Rules {
			switch {
			case r.Type == "":
				p.add("%s: rules[%d].type is missing", where, j)
			case !KnownRuleType(r.Type):
				p.add("%s: rules[%d] has unknown rule type %q (known types: %v)", where, j, r.Type, ruleTypes)
			}
			def.Rules = append(def.Rules, Rule(r))
		}
		def.Limits = checkStrategyLimits(p, where, f.Limits, top)
		def.Runs, def.Days = checkRuns(p, where, f, def.Market())
		def.PaperOnly = f.PaperOnly
		def.CryptoFees = checkCrypto(p, where, f, def)
		out = append(out, def)
	}
	return out
}

// checkRuns checks a strategy's runs and days: one to MaxRuns times of day
// written HH:MM, none twice, each one when the strategy's market can be open
// on the days it names. days needs runs, and defaults to trading days.
func checkRuns(p *problems, where string, f strategyDefFile, market clock.Market) ([]clock.TimeOfDay, Days) {
	if f.Runs == nil {
		if f.Days != "" {
			p.add("%s: days is %q, but the strategy sets no runs; days says which days its runs are held on", where, f.Days)
		}
		return nil, ""
	}
	hours := clock.MustHours(market)
	days := Days(f.Days)
	switch days {
	case "":
		days = DaysTradingDays
	case DaysTradingDays:
	case DaysEveryDay:
		if !hours.OpenEveryDay() {
			p.add("%s: days is every_day, but the %s market is closed on weekends and exchange holidays; use trading_days",
				where, market)
		}
	default:
		p.add("%s: days is %q; give trading_days or every_day", where, f.Days)
	}
	switch n := len(f.Runs); {
	case n == 0:
		p.add("%s: runs is empty; give one to %d times of day, such as runs: [\"09:30\", \"16:00\"], or leave runs out for the after-close run", where, MaxRuns)
	case n > MaxRuns:
		p.add("%s: runs lists %d times, but a strategy runs at most %d times a day", where, n, MaxRuns)
	}
	out := make([]clock.TimeOfDay, 0, len(f.Runs))
	seen := map[clock.TimeOfDay]bool{}
	for i, text := range f.Runs {
		t, err := clock.ParseTimeOfDay(text)
		if err != nil {
			p.add("%s: runs[%d] is %q, which is not a time of day written HH:MM in US Eastern time, such as \"09:30\"", where, i, text)
			continue
		}
		if seen[t] {
			p.add("%s: runs lists %s more than once", where, t)
			continue
		}
		seen[t] = true
		if why := hours.NeverOpenAt(t); why != "" {
			p.add("%s: runs has %s ET, when the market is closed: %s; choose a time the market is open", where, t, why)
			continue
		}
		out = append(out, t)
	}
	return out, days
}

// checkStrategyLimits resolves one strategy's limits: its own where it sets
// them, the top level's for the rest. A limit missing from both is reported
// against the strategy only when the top level may leave it out, so a missing
// top-level limit is not reported twice.
func checkStrategyLimits(p *problems, where string, f *strategyLimitsFile, top Limits) StrategyLimits {
	if f == nil {
		f = &strategyLimitsFile{}
	}
	l := StrategyLimits{MaxOrderValue: top.MaxOrderValue, MaxStockShare: top.MaxStockShare, MaxOrdersPerDay: top.MaxOrdersPerDay,
		DailyLossLimit: top.DailyLossLimit, MaxSectorShare: clonePtr(top.MaxSectorShare)}
	field := func(name string) string {
		l.Own = append(l.Own, name)
		return where + ": limits." + name
	}
	if f.MaxHoldings == nil {
		p.add("%s: limits.max_holdings is missing; each strategy sets its own, from 1 to %d", where, MaxHoldings)
	} else {
		l.MaxHoldings = int(*f.MaxHoldings)
		if name := field("max_holdings"); l.MaxHoldings < 1 || l.MaxHoldings > MaxHoldings {
			p.add("%s is %d, but it must be from 1 to %d", name, l.MaxHoldings, MaxHoldings)
		}
	}
	if f.MaxOrderValue != nil {
		l.MaxOrderValue = amount(p, field("max_order_value"), *f.MaxOrderValue)
	}
	if f.MaxStockShare != nil {
		l.MaxStockShare = *f.MaxStockShare
		share(p, field("max_stock_share"), l.MaxStockShare, false, false)
	}
	if f.MaxOrdersPerDay != nil {
		l.MaxOrdersPerDay = int(*f.MaxOrdersPerDay)
		if name := field("max_orders_per_day"); l.MaxOrdersPerDay < 1 {
			p.add("%s is %d, but it must be at least 1", name, l.MaxOrdersPerDay)
		}
	}
	if f.DailyLossLimit != nil {
		l.DailyLossLimit = amount(p, field("daily_loss_limit"), *f.DailyLossLimit)
	}
	if f.MaxSectorShare != nil {
		d := *f.MaxSectorShare
		l.MaxSectorShare = &d
		share(p, field("max_sector_share"), d, false, false)
	}
	switch {
	case f.MaxLossFromPeak != nil:
		l.MaxLossFromPeak = *f.MaxLossFromPeak
		share(p, field("max_loss_from_peak"), l.MaxLossFromPeak, false, true)
	case top.MaxLossFromPeak != nil:
		l.MaxLossFromPeak = *top.MaxLossFromPeak
	default:
		p.add("%s: limits.max_loss_from_peak is missing; set it in the strategy's limits or in the file's top-level limits", where)
	}
	return l
}

// checkCrypto checks what a strategy holding coins must set: its own runs,
// because a coin is priced at a run, not by the after-close job; and its
// crypto_fees, which names how its crypto trades are charged.
func checkCrypto(p *problems, where string, f strategyDefFile, def StrategyDef) coins.FeeModel {
	if def.HoldsCrypto() && f.Runs == nil {
		p.add("%s: it holds %s, so it must set runs: crypto is priced and traded only at a strategy's own runs, "+
			"such as runs: [\"09:25\", \"15:55\"]", where, strings.Join(slices.DeleteFunc(slices.Clone(def.Stocks),
			func(s string) bool { return !coins.IsSymbol(s) }), ", "))
	}
	if f.CryptoFees == "" {
		return coins.DefaultFeeModel
	}
	m := coins.FeeModel(f.CryptoFees)
	if !slices.Contains(coins.FeeModels(), m) {
		names := make([]string, 0, 3)
		for _, x := range coins.FeeModels() {
			names = append(names, string(x))
		}
		p.add("%s: crypto_fees is %q; give %s", where, f.CryptoFees, strings.Join(names, ", "))
	}
	return m
}

// maxSectorLen bounds a sector name's length.
const maxSectorLen = 40

// checkSectors checks the sectors map: each key a stock symbol, each sector a
// short name. An ETF or bond ETF with no sector gets its class name as its
// sector. Every stock of a strategy whose sector limit is set must have
// a sector, and the watchlist's too when that strategy includes it, because
// the risk check could not measure a buy of a stock with none.
func checkSectors(p *problems, sectors map[string]string, s *Strategy) map[string]string {
	symbols := make([]string, 0, len(sectors))
	for sym := range sectors {
		symbols = append(symbols, sym)
	}
	slices.Sort(symbols)
	out := make(map[string]string, len(sectors))
	for _, sym := range symbols {
		name := sectors[sym]
		if coins.IsSymbol(sym) {
			p.add("sectors has %s, a coin; every coin counts under the crypto sector, so leave it out", sym)
			continue
		}
		if len(sym) > maxSymbolLen || !symbolText.MatchString(sym) {
			p.add("sectors has %q, which is not a stock symbol (capital letters, digits, and one . or - for a share class)", sym)
			continue
		}
		switch {
		case strings.TrimSpace(name) == "":
			p.add("sectors.%s is empty; give the stock's sector, such as technology", sym)
		case strings.TrimSpace(name) != name:
			p.add("sectors.%s is %q, which starts or ends with a space", sym, name)
		case len(name) > maxSectorLen || strings.ContainsFunc(name, unicode.IsControl):
			p.add("sectors.%s is not a sector name (at most %d characters, on one line)", sym, maxSectorLen)
		}
		out[sym] = name
	}
	out = classSectors(out, s.AssetClasses)
	for _, def := range s.Strategies {
		for _, sym := range def.Stocks {
			if coins.IsSymbol(sym) {
				out[sym] = string(ClassCrypto)
			}
		}
	}
	need, why := s.SectorsNeeded()
	if len(need) == 0 {
		return out
	}
	if len(out) == 0 {
		p.add("sectors is missing, but max_sector_share is set for %s, so each of its stocks needs a sector", why[need[0]])
		return out
	}
	for _, sym := range need {
		if _, ok := out[sym]; !ok {
			p.add("sectors has no sector for %s, but max_sector_share is set for %s", sym, why[sym])
		}
	}
	return out
}

// SectorsNeeded lists the stocks that need a sector, in the file's order:
// each stock of a strategy whose sector limit is set, and the watchlist's
// when that strategy includes it. why names, for each, the first strategy
// that needs it.
func (s *Strategy) SectorsNeeded() (need []string, why map[string]string) {
	why = make(map[string]string)
	for _, def := range s.Strategies {
		if def.Limits.MaxSectorShare == nil {
			continue
		}
		syms := def.Stocks
		if def.IncludeWatchlist {
			syms = append(slices.Clone(syms), s.Watchlist...)
		}
		for _, sym := range syms {
			if _, ok := why[sym]; !ok {
				why[sym] = fmt.Sprintf("strategy %q", def.Name)
				need = append(need, sym)
			}
		}
	}
	return need, why
}
