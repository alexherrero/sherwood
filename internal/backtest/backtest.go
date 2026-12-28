package backtest

import (
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/shopspring/decimal"

	"github.com/alexherrero/sherwood/internal/clock"
	"github.com/alexherrero/sherwood/internal/coins"
	"github.com/alexherrero/sherwood/internal/config"
	"github.com/alexherrero/sherwood/internal/fill"
	"github.com/alexherrero/sherwood/internal/money"
	"github.com/alexherrero/sherwood/internal/prices"
	"github.com/alexherrero/sherwood/internal/research"
	"github.com/alexherrero/sherwood/internal/rules"
)

// divPlaces is how many decimal places a division keeps.
const divPlaces = 12

// Config is what one back-test reads.
type Config struct {
	// Strategy is a strategy file that has passed rules.Validate.
	Strategy *config.Strategy
	// Bars are each stock's daily bars, oldest first, keyed by symbol. A
	// coin's daily bars are by UTC day, every day of the week.
	Bars map[string][]prices.Bar
	// Intraday are coins' intraday bars, oldest first, keyed by symbol. A
	// strategy whose stocks are all coins with intraday bars is replayed at
	// its runs: times of day instead of daily closes (see runIntraday).
	Intraday map[string][]prices.IntradayBar
	// Capital, when above zero, is every strategy's starting capital in place
	// of its own capital in the strategy file. Zero gives each strategy its
	// own.
	Capital money.Money
	// From and To bound the dates traded, both inclusive, read as Eastern
	// dates. The zero time leaves that end open. Bars before From are still
	// read by the rules as history.
	From, To time.Time
	// Research is each stock's research data, keyed by symbol: for the
	// filter rules, and for the dividends a holding is paid. A stock with
	// none fails every filter and is paid no dividends.
	Research map[string]*research.Data
}

// ErrConfig is wrapped by the error Run returns for a bad Config.
var ErrConfig = errors.New("backtest: bad input")

// Side is a trade's direction.
type Side string

// The sides.
const (
	Bought Side = "buy"
	Sold   Side = "sell"
)

// Trade is one filled order.
type Trade struct {
	Date     time.Time
	Symbol   string
	Side     Side
	Quantity money.Quantity
	Price    money.Price
	Value    money.Money
	// Fee is what a coin's fill was charged under the fee table (package
	// coins); zero for a stock.
	Fee money.Money
	// Profit is the sale's value, less its fee, less the average cost of
	// the shares sold (a buy's fee is part of its cost). It is zero for a
	// buy.
	Profit money.Money
	// Why is the rule's reason for the order, then the fill's reason.
	Why string
}

// Payment is one dividend paid on a holding, credited to cash on its
// ex-date.
type Payment struct {
	Date   time.Time // the ex-date, a calendar date at UTC midnight
	Symbol string
	// Quantity is the shares held when the ex-date began, and PerShare the
	// dividend per share, split-adjusted to the bars' basis.
	Quantity money.Quantity
	PerShare decimal.Decimal
	// Value is Quantity times PerShare, rounded to the cent.
	Value money.Money
}

// Result is one strategy's back-test.
type Result struct {
	Name string
	// Capital is the strategy's starting capital: its own from the strategy
	// file, or Config.Capital when that is set.
	Capital money.Money
	// First and Last are the first and last trading dates replayed. Days is
	// how many there were.
	First, Last time.Time
	Days        int
	Final       money.Money
	// Return, MaxDrawdown, WinRate and Turnover are ratios (0.05 is 5%).
	// WinRate is meaningless when Sells is zero.
	Return, MaxDrawdown, WinRate, Turnover decimal.Decimal
	AverageValue                           money.Money
	BoughtValue, SoldValue                 money.Money
	Buys, Sells, StopSells, Wins           int
	Unfilled, BlockedCash, BlockedHoldings int
	NoSizing                               int
	HeldAtEnd                              int
	// Fees is every fee charged, from the fee table, for coins.
	Fees   money.Money
	Trades []Trade
	// Runs, for a replay at a strategy's run times, is how many runs were
	// replayed; zero for a replay on daily closes.
	Runs int
	// Notes say where the filter rules' data falls short of the replay.
	Notes []string
	// Dividends is every dividend paid on the strategy's holdings, and
	// Payments each one. DividendsCounted is false when none of the
	// strategy's stocks has research data, so no dividend could be counted.
	// NoDividendData names the stocks without it.
	Dividends        money.Money
	Payments         []Payment
	DividendsCounted bool
	NoDividendData   []string
}

// Report is a back-test of every strategy in a strategy file.
type Report struct {
	StrategyHash string
	// Capital is Config.Capital: every strategy's starting capital, or zero
	// when each started with its own.
	Capital money.Money
	Results []Result
}

// Run back-tests every strategy in cfg.Strategy, in the file's order.
func Run(cfg Config) (*Report, error) {
	if cfg.Strategy == nil {
		return nil, fmt.Errorf("%w: no strategy file", ErrConfig)
	}
	if cfg.Capital.IsNegative() {
		return nil, fmt.Errorf("%w: starting capital must not be below zero", ErrConfig)
	}
	if err := rules.Validate(cfg.Strategy); err != nil {
		return nil, err
	}
	rep := &Report{StrategyHash: cfg.Strategy.Hash, Capital: cfg.Capital}
	for _, def := range cfg.Strategy.Strategies {
		res, err := runStrategy(cfg, def)
		if err != nil {
			return nil, fmt.Errorf("strategy %q: %w", def.Name, err)
		}
		rep.Results = append(rep.Results, *res)
	}
	return rep, nil
}

// series is one stock's bars, in both shapes the replay needs.
type series struct {
	bars  []prices.Bar
	rules []rules.Bar
	// at maps a date key to the bar's index.
	at map[int]int
}

// position is a holding during the replay.
type position struct {
	qty    money.Quantity
	basis  money.Money // what the shares held cost in all
	opened time.Time
	stop   *money.Price
}

// cost is the average cost per share, rounded to the cent.
func (p *position) cost() (money.Price, error) {
	return money.RoundPrice(p.basis.Decimal().DivRound(p.qty.Decimal(), divPlaces))
}

// order is an order made after one date's close, worked on the next.
type order struct {
	symbol string
	kind   fill.Kind
	qty    money.Quantity
	limit  money.Price
	stop   bool // the sell came from a stop rule
	why    string
}

// dayKey turns a date into a number that orders like the date, reading its
// Eastern year, month and day.
func dayKey(t time.Time) int {
	y, m, d := t.In(clock.Eastern).Date()
	return y*10000 + int(m)*100 + d
}

func ratio(a, b decimal.Decimal) decimal.Decimal {
	if b.IsZero() {
		return decimal.Zero
	}
	return a.DivRound(b, divPlaces)
}

// sim is one strategy's replay.
type sim struct {
	cfg     Config
	def     config.StrategyDef
	rules   rules.Set
	policy  money.QuantityPolicy
	margin  decimal.Decimal
	maxHeld int
	symbols []string // sorted
	series  map[string]*series

	cash    money.Money
	held    map[string]*position
	pending []order
	// lastSold is each stock's last sell date, for buy_and_hold.
	lastSold map[string]time.Time
	res      *Result

	peak, sumValue money.Money
	// dividends are each stock's dividends, split-adjusted, oldest first,
	// and paidThrough is the day key through which they have been paid.
	dividends   map[string][]rules.Dividend
	paidThrough int
	// fills are the strategy's own fills so far, for a coin fee's tier
	// (its trailing 30-day volume).
	fills []filled
}

// filled is one fill's time and value.
type filled struct {
	at    time.Time
	value money.Money
}

// policyFor is the quantity rule for sym: a coin's own increment, or the
// fractional-shares setting for a stock.
func (s *sim) policyFor(sym string) money.QuantityPolicy {
	if coins.IsSymbol(sym) {
		return coins.Policy(sym, true)
	}
	return s.policy
}

// volume is the strategy's own traded value in the 30 days before at.
func (s *sim) volume(at time.Time) money.Money {
	var v money.Money
	since := at.AddDate(0, 0, -30)
	for _, f := range s.fills {
		if !f.at.Before(since) && f.at.Before(at) {
			v = v.Add(f.value)
		}
	}
	return v
}

// fee is what a fill of value in sym at at is charged: the fee table's
// rate for the strategy's fee model, at the tier of its trailing volume.
// A stock pays none.
func (s *sim) fee(sym string, value money.Money, at time.Time) (money.Money, string, error) {
	if !coins.IsSymbol(sym) {
		return money.Money{}, "", nil
	}
	return coins.Fee(s.def.CryptoFees, value, s.volume(at))
}

func runStrategy(cfg Config, def config.StrategyDef) (*Result, error) {
	if intraday, err := isIntraday(cfg, def); err != nil {
		return nil, err
	} else if intraday {
		return runIntraday(cfg, def)
	}
	s, err := newSim(cfg, def)
	if err != nil {
		return nil, err
	}
	var dates []int
	for _, sym := range s.symbols {
		bars, ok := cfg.Bars[sym]
		if !ok || len(bars) == 0 {
			return nil, fmt.Errorf("%w: no bars for %s", ErrConfig, sym)
		}
		if err := s.addSeries(sym, bars); err != nil {
			return nil, err
		}
		for _, b := range bars {
			dates = append(dates, dayKey(b.Date))
		}
	}
	slices.Sort(dates)
	dates = slices.Compact(dates)

	from, to := 0, 99991231
	if !cfg.From.IsZero() {
		from = dayKey(cfg.From)
	}
	if !cfg.To.IsZero() {
		to = dayKey(cfg.To)
	}
	for _, d := range dates {
		if d < from || d > to {
			continue
		}
		if err := s.day(d); err != nil {
			return nil, err
		}
	}
	if s.res.Days == 0 {
		return nil, fmt.Errorf("%w: no trading dates in the range", ErrConfig)
	}
	s.finish()
	s.res.Notes = researchNotes(cfg, def, s.rules, s.res.First)
	return s.res, nil
}

// newSim sets up one strategy's replay, with no bars yet.
func newSim(cfg Config, def config.StrategyDef) (*sim, error) {
	sr, err := rules.ParseSet(def)
	if err != nil {
		return nil, err
	}
	capital := def.Capital
	if cfg.Capital.IsPositive() {
		capital = cfg.Capital
	}
	if !capital.IsPositive() {
		return nil, fmt.Errorf("%w: the strategy's capital must be above zero", ErrConfig)
	}
	margin, err := decimal.NewFromString(cfg.Strategy.Limits.BuyLimitMargin.String())
	if err != nil {
		return nil, fmt.Errorf("%w: buy_limit_margin %q", ErrConfig, cfg.Strategy.Limits.BuyLimitMargin)
	}
	s := &sim{
		cfg:      cfg,
		def:      def,
		rules:    sr,
		policy:   money.PolicyFor(cfg.Strategy.Limits.FractionalShares),
		margin:   margin,
		maxHeld:  min(def.Limits.MaxHoldings, config.MaxHoldings),
		symbols:  slices.Sorted(slices.Values(def.Stocks)),
		series:   map[string]*series{},
		cash:     capital,
		held:     map[string]*position{},
		lastSold: map[string]time.Time{},
		res:      &Result{Name: def.Name, Capital: capital},
	}
	s.symbols = slices.Compact(s.symbols)
	s.dividends = map[string][]rules.Dividend{}
	for _, sym := range s.symbols {
		if coins.IsSymbol(sym) {
			continue
		}
		if r := cfg.Research[sym]; r != nil {
			s.dividends[sym] = r.AdjustedDividends()
			s.res.DividendsCounted = true
		} else {
			s.res.NoDividendData = append(s.res.NoDividendData, sym)
		}
	}
	return s, nil
}

// exKey is a dividend's ex-date as a day key. The ex-date is a calendar
// date held at UTC midnight, so its UTC date is read, not its Eastern one.
func exKey(t time.Time) int {
	y, m, d := t.UTC().Date()
	return y*10000 + int(m)*100 + d
}

// payDividends credits to cash every dividend that went ex after the last
// day paid and on or before date d, on the shares held as d begins: before
// d's fills, so shares sold at d's open are paid and shares bought on d are
// not. A dividend is credited on its ex-date, though the company pays it
// some weeks later.
func (s *sim) payDividends(d int) {
	from := s.paidThrough
	s.paidThrough = d
	if from == 0 {
		return // nothing is held before the first day
	}
	for _, sym := range s.symbols {
		p, ok := s.held[sym]
		if !ok {
			continue
		}
		for _, div := range s.dividends[sym] {
			k := exKey(div.ExDate)
			if k <= from || k > d {
				continue
			}
			v := money.FromDecimal(div.Amount.Mul(p.qty.Decimal())).RoundCents()
			s.cash = s.cash.Add(v)
			s.res.Dividends = s.res.Dividends.Add(v)
			s.res.Payments = append(s.res.Payments, Payment{Date: div.ExDate, Symbol: sym, Quantity: p.qty,
				PerShare: div.Amount, Value: v})
		}
	}
}

// addSeries checks sym's daily bars and adds them to the replay.
func (s *sim) addSeries(sym string, bars []prices.Bar) error {
	se := &series{bars: bars, at: map[int]int{}}
	for i, b := range bars {
		k := dayKey(b.Date)
		if i > 0 && k <= dayKey(bars[i-1].Date) {
			return fmt.Errorf("%w: %s bars are not in date order at %s", ErrConfig, sym, b.DateString())
		}
		if err := b.Check(); err != nil {
			return fmt.Errorf("%w: %w", ErrConfig, err)
		}
		se.at[k] = i
		se.rules = append(se.rules, rules.Bar{Date: b.Date, High: b.High, Low: b.Low, Close: b.Close})
	}
	s.series[sym] = se
	return nil
}

// barOn returns sym's bar on date d.
func (s *sim) barOn(sym string, d int) (prices.Bar, int, bool) {
	se := s.series[sym]
	i, ok := se.at[d]
	if !ok {
		return prices.Bar{}, 0, false
	}
	return se.bars[i], i, true
}

// lastClose is sym's latest close on or before date d.
func (s *sim) lastClose(sym string, d int) money.Price {
	se := s.series[sym]
	i, _ := slices.BinarySearchFunc(se.bars, d, func(b prices.Bar, k int) int { return dayKey(b.Date) - k })
	if i < len(se.bars) && dayKey(se.bars[i].Date) == d {
		return se.bars[i].Close
	}
	return se.bars[i-1].Close // the caller only asks for held stocks, which have an earlier bar
}

func (s *sim) day(d int) error {
	if s.res.Days == 0 {
		s.res.First = s.anyBar(d).Date
	}
	s.res.Days++
	s.res.Last = s.anyBar(d).Date
	s.payDividends(d)
	if err := s.work(d); err != nil {
		return err
	}
	s.value(d)
	return s.decide(d)
}

// anyBar is the first stock's bar on date d, for its date.
func (s *sim) anyBar(d int) prices.Bar {
	for _, sym := range s.symbols {
		if b, _, ok := s.barOn(sym, d); ok {
			return b
		}
	}
	return prices.Bar{}
}

// work fills the pending orders against date d's bars: sells at the open,
// then resting stops, then buys.
func (s *sim) work(d int) error {
	var keep []order
	for _, o := range s.pending {
		if o.kind != fill.SellAtOpen {
			continue
		}
		b, _, ok := s.barOn(o.symbol, d)
		if !ok {
			keep = append(keep, o) // the sell waits for the stock's next bar
			continue
		}
		if err := s.apply(o, b); err != nil {
			return err
		}
	}
	for _, sym := range s.symbols {
		p, ok := s.held[sym]
		if !ok || p.stop == nil || coins.IsSymbol(sym) {
			// A coin has no resting stop: its stop rules are checked at
			// each close, and a stop sell goes at the next open.
			continue
		}
		b, _, ok := s.barOn(sym, d)
		if !ok {
			continue
		}
		o := order{symbol: sym, kind: fill.SellStop, qty: p.qty, limit: *p.stop, stop: true, why: "its resting stop"}
		if err := s.apply(o, b); err != nil {
			return err
		}
	}
	for _, o := range s.pending {
		if o.kind != fill.BuyLimit {
			continue
		}
		b, _, ok := s.barOn(o.symbol, d)
		if !ok {
			s.res.Unfilled++ // a day order for a day the stock did not trade
			continue
		}
		if err := s.apply(o, b); err != nil {
			return err
		}
	}
	s.pending = keep
	return nil
}

// apply works one order against a bar and books the fill.
func (s *sim) apply(o order, b prices.Bar) error {
	return s.applyAt(o, fill.Day{Open: b.Open, High: b.High, Low: b.Low}, b.Date, b.DateString())
}

// applyAt works one order against day's prices and books the fill as made
// at at; where names it in errors.
func (s *sim) applyAt(o order, day fill.Day, at time.Time, where string) error {
	p := s.held[o.symbol]
	if o.kind != fill.BuyLimit {
		if p == nil {
			return nil // already sold earlier today
		}
		if o.qty.Cmp(p.qty) > 0 {
			o.qty = p.qty
		}
	}
	f, ok, err := fill.Apply(fill.Order{Kind: o.kind, Quantity: o.qty, Price: o.limit}, day, s.policyFor(o.symbol))
	if err != nil {
		return fmt.Errorf("%s on %s: %w", o.symbol, where, err)
	}
	if !ok {
		if o.kind == fill.BuyLimit {
			s.res.Unfilled++
		}
		return nil
	}
	fee, feeWhy, err := s.fee(o.symbol, f.Value, at)
	if err != nil {
		return fmt.Errorf("%s on %s: %w", o.symbol, where, err)
	}
	t := Trade{Date: at, Symbol: o.symbol, Quantity: f.Quantity, Price: f.Price, Value: f.Value, Fee: fee,
		Why: o.why + "; " + f.Reason}
	if feeWhy != "" {
		t.Why += "; " + feeWhy
	}
	s.fills = append(s.fills, filled{at: at, value: f.Value})
	s.res.Fees = s.res.Fees.Add(fee)
	if o.kind == fill.BuyLimit {
		if f.Value.Add(fee).Cmp(s.cash) > 0 {
			// The fee's tier can rise between the order and its fill, as
			// old volume leaves the 30 days.
			s.res.BlockedCash++
			return nil
		}
		s.cash = s.cash.Sub(f.Value).Sub(fee)
		if p == nil {
			p = &position{opened: at}
			s.held[o.symbol] = p
		}
		p.qty = p.qty.Add(f.Quantity)
		p.basis = p.basis.Add(f.Value).Add(fee)
		t.Side = Bought
		s.res.Buys++
		s.res.BoughtValue = s.res.BoughtValue.Add(f.Value)
	} else {
		basis := p.basis
		if !f.Quantity.Equal(p.qty) {
			basis = money.FromDecimal(p.basis.Decimal().Mul(f.Quantity.Decimal()).DivRound(p.qty.Decimal(), divPlaces))
		}
		left, err := p.qty.Sub(f.Quantity)
		if err != nil {
			return err
		}
		s.cash = s.cash.Add(f.Value).Sub(fee)
		if left.IsZero() {
			delete(s.held, o.symbol)
		} else {
			p.qty = left
			p.basis = p.basis.Sub(basis)
		}
		t.Side = Sold
		s.lastSold[o.symbol] = at
		t.Profit = f.Value.Sub(fee).Sub(basis)
		s.res.Sells++
		if o.stop {
			s.res.StopSells++
		}
		if t.Profit.IsPositive() {
			s.res.Wins++
		}
		s.res.SoldValue = s.res.SoldValue.Add(f.Value)
	}
	s.res.Trades = append(s.res.Trades, t)
	return nil
}

// value books the day's value: cash plus each holding at its latest close.
func (s *sim) value(d int) {
	s.book(s.holdingsValue(d).Add(s.cash))
}

// book books one day's value v.
func (s *sim) book(v money.Money) {
	s.sumValue = s.sumValue.Add(v)
	if v.Cmp(s.peak) > 0 {
		s.peak = v
	}
	if dd := ratio(s.peak.Sub(v).Decimal(), s.peak.Decimal()); dd.Cmp(s.res.MaxDrawdown) > 0 {
		s.res.MaxDrawdown = dd
	}
	s.res.Final = v
}

func (s *sim) holdingsValue(d int) money.Money {
	var v money.Money
	for _, sym := range s.symbols {
		if p, ok := s.held[sym]; ok {
			v = v.Add(s.lastClose(sym, d).Mul(p.qty))
		}
	}
	return v
}

func (s *sim) holding(sym string) (*rules.Holding, error) {
	p, ok := s.held[sym]
	if !ok {
		return nil, nil
	}
	cost, err := p.cost()
	if err != nil {
		return nil, err
	}
	return &rules.Holding{Quantity: p.qty, Cost: cost, Opened: p.opened, Stop: p.stop}, nil
}

// decide runs the rules after date d's close and makes the next date's
// orders. The rules are combined by rules.Set.Combine, the same code the rule
// runner uses.
func (s *sim) decide(d int) error {
	inputs := make([]rules.Input, 0, len(s.symbols))
	for _, sym := range s.symbols {
		se := s.series[sym]
		end, _ := slices.BinarySearchFunc(se.bars, d+1, func(b prices.Bar, k int) int { return dayKey(b.Date) - k })
		end-- // the last bar on or before d
		h, err := s.holding(sym)
		if err != nil {
			return err
		}
		in := rules.Input{Symbol: sym, Bars: se.rules[:end+1], Holding: h, LastSold: s.lastSold[sym],
			Capital: s.cash.Add(s.holdingsValue(d))}
		if r := s.cfg.Research[sym]; r != nil && len(s.rules.Filters) > 0 && end >= 0 {
			in.Research = r.View(se.bars[end].Date)
		}
		inputs = append(inputs, in)
	}
	verdicts, err := s.rules.Combine(inputs, func(i int) bool {
		_, _, ok := s.barOn(s.symbols[i], d)
		return ok
	})
	if err != nil {
		return err
	}

	// Sells first, so they are worked before buys on the next date.
	var buys []rules.Verdict
	for _, v := range verdicts {
		sym := v.Symbol
		if v.Stop != nil {
			s.held[sym].stop = v.Stop
		}
		switch v.Action {
		case rules.ActionStopSell, rules.ActionSell:
			s.pending = append(s.pending, order{symbol: sym, kind: fill.SellAtOpen, qty: s.held[sym].qty,
				stop: v.Action == rules.ActionStopSell, why: v.Reason})
		case rules.ActionTrim:
			if s.rules.Blend != nil {
				size, err := s.rules.Blend.Order(inputs[slices.Index(s.symbols, sym)], s.lastClose(sym, d), s.policyFor(sym))
				if err != nil {
					return err
				}
				if !size.Quantity.IsZero() {
					s.pending = append(s.pending, order{symbol: sym, kind: fill.SellAtOpen, qty: size.Quantity,
						why: v.Reason + "; " + size.Reason})
				}
				continue
			}
			half, err := s.policyFor(sym).Round(s.held[sym].qty.Decimal().DivRound(decimal.NewFromInt(2), divPlaces))
			if err != nil {
				return err
			}
			if !half.IsZero() {
				s.pending = append(s.pending, order{symbol: sym, kind: fill.SellAtOpen, qty: half, why: v.Reason})
			}
		case rules.ActionEntry:
			buys = append(buys, v)
		}
	}
	return s.placeBuys(buys, inputs, func(sym string) money.Price {
		b, _, _ := s.barOn(sym, d)
		return b.Close
	}, s.anyBar(d).Date, fill.BuyLimit, nil)
}

// placeBuys sizes each buy and admits it if the cash and the holdings limit
// allow, in symbol order.
func (s *sim) placeBuys(buys []rules.Verdict, inputs []rules.Input, price func(string) money.Price, at time.Time,
	kind fill.Kind, sent []order) error {
	// Buys already made and not yet worked hold their cash too.
	promised := money.Money{}
	for _, o := range slices.Concat(s.pending, sent) {
		if o.kind == fill.BuyLimit {
			promised = promised.Add(o.limit.Mul(o.qty))
		}
	}
	count := len(s.held)
	for _, v := range buys {
		sym := v.Symbol
		if s.rules.Sizing == nil && s.rules.Blend == nil {
			s.res.NoSizing++
			continue
		}
		limit, err := roundFor(sym, price(sym).Decimal().Mul(decimal.NewFromInt(1).Add(s.margin)))
		if err != nil {
			return err
		}
		size, err := s.size(inputs[slices.Index(s.symbols, sym)], limit)
		if err != nil {
			return err
		}
		if size.Quantity.IsZero() {
			continue
		}
		_, held := s.held[sym]
		if !held && count+1 > s.maxHeld {
			s.res.BlockedHoldings++
			continue
		}
		cost := limit.Mul(size.Quantity)
		fee, _, err := s.fee(sym, cost, at)
		if err != nil {
			return err
		}
		cost = cost.Add(fee)
		if promised.Add(cost).Cmp(s.cash) > 0 {
			s.res.BlockedCash++
			continue
		}
		promised = promised.Add(cost)
		if !held {
			count++
		}
		s.pending = append(s.pending, order{symbol: sym, kind: kind, qty: size.Quantity, limit: limit,
			why: v.Reason + "; " + size.Reason})
	}
	return nil
}

// size gives a buy's share count at limit.
func (s *sim) size(in rules.Input, limit money.Price) (rules.Size, error) {
	if s.rules.Blend != nil {
		return s.rules.Blend.Order(in, limit, s.policyFor(in.Symbol))
	}
	stop, err := s.rules.InitialStop(in, limit)
	if err != nil {
		return rules.Size{}, err
	}
	return s.rules.Sizing.Size(rules.SizeInput{Symbol: in.Symbol, Price: limit, Stop: stop,
		Capital: s.res.Capital, Policy: s.policyFor(in.Symbol)})
}

// finish works out the figures.
func (s *sim) finish() {
	r := s.res
	r.HeldAtEnd = len(s.held)
	slices.SortStableFunc(r.Payments, func(a, b Payment) int { return a.Date.Compare(b.Date) })
	r.Return = ratio(r.Final.Sub(r.Capital).Decimal(), r.Capital.Decimal())
	r.WinRate = ratio(decimal.NewFromInt(int64(r.Wins)), decimal.NewFromInt(int64(r.Sells)))
	r.AverageValue = money.FromDecimal(ratio(s.sumValue.Decimal(), decimal.NewFromInt(int64(r.Days))))
	traded := r.BoughtValue.Add(r.SoldValue).Decimal().DivRound(decimal.NewFromInt(2), divPlaces)
	r.Turnover = ratio(traded, r.AverageValue.Decimal())
}

// roundFor rounds a limit price for sym: to a coin's own price increment,
// or to the cent for a stock.
func roundFor(sym string, d decimal.Decimal) (money.Price, error) {
	if coins.IsSymbol(sym) {
		return coins.RoundPrice(sym, d)
	}
	return money.RoundPrice(d)
}
