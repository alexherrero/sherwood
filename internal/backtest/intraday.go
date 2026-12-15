package backtest

import (
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/shopspring/decimal"

	"github.com/alexherrero/sherwood/internal/clock"
	"github.com/alexherrero/sherwood/internal/config"
	"github.com/alexherrero/sherwood/internal/fill"
	"github.com/alexherrero/sherwood/internal/money"
	"github.com/alexherrero/sherwood/internal/prices"
	"github.com/alexherrero/sherwood/internal/rules"
)

// A strategy whose stocks are all coins with intraday bars is replayed at its
// runs: times, as the scheduled runs trade it, instead of on daily closes.
// Its days are every calendar day with days: every_day, or the exchange's
// trading days. At each run, in this order:
//
//  1. The run's price for each coin is the close of the latest intraday bar
//     that started before the run and within the 24 hours before it: the
//     price a run would have checked.
//  2. The orders sent at the previous run are worked against this run's
//     price, by the paper broker's run rules (fill.At): a limit buy fills at
//     the run price at or below its limit, a limit sell at or above its
//     limit. What does not fill expires.
//  3. The orders made at the previous run are sent; a buy is taken as
//     approved.
//  4. The rules run on the daily bars before the run's date (each coin's
//     daily bars are its intraday bars by UTC day) with the run's price as
//     the latest point, and with the run's time, which overnight_hold reads.
//     A buy or add becomes a limit buy the buy limit margin above the run
//     price, a trim or exit a limit sell the same margin below it; both go
//     out at the next run. A stop rule's sell is a limit sell sent at this
//     same run, as a coin has no resting stop.
//
// Each date's value is taken at its last run. Fees are charged as in the
// daily replay.

// isIntraday reports whether def is replayed at its runs: every one of its
// stocks has intraday bars. Some with and some without is refused.
func isIntraday(cfg Config, def config.StrategyDef) (bool, error) {
	with, without := 0, 0
	for _, sym := range def.Stocks {
		if len(cfg.Intraday[sym]) > 0 {
			with++
		} else {
			without++
		}
	}
	switch {
	case with == 0:
		return false, nil
	case without > 0:
		return false, fmt.Errorf("%w: some of the strategy's coins have intraday bars and some daily bars; give them all one kind", ErrConfig)
	case len(def.Runs) == 0:
		return false, fmt.Errorf("%w: intraday bars are replayed at the strategy's runs, and it sets none", ErrConfig)
	}
	return true, nil
}

// dailyFromIntraday makes a coin's daily bars from its intraday bars, one a
// UTC day: the first open, the highest high, the lowest low, the last close.
func dailyFromIntraday(sym string, bars []prices.IntradayBar) ([]prices.Bar, error) {
	var out []prices.Bar
	var day string
	var o, h, l, c decimal.Decimal
	flush := func() error {
		if day == "" {
			return nil
		}
		date, err := time.ParseInLocation(clock.DateLayout, day, clock.Eastern)
		if err != nil {
			return err
		}
		b := prices.Bar{Symbol: sym, Date: date}
		for _, x := range []struct {
			dst *money.Price
			v   decimal.Decimal
		}{{&b.Open, o}, {&b.High, h}, {&b.Low, l}, {&b.Close, c}} {
			if *x.dst, err = money.RoundPrice(x.v); err != nil {
				return err
			}
		}
		if err := b.Check(); err != nil {
			return fmt.Errorf("%w: %s's bars for the UTC day %s: %w", ErrConfig, sym, day, err)
		}
		out = append(out, b)
		return nil
	}
	for _, b := range bars {
		d := b.At.UTC().Format(clock.DateLayout)
		if d != day {
			if err := flush(); err != nil {
				return nil, err
			}
			day, o, h, l = d, b.Open, b.High, b.Low
		}
		h, l, c = decimal.Max(h, b.High), decimal.Min(l, b.Low), b.Close
	}
	if err := flush(); err != nil {
		return nil, err
	}
	return out, nil
}

// runIntraday replays def at its runs; see above.
func runIntraday(cfg Config, def config.StrategyDef) (*Result, error) {
	s, err := newSim(cfg, def)
	if err != nil {
		return nil, err
	}
	intra := map[string][]prices.IntradayBar{}
	var first, last time.Time
	for _, sym := range s.symbols {
		bars := cfg.Intraday[sym]
		for i, b := range bars {
			if b.Symbol != sym {
				return nil, fmt.Errorf("%w: a bar for %s is filed under %s", ErrConfig, b.Symbol, sym)
			}
			if i > 0 && !b.At.After(bars[i-1].At) {
				return nil, fmt.Errorf("%w: %s's intraday bars are not in time order at %s", ErrConfig, sym, b.At.UTC().Format(time.RFC3339))
			}
		}
		intra[sym] = bars
		daily, err := dailyFromIntraday(sym, bars)
		if err != nil {
			return nil, err
		}
		if err := s.addSeries(sym, daily); err != nil {
			return nil, err
		}
		if first.IsZero() || bars[0].At.Before(first) {
			first = bars[0].At
		}
		if b := bars[len(bars)-1].At; b.After(last) {
			last = b
		}
	}

	hours := clock.MustHours(def.Market())
	cal := clock.NYSE()
	times := slices.Clone(def.Runs)
	slices.Sort(times)
	from, to := clock.DateOf(first), clock.DateOf(last)
	if !cfg.From.IsZero() && clock.DateOf(cfg.From).After(from) {
		from = clock.DateOf(cfg.From)
	}
	if !cfg.To.IsZero() && clock.DateOf(cfg.To).Before(to) {
		to = clock.DateOf(cfg.To)
	}
	r := &runs{sim: s, intra: intra}
	for d := from; !d.After(to); d = d.AddDate(0, 0, 1) {
		if def.Days != config.DaysEveryDay {
			open, err := cal.IsTradingDay(d)
			switch {
			case errors.Is(err, clock.ErrNotCovered):
				return nil, fmt.Errorf("%w: %s is outside the exchange calendar", ErrConfig, d.Format(clock.DateLayout))
			case err != nil:
				return nil, err
			case !open:
				continue
			}
		}
		var px map[string]money.Price
		for _, t := range times {
			run := hours.RunTime(d, t)
			p := r.prices(run)
			if len(p) == 0 {
				continue
			}
			if err := r.run(run, d, p); err != nil {
				return nil, err
			}
			px = p
		}
		if px == nil {
			continue
		}
		if s.res.Days == 0 {
			s.res.First = d
		}
		s.res.Days++
		s.res.Last = d
		s.valueWith(dayKey(d), px)
	}
	if s.res.Runs == 0 {
		return nil, fmt.Errorf("%w: no runs in the range have a price", ErrConfig)
	}
	s.res.Unfilled += r.unfilledBuys(r.sent) + r.unfilledBuys(s.pending)
	s.finish()
	return s.res, nil
}

// runs is the state of a replay at run times.
type runs struct {
	*sim
	intra map[string][]prices.IntradayBar
	// sent are the orders sent at the previous run, worked at this one.
	sent []order
}

// prices is each coin's price at the run at at, for the coins that have one.
func (r *runs) prices(at time.Time) map[string]money.Price {
	out := map[string]money.Price{}
	for sym, bars := range r.intra {
		i, _ := slices.BinarySearchFunc(bars, at, func(b prices.IntradayBar, t time.Time) int { return b.At.Compare(t) })
		if i == 0 {
			continue // no bar started before the run
		}
		b := bars[i-1]
		if at.Sub(b.At) > 24*time.Hour {
			continue
		}
		p, err := money.RoundPrice(b.Close)
		if err != nil || p.IsZero() {
			continue
		}
		out[sym] = p
	}
	return out
}

// run is one run at at, on the run's date d.
func (r *runs) run(at, d time.Time, px map[string]money.Price) error {
	s := r.sim
	s.res.Runs++
	where := at.In(clock.Eastern).Format("2006-01-02 15:04") + " ET"

	// The orders sent at the previous run fill against this run's price,
	// or expire.
	for _, o := range r.sent {
		p, ok := px[o.symbol]
		if !ok {
			if o.kind == fill.BuyLimit {
				s.res.Unfilled++
			}
			continue
		}
		before := len(s.res.Trades)
		if err := s.applyAt(o, fill.At(p), at, where); err != nil {
			return err
		}
		if o.kind == fill.BuyLimit && len(s.res.Trades) == before {
			s.res.Unfilled++
		}
	}
	// The orders made at the previous run go out now.
	r.sent, s.pending = s.pending, nil

	inputs := make([]rules.Input, 0, len(s.symbols))
	key := dayKey(d)
	for _, sym := range s.symbols {
		se := s.series[sym]
		end, _ := slices.BinarySearchFunc(se.bars, key, func(b prices.Bar, k int) int { return dayKey(b.Date) - k })
		bars := slices.Clone(se.rules[:end]) // the days before the run's date
		if p, ok := px[sym]; ok {
			bars = append(bars, rules.Bar{Date: d, High: p, Low: p, Close: p})
		}
		h, err := s.holding(sym)
		if err != nil {
			return err
		}
		inputs = append(inputs, rules.Input{Symbol: sym, Bars: bars, Holding: h, At: at})
	}
	verdicts, err := s.rules.Combine(inputs, func(i int) bool {
		_, ok := px[s.symbols[i]]
		return ok
	})
	if err != nil {
		return err
	}
	var buys []rules.Verdict
	for _, v := range verdicts {
		sym := v.Symbol
		pos := s.held[sym]
		if v.Stop != nil && pos != nil {
			pos.stop = v.Stop
		}
		switch v.Action {
		case rules.ActionStopSell, rules.ActionSell, rules.ActionTrim:
			if pos == nil {
				continue
			}
			qty := pos.qty
			if v.Action == rules.ActionTrim {
				if qty, err = s.policyFor(sym).Round(qty.Decimal().DivRound(decimal.NewFromInt(2), divPlaces)); err != nil {
					return err
				}
				if qty.IsZero() {
					continue
				}
			}
			limit, err := roundFor(sym, px[sym].Decimal().Mul(decimal.NewFromInt(1).Sub(s.margin)))
			if err != nil {
				return err
			}
			o := order{symbol: sym, kind: fill.SellLimit, qty: qty, limit: limit,
				stop: v.Action == rules.ActionStopSell, why: v.Reason}
			if o.stop {
				// No resting stop: the protective sell goes at this run.
				r.sent = append(r.sent, o)
			} else {
				s.pending = append(s.pending, o)
			}
		case rules.ActionEntry:
			buys = append(buys, v)
		}
	}
	return s.placeBuys(buys, inputs, func(sym string) money.Price { return px[sym] }, at, fill.BuyLimit, r.sent)
}

// unfilledBuys counts the buys among os.
func (r *runs) unfilledBuys(os []order) int {
	n := 0
	for _, o := range os {
		if o.kind == fill.BuyLimit {
			n++
		}
	}
	return n
}

// valueWith books date d's value: cash plus each holding at px, or at its
// latest daily close for a coin without a price.
func (s *sim) valueWith(d int, px map[string]money.Price) {
	v := s.cash
	for _, sym := range s.symbols {
		p, ok := s.held[sym]
		if !ok {
			continue
		}
		price, ok := px[sym]
		if !ok {
			price = s.lastClose(sym, d)
		}
		v = v.Add(price.Mul(p.qty))
	}
	s.book(v)
}
