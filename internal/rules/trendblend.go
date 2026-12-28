package rules

import (
	"errors"
	"fmt"
	"math/big"

	"github.com/shopspring/decimal"

	"github.com/alexherrero/sherwood/internal/config"
	"github.com/alexherrero/sherwood/internal/money"
)

// blendDays are the lengths, in trading days, of trend_blend's checks. They
// are fixed, not settings: the rule's point is that no one length is picked.
var blendDays = [...]int{10, 20, 40, 60, 90, 120, 180, 250}

const (
	// blendNeed is the days of prices trend_blend needs: today's and the
	// longest check's.
	blendNeed = 251
	// swingDays is how many daily changes its swings are measured over.
	swingDays = 30
	// tradingYear is the trading days in a year, which turns daily swings into
	// yearly ones.
	tradingYear = 252
	// sharePlaces is how many decimal places a share of the capital keeps.
	sharePlaces = 12
)

// blendOut is the part of MaxShare below which trend_blend holds nothing.
var blendOut = decimal.New(2, -2)

// TrendBlend holds more of one stock or fund the more of its trends point up,
// and less when its price swings widely. Each day it asks three yes-or-no
// questions of the closes at each of eight lengths, from 10 to 250 trading
// days: is the close above the one that many days ago, above the average of
// that many closes, and in the top half of the range of closes since that day? The share answered
// yes, times Volatility over the stock's own yearly swings (never more than
// 1), times MaxShare, is the share of the strategy's capital to hold.
//
// It is a level, not an event. It orders only the difference between the
// target and what is held, and only once that passes Step, so an order that
// did not fill is made again the next day. A holding that has left the
// strategy's list is sold.
type TrendBlend struct {
	Volatility decimal.Decimal
	MaxShare   decimal.Decimal
	Step       decimal.Decimal
}

var trendBlendSettings = []Setting{
	{Name: "max_share", Type: Fraction, Doc: "the largest share of the strategy's capital to hold, when every trend points up and prices are calm"},
	{Name: "volatility", Type: Fraction, Doc: "the yearly price swings above which it holds less, such as 0.40"},
	{Name: "step", Type: Fraction, Doc: "how far the holding may sit from its target, as a share of the strategy's capital, before it trades; less than max_share"},
}

func newTrendBlend(v *values) Rule {
	r := TrendBlend{Volatility: v.fraction["volatility"], MaxShare: v.fraction["max_share"], Step: v.fraction["step"]}
	if r.MaxShare.IsPositive() && r.Step.Cmp(r.MaxShare) >= 0 {
		v.addf("step is %s, but it must be less than max_share (%s), or the rule never buys", r.Step, r.MaxShare)
	}
	return r
}

// Type returns "trend_blend".
func (TrendBlend) Type() string { return config.RuleTrendBlend }

// Kind returns KindSignal.
func (TrendBlend) Kind() Kind { return KindSignal }

// blendTarget is what the closes ask for.
type blendTarget struct {
	// up is how many of the checks said yes.
	up int
	// swings is the stock's yearly volatility.
	swings decimal.Decimal
	// share is the share of the strategy's capital to hold.
	share decimal.Decimal
}

// target works out the share of the capital to hold. The caller has checked
// there are enough bars and that none of their closes is zero.
func (r TrendBlend) target(bars []Bar) blendTarget {
	n := len(bars) - 1
	last := bars[n].Close.Decimal()
	two := decimal.NewFromInt(2)
	var t blendTarget
	sum, low, high := last, last, last
	next := 0
	for back := 1; back <= blendDays[len(blendDays)-1]; back++ {
		c := bars[n-back].Close.Decimal()
		low, high = decimal.Min(low, c), decimal.Max(high, c)
		if back == blendDays[next] {
			days := decimal.NewFromInt(int64(back))
			if last.Cmp(c) > 0 {
				t.up++
			}
			// sum holds today's close and the back-1 before it.
			if last.Mul(days).Cmp(sum) > 0 {
				t.up++
			}
			if last.Mul(two).Cmp(low.Add(high)) > 0 {
				t.up++
			}
			next++
		}
		sum = sum.Add(c)
	}
	squares := decimal.Zero
	for i := n - swingDays + 1; i <= n; i++ {
		prev := bars[i-1].Close.Decimal()
		change := bars[i].Close.Decimal().Sub(prev).DivRound(prev, sharePlaces)
		squares = squares.Add(change.Mul(change))
	}
	t.swings = sqrt(squares.Mul(decimal.NewFromInt(tradingYear)).DivRound(decimal.NewFromInt(swingDays), 2*sharePlaces))
	part := decimal.NewFromInt(int64(t.up)).DivRound(decimal.NewFromInt(int64(3*len(blendDays))), sharePlaces)
	if t.swings.Cmp(r.Volatility) > 0 {
		part = part.Mul(r.Volatility).DivRound(t.swings, sharePlaces)
	}
	if part.Cmp(blendOut) >= 0 {
		t.share = part.Mul(r.MaxShare)
	}
	return t
}

// sqrt is the square root of d, which is not negative, rounded down to
// sharePlaces decimal places.
func sqrt(d decimal.Decimal) decimal.Decimal {
	return decimal.NewFromBigInt(new(big.Int).Sqrt(d.Shift(2*sharePlaces).BigInt()), -sharePlaces)
}

// about writes a share as a percentage to one decimal place, for a reason.
func about(d decimal.Decimal) string { return percent(d.Round(3)) }

// Decide buys, adds, trims or sells when the holding sits more than Step from
// its target, and sells a holding whose target is nothing.
func (r TrendBlend) Decide(in Input) (Decision, error) {
	if err := checkBars(in); err != nil {
		return Decision{}, err
	}
	switch {
	case in.Unlisted && in.Holding != nil:
		return Decision{Symbol: in.Symbol, Outcome: Sell, Reason: "no longer on the strategy's list"}, nil
	case in.Unlisted:
		return noChange(in, "not on the strategy's list"), nil
	}
	if len(in.Bars) < blendNeed {
		return tooFew(in, blendNeed), nil
	}
	for _, b := range in.Bars[len(in.Bars)-blendNeed:] {
		if b.Close.IsZero() {
			return noChange(in, "has a zero close, so its trends cannot be measured"), nil
		}
	}
	t := r.target(in.Bars)
	of := fmt.Sprintf("%d of its %d trend checks point up and its price swings are %s a year, so it aims to hold %s of the strategy's money",
		t.up, 3*len(blendDays), about(t.swings), about(t.share))
	if in.Holding != nil && t.share.IsZero() {
		// Selling everything needs no book value.
		return Decision{Symbol: in.Symbol, Outcome: Sell, Reason: of}, nil
	}
	if !in.Capital.IsPositive() {
		return noChange(in, "the strategy's book has no value to size against"), nil
	}
	held := in.value().Decimal().DivRound(in.Capital.Decimal(), sharePlaces)
	gap := t.share.Sub(held)
	switch {
	case gap.Cmp(r.Step) > 0:
		return Decision{Symbol: in.Symbol, Outcome: entry(in), Reason: of + " and holds " + about(held)}, nil
	case gap.Neg().Cmp(r.Step) > 0:
		return Decision{Symbol: in.Symbol, Outcome: Trim, Reason: of + " and holds " + about(held)}, nil
	}
	return noChange(in, fmt.Sprintf("%s and holds %s, within the %s it leaves alone", of, about(held), percent(r.Step))), nil
}

// errNoOrder is returned by TrendBlend.Order for an input Decide would not
// buy, add to or trim.
var errNoOrder = errors.New("rules: trend_blend has no order for this stock")

// Order gives the shares that take the holding to its target: those to buy at
// price for a buy or an add, or those to sell for a trim, whose price is the
// last close. The input must be the one Decide saw.
func (r TrendBlend) Order(in Input, price money.Price, policy money.QuantityPolicy) (Size, error) {
	d, err := r.Decide(in)
	if err != nil {
		return Size{}, err
	}
	if d.Outcome != Buy && d.Outcome != Add && d.Outcome != Trim {
		return Size{}, errNoOrder
	}
	if price.IsZero() {
		return Size{}, ErrNoPrice
	}
	gap := money.FromDecimal(in.Capital.Decimal().Mul(r.target(in.Bars).share)).Sub(in.value())
	verb := "buys"
	if d.Outcome == Trim {
		gap, verb = gap.Neg(), "sells"
	}
	gap = gap.RoundCents()
	q, err := policy.SharesFor(gap, price)
	if err != nil {
		return Size{}, err
	}
	return Size{Quantity: q, Reason: fmt.Sprintf("closing the gap of %s at %s a share %s %s", gap, price, verb, shares(q))}, nil
}

// value is the holding's worth at the last close, or nothing.
func (in Input) value() money.Money {
	if in.Holding == nil || len(in.Bars) == 0 {
		return money.Money{}
	}
	return in.Bars[len(in.Bars)-1].Close.Mul(in.Holding.Quantity)
}
