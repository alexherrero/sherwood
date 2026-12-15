package coins

import (
	"fmt"

	"github.com/shopspring/decimal"

	"github.com/alexherrero/sherwood/internal/money"
)

// FeeModel says how a crypto trade is charged.
type FeeModel string

// The fee models a strategy file may name (crypto_fees). The default is
// ExchangeStandard: sherwood sends through the broker's API, whose orders are
// charged the standard rate.
const (
	// ExchangeStandard is exchange routing at the standard (taker) rate of
	// the volume tier.
	ExchangeStandard FeeModel = "exchange_standard"
	// ExchangeReduced is exchange routing at the reduced (maker) rate of the
	// volume tier, for a limit order that rests before it fills.
	ExchangeReduced FeeModel = "exchange_reduced"
	// MarketMaker is market-maker routing, the broker app's default: no
	// commission; the cost is the spread, charged here as a fee.
	MarketMaker FeeModel = "market_maker"
)

// FeeModels lists the models in the order a refusal names them.
func FeeModels() []FeeModel { return []FeeModel{ExchangeStandard, ExchangeReduced, MarketMaker} }

// DefaultFeeModel is the model a strategy that names none is charged by.
const DefaultFeeModel = ExchangeStandard

// Tier is one exchange-routing volume tier: from From dollars of trailing
// 30-day exchange-routed volume up to the next tier's From.
type Tier struct {
	From money.Money
	// Standard and Reduced are the fees as a share of the trade's value.
	Standard, Reduced decimal.Decimal
	// Label names the tier as the schedule does, such as "$0-10K".
	Label string
}

// The broker's crypto fee schedule: Robinhood's public crypto fee schedule,
// looked up 13 December 2026 (robinhood.com, "Robinhood Crypto fee
// schedule"). Exchange routing is charged by the account's trailing 30-day
// exchange-routed volume; the standard fee is the taker rate and the reduced
// fee the maker rate of a resting limit order, and orders sent through the
// API are charged the standard rate until reduced and standard are fully
// rolled out there. Market-maker routing, the app's default, charges no
// commission: the cost is the spread, about 0.95% a side (the broker's own
// example is a 0.96% buy spread). Sherwood works the tier out from the
// strategy's own trailing 30-day volume, since the account's other crypto
// trades are not its to count.
var tiers = []Tier{
	tier("0", "0.0095", "0.0050", "$0-10K"),
	tier("10000", "0.0075", "0.0035", "$10K-50K"),
	tier("50000", "0.0025", "0.00125", "$50K-250K"),
	tier("250000", "0.0015", "0.00075", "$250K-500K"),
	tier("500000", "0.00125", "0.0006", "$500K-1M"),
	tier("1000000", "0.0010", "0.0004", "$1M-5M"),
	tier("5000000", "0.0004", "0.0002", "$5M-10M"),
	tier("10000000", "0.0003", "0.0001", "$10M-25M"),
	tier("25000000", "0.0003", "0", "$25M+"),
}

// marketMakerSpread is the market-maker spread charged a side.
var marketMakerSpread = decimal.RequireFromString("0.0095")

func tier(from, standard, reduced, label string) Tier {
	return Tier{From: money.MustParseMoney(from), Standard: decimal.RequireFromString(standard),
		Reduced: decimal.RequireFromString(reduced), Label: label}
}

// Tiers returns the exchange-routing tiers, lowest first.
func Tiers() []Tier { return append([]Tier(nil), tiers...) }

// TierFor is the exchange-routing tier for a trailing 30-day volume.
func TierFor(volume money.Money) Tier {
	t := tiers[0]
	for _, c := range tiers {
		if volume.Cmp(c.From) >= 0 {
			t = c
		}
	}
	return t
}

// Fee is what one crypto trade of value costs under model, for a strategy
// whose trailing 30-day volume before the trade is volume. The fee is
// rounded to the cent, halves away from zero; why says how it was worked
// out, for the fill's reason.
func Fee(model FeeModel, value, volume money.Money) (fee money.Money, why string, err error) {
	var rate decimal.Decimal
	switch model {
	case ExchangeStandard, "":
		t := TierFor(volume)
		rate, why = t.Standard, fmt.Sprintf("exchange fee %s (standard rate, tier %s by 30-day volume $%s)",
			pct(t.Standard), t.Label, volume.RoundCents())
	case ExchangeReduced:
		t := TierFor(volume)
		rate, why = t.Reduced, fmt.Sprintf("exchange fee %s (reduced rate, tier %s by 30-day volume $%s)",
			pct(t.Reduced), t.Label, volume.RoundCents())
	case MarketMaker:
		rate, why = marketMakerSpread, fmt.Sprintf("market-maker spread %s", pct(marketMakerSpread))
	default:
		return money.Money{}, "", fmt.Errorf("coins: unknown fee model %q", model)
	}
	fee = money.FromDecimal(value.Abs().Decimal().Mul(rate)).RoundCents()
	return fee, fmt.Sprintf("%s: $%s", why, fee), nil
}

// pct writes a rate as a percentage: 0.0095 is 0.95%.
func pct(r decimal.Decimal) string { return r.Mul(decimal.NewFromInt(100)).String() + "%" }
