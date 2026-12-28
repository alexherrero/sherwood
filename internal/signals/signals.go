package signals

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"time"

	"github.com/alexherrero/sherwood/internal/clock"
	"github.com/alexherrero/sherwood/internal/config"
	"github.com/alexherrero/sherwood/internal/holdings"
	"github.com/alexherrero/sherwood/internal/money"
	"github.com/alexherrero/sherwood/internal/prices"
	"github.com/alexherrero/sherwood/internal/research"
	"github.com/alexherrero/sherwood/internal/rules"
	"github.com/alexherrero/sherwood/internal/store"
)

// ErrInput is wrapped by Evaluate's errors about its inputs.
var ErrInput = errors.New("signals: bad input")

// Side is an order's side.
type Side string

// The sides.
const (
	SideBuy  Side = "buy"
	SideSell Side = "sell"
)

// Kind is a signal's kind.
type Kind string

// The signal kinds. StopSell is the protective sell, made by a stop rule.
const (
	KindBuy      Kind = "buy"
	KindAdd      Kind = "add"
	KindTrim     Kind = "trim"
	KindSell     Kind = "sell"
	KindStopSell Kind = "stop_sell"
)

// Side is the side an order for this kind of signal takes.
func (k Kind) Side() Side {
	if k == KindBuy || k == KindAdd {
		return SideBuy
	}
	return SideSell
}

// Suggestion is what the rules suggest doing with a holding.
type Suggestion string

// The suggestions.
const (
	Hold        Suggestion = "hold"
	SuggestAdd  Suggestion = "add"
	SuggestTrim Suggestion = "trim"
	SuggestSell Suggestion = "sell"
)

// Signal is one stock's signal from one strategy on one trading date.
type Signal struct {
	// Key is the idempotency key: Key(Strategy, Symbol, Side, Kind, Date).
	Key      string
	Strategy string
	Symbol   string
	// Date is the trading date, midnight Eastern.
	Date time.Time
	Side Side
	Kind Kind
	// Rule is the type of the rule whose reason is kept.
	Rule string
	// Reason is "<rule type>: <reason>".
	Reason string
	// StrategyHash is the hex SHA-256 of the strategy file.
	StrategyHash string
}

// HoldingSuggestion is the rules' suggestion for one holding a strategy
// trades.
type HoldingSuggestion struct {
	Strategy   string
	Symbol     string
	Date       time.Time
	Suggestion Suggestion
	// Reason is "<rule type>: <reason>", or empty for a hold no rule gave a
	// reason for.
	Reason string
	// Stop is the highest stop the strategy's stop rules give, or nil.
	Stop         *money.Price
	StrategyHash string
}

// Key is a signal's idempotency key: the hex SHA-256 of its strategy, stock,
// side, kind and trading date, encoded as a JSON array of strings so no two
// different sets of fields can give the same text.
func Key(strategy, symbol string, side Side, kind Kind, date time.Time) string {
	b, err := json.Marshal([]string{strategy, symbol, string(side), string(kind),
		clock.DateOf(date).Format(clock.DateLayout)})
	if err != nil {
		panic("signals: encoding a key: " + err.Error()) // a slice of strings always encodes
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// RunKey is the key of a signal made at a scheduled run of its strategy,
// and of the order made from it: Key's fields and the run's time, so two
// runs on one trading date make two keys, and the same run made again
// makes the same one.
func RunKey(strategy, symbol string, side Side, kind Kind, date, run time.Time) string {
	b, err := json.Marshal([]string{strategy, symbol, string(side), string(kind),
		clock.DateOf(date).Format(clock.DateLayout), store.FormatTime(run)})
	if err != nil {
		panic("signals: encoding a key: " + err.Error())
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// Inputs is everything one rules run reads.
type Inputs struct {
	// Date is the trading date; only its Eastern calendar date is read.
	Date time.Time
	// Strategy is the loaded strategy file. Evaluate validates its rules.
	Strategy *config.Strategy
	// Day is the date's price check, or nil if the date was never checked.
	Day *prices.Day
	// Bars are each stock's stored bars from the day's primary source,
	// oldest first. Bars after Date are ignored.
	Bars map[string][]prices.Bar
	// Holdings are the account's holdings now.
	Holdings []holdings.Holding
	// Books are the strategies' books. When set, each strategy's rules see
	// only its own book's holdings, and shares no strategy owns get no
	// signals. When nil, every strategy sees Holdings.
	Books *holdings.Books
	Extras
}

// Extras is what only some rules read: the filters' research data and
// buy_and_hold's last sells.
type Extras struct {
	// Research is each stock's stored research data, or nil. A stock with
	// none gets no Research, and every filter fails it.
	Research map[string]*research.Data
	// LastSold is, by strategy and then stock, the trading date the
	// strategy last sold the stock.
	LastSold map[string]map[string]time.Time
}

// Plan is what one rules run decided.
type Plan struct {
	// Date is the trading date, midnight Eastern.
	Date time.Time
	// Missing says why the date gave nothing at all, or is empty when its
	// prices were usable.
	Missing string
	// Excluded are the strategies' stocks that got no signal because their
	// prices were not usable on the date, sorted and without repeats.
	Excluded []string
	// Signals are in the strategy file's order of strategies, then by symbol.
	Signals []Signal
	// Suggestions are in the same order.
	Suggestions []HoldingSuggestion
}

var hexHash = regexp.MustCompile(`^[0-9a-f]{64}$`)

// Evaluate runs every strategy's rules for one trading date. It reads nothing
// but its inputs, so the same inputs always give the same plan.
func Evaluate(in Inputs) (*Plan, error) {
	if in.Strategy == nil {
		return nil, fmt.Errorf("%w: no strategy file", ErrInput)
	}
	if !hexHash.MatchString(in.Strategy.Hash) {
		return nil, fmt.Errorf("%w: the strategy file's hash %q is not a hex SHA-256", ErrInput, in.Strategy.Hash)
	}
	if err := rules.Validate(in.Strategy); err != nil {
		return nil, err
	}
	date := clock.DateOf(in.Date)
	ds := date.Format(clock.DateLayout)
	plan := &Plan{Date: date}
	switch {
	case in.Day == nil:
		plan.Missing = "the prices for " + ds + " were not checked"
		return plan, nil
	case in.Day.DateString() != ds:
		return nil, fmt.Errorf("%w: the price check is for %s, not %s", ErrInput, in.Day.DateString(), ds)
	case !in.Day.Usable:
		plan.Missing = "the prices for " + ds + " are missing: " + in.Day.Detail
		return plan, nil
	}

	excluded := map[string]bool{}
	for _, def := range in.Strategy.Strategies {
		own := in.Holdings
		var capital money.Money
		if in.Books != nil {
			own = in.Books.Holdings(def.Name)
			capital = bookValue(in.Books.CashOf(def.Name), own, in, ds)
		}
		err := evaluateDef(plan, def, own, capital, in.Extras, in.Strategy.Hash, date, time.Time{},
			func(sym string) bool { return !in.Day.Excluded(sym) },
			func(sym string, active bool) ([]rules.Bar, error) { return barsFor(in.Bars[sym], sym, ds, active) },
			func(sym string, kind Kind) string { return Key(def.Name, sym, kind.Side(), kind, date) },
			excluded)
		if err != nil {
			return nil, err
		}
	}
	plan.Excluded = slices.Sorted(maps.Keys(excluded))
	return plan, nil
}

// bookValue is a book's cash plus its holdings at the closes of date ds, or
// zero when a holding has no usable close that day. The proposer values the
// book the same way when it sizes the order.
func bookValue(cash money.Money, own []holdings.Holding, in Inputs, ds string) money.Money {
	v := cash
	for _, h := range own {
		bars := in.Bars[h.Symbol]
		i := slices.IndexFunc(bars, func(b prices.Bar) bool { return b.DateString() == ds })
		if i < 0 || in.Day.Excluded(h.Symbol) {
			return money.Money{}
		}
		v = v.Add(h.Value(bars[i].Close))
	}
	return v
}

// evaluateDef runs one strategy's rules over its stocks and adds its
// signals and suggestions to plan. active says which stocks have usable
// prices, bars gives each stock's bars, and key each signal's key; a stock
// that is not active is added to excluded. capital is the book's value, or
// zero when it is not known.
func evaluateDef(plan *Plan, def config.StrategyDef, own []holdings.Holding, capital money.Money, ex Extras, hash string, date, at time.Time,
	active func(string) bool, bars func(string, bool) ([]rules.Bar, error), key func(string, Kind) string,
	excluded map[string]bool) error {
	held := make(map[string]*rules.Holding, len(own))
	for _, h := range own {
		cost, err := h.CostPrice()
		if err != nil {
			return fmt.Errorf("%w: holding %s: %w", ErrInput, h.Symbol, err)
		}
		held[h.Symbol] = &rules.Holding{Quantity: h.Quantity, Cost: cost, Opened: h.Opened}
	}
	set, err := rules.ParseSet(def)
	if err != nil {
		return err
	}
	symbols := slices.Clone(def.Stocks)
	unlisted := map[string]bool{}
	if set.HoldsList {
		// buy_and_hold and trend_blend sell a holding that has left the list.
		for _, h := range own {
			if !slices.Contains(def.Stocks, h.Symbol) {
				symbols = append(symbols, h.Symbol)
				unlisted[h.Symbol] = true
			}
		}
	}
	symbols = slices.Compact(slices.Sorted(slices.Values(symbols)))
	inputs := make([]rules.Input, len(symbols))
	on := make([]bool, len(symbols))
	for i, sym := range symbols {
		on[i] = active(sym)
		if !on[i] {
			excluded[sym] = true
		}
		b, err := bars(sym, on[i])
		if err != nil {
			return err
		}
		inputs[i] = rules.Input{Symbol: sym, Bars: b, Holding: held[sym], At: at, Unlisted: unlisted[sym],
			LastSold: ex.LastSold[def.Name][sym], Capital: capital}
		if d := ex.Research[sym]; d != nil {
			inputs[i].Research = d.View(date)
		}
	}
	verdicts, err := set.Combine(inputs, func(i int) bool { return on[i] })
	if err != nil {
		return fmt.Errorf("signals: strategy %q: %w", def.Name, err)
	}
	for _, v := range verdicts {
		_, isHeld := held[v.Symbol]
		if kind, ok := kindOf(v.Action, isHeld); ok {
			plan.Signals = append(plan.Signals, Signal{
				Key:      key(v.Symbol, kind),
				Strategy: def.Name, Symbol: v.Symbol, Date: date,
				Side: kind.Side(), Kind: kind, Rule: v.Rule, Reason: v.Reason,
				StrategyHash: hash,
			})
		}
		if isHeld {
			plan.Suggestions = append(plan.Suggestions, HoldingSuggestion{
				Strategy: def.Name, Symbol: v.Symbol, Date: date,
				Suggestion: suggestionOf(v.Action), Reason: v.Reason, Stop: v.Stop,
				StrategyHash: hash,
			})
		}
	}
	return nil
}

// RunInputs is everything one scheduled run of one strategy reads.
type RunInputs struct {
	// Strategy is the loaded strategy file, with the watchlist in force
	// applied; only the strategy named Name runs.
	Strategy *config.Strategy
	Name     string
	// Date is the run's trading date and At the instant it was due.
	Date time.Time
	At   time.Time
	// Prices is the run's cross-checked current prices: each agreed price
	// is the latest point of its stock's bars.
	Prices *prices.RunPrices
	// Bars are each stock's stored daily bars from the primary source,
	// oldest first. Only those before Date are read.
	Bars map[string][]prices.Bar
	// Holdings are the strategy's book's holdings.
	Holdings []holdings.Holding
	Extras
}

// EvaluateRun runs one strategy's rules at one of its scheduled runs. The
// rules still read daily bars: each stock's stored bars before the run's
// trading date, then the run's checked price as the latest point, dated
// the trading date. A stock without an agreed current price gets no
// signals. Each signal's key carries the run (RunKey). It reads nothing but
// its inputs, so the same inputs always give the same plan.
func EvaluateRun(in RunInputs) (*Plan, error) {
	if in.Strategy == nil {
		return nil, fmt.Errorf("%w: no strategy file", ErrInput)
	}
	if !hexHash.MatchString(in.Strategy.Hash) {
		return nil, fmt.Errorf("%w: the strategy file's hash %q is not a hex SHA-256", ErrInput, in.Strategy.Hash)
	}
	if in.Prices == nil || in.At.IsZero() {
		return nil, fmt.Errorf("%w: a run needs its checked prices and its time", ErrInput)
	}
	if err := rules.Validate(in.Strategy); err != nil {
		return nil, err
	}
	i := slices.IndexFunc(in.Strategy.Strategies, func(d config.StrategyDef) bool { return d.Name == in.Name })
	if i < 0 {
		return nil, fmt.Errorf("%w: no strategy named %q", ErrInput, in.Name)
	}
	def := in.Strategy.Strategies[i]
	date := clock.DateOf(in.Date)
	ds := date.Format(clock.DateLayout)
	agreed := in.Prices.Agreed()
	plan := &Plan{Date: date}
	excluded := map[string]bool{}
	// No rule that reads the capital runs at a scheduled run.
	err := evaluateDef(plan, def, in.Holdings, money.Money{}, in.Extras, in.Strategy.Hash, date, in.At,
		func(sym string) bool { _, ok := agreed[sym]; return ok },
		func(sym string, active bool) ([]rules.Bar, error) {
			out := make([]rules.Bar, 0, len(in.Bars[sym])+1)
			for _, b := range in.Bars[sym] {
				if b.DateString() >= ds {
					continue
				}
				if b.Symbol != sym {
					return nil, fmt.Errorf("%w: a bar for %s is filed under %s", ErrInput, b.Symbol, sym)
				}
				out = append(out, rules.Bar{Date: b.Date, High: b.High, Low: b.Low, Close: b.Close})
			}
			if active {
				p := agreed[sym]
				out = append(out, rules.Bar{Date: date, High: p, Low: p, Close: p})
			}
			return out, nil
		},
		func(sym string, kind Kind) string { return RunKey(def.Name, sym, kind.Side(), kind, date, in.At) },
		excluded)
	if err != nil {
		return nil, err
	}
	plan.Excluded = slices.Sorted(maps.Keys(excluded))
	return plan, nil
}

// barsFor turns one stock's stored bars into the rules' bars, ending on the
// trading date for a stock whose prices were usable that day and before it
// for one whose were not.
func barsFor(stored []prices.Bar, sym, date string, active bool) ([]rules.Bar, error) {
	out := make([]rules.Bar, 0, len(stored))
	for _, b := range stored {
		d := b.DateString()
		if d > date || (!active && d == date) {
			continue
		}
		if b.Symbol != sym {
			return nil, fmt.Errorf("%w: a bar for %s is filed under %s", ErrInput, b.Symbol, sym)
		}
		out = append(out, rules.Bar{Date: b.Date, High: b.High, Low: b.Low, Close: b.Close})
	}
	if active && (len(out) == 0 || out[len(out)-1].Date.In(clock.Eastern).Format(clock.DateLayout) != date) {
		return nil, fmt.Errorf("%w: %s's prices agreed on %s, but its primary bar for that date is not stored", ErrInput, sym, date)
	}
	return out, nil
}

// kindOf is the signal a verdict makes, if any.
func kindOf(a rules.Action, held bool) (Kind, bool) {
	switch a {
	case rules.ActionStopSell:
		return KindStopSell, true
	case rules.ActionSell:
		return KindSell, true
	case rules.ActionTrim:
		return KindTrim, true
	case rules.ActionEntry:
		if held {
			return KindAdd, true
		}
		return KindBuy, true
	default:
		return "", false
	}
}

func suggestionOf(a rules.Action) Suggestion {
	switch a {
	case rules.ActionStopSell, rules.ActionSell:
		return SuggestSell
	case rules.ActionTrim:
		return SuggestTrim
	case rules.ActionEntry:
		return SuggestAdd
	default:
		return Hold
	}
}
