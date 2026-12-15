// Package coins is sherwood's list of the coins a strategy may trade, and
// the broker's crypto fee schedule.
//
// A coin is written in a strategy file as CRYPTO:<code>, such as CRYPTO:BTC,
// and keeps that symbol everywhere: in the database, the orders, the app and
// the logs. It is priced in US dollars. Only the coins listed here may be
// traded; a strategy file that names another is refused at start.
//
// Each coin is on the list only if both free price sources price it around
// the clock (Tiingo's crypto prices, Twelve Data's crypto quotes), and only
// if its price increment at the broker is a whole cent, because a
// money.Price is whole cents.
package coins

import (
	"fmt"
	"slices"
	"strings"

	"github.com/shopspring/decimal"

	"github.com/alexherrero/sherwood/internal/money"
)

// Prefix starts every coin's symbol.
const Prefix = "CRYPTO:"

// Coin is one coin on the allowed list.
type Coin struct {
	// Code is the coin's code, such as BTC. Its symbol is Prefix+Code.
	Code string
	// Name is the coin's name, such as Bitcoin.
	Name string
	// PriceIncrement is the step a USD price moves in at the broker. Every
	// price sherwood sends is a multiple of it.
	PriceIncrement money.Price
	// QuantityPlaces is how many decimal places a quantity may have: the
	// coin's quantity increment is 10^-QuantityPlaces. It is never finer
	// than the broker's own increment, so every quantity sherwood sends is a
	// multiple of the broker's; the broker helper checks that again against
	// the broker's currency pair before it sends.
	QuantityPlaces int32
	// TiingoTicker is the coin's USD pair at Tiingo, such as btcusd.
	TiingoTicker string
	// TwelveDataSymbol is the coin's USD pair at Twelve Data, such as
	// BTC/USD.
	TwelveDataSymbol string
}

// Symbol is the coin's symbol, such as CRYPTO:BTC.
func (c Coin) Symbol() string { return Prefix + c.Code }

// Policy is the quantity policy for the coin: its increment.
func (c Coin) Policy() money.QuantityPolicy { return money.IncrementPolicy(c.QuantityPlaces) }

// Increment is the coin's quantity increment, such as 0.00000001.
func (c Coin) Increment() money.Quantity {
	return money.MustParseQuantity(decimal.New(1, -c.QuantityPlaces).StringFixed(c.QuantityPlaces))
}

// RoundPrice rounds a computed price to the coin's price increment, halves
// away from zero.
func (c Coin) RoundPrice(d decimal.Decimal) (money.Price, error) {
	step := c.PriceIncrement.Decimal()
	if !step.IsPositive() {
		return money.Price{}, fmt.Errorf("coins: %s has no price increment", c.Code)
	}
	return money.RoundPrice(d.Div(step).Round(0).Mul(step))
}

// The allowed list. Read 13 and 14 December 2026:
//
//   - Increments: the broker's crypto currency pairs (the nummus
//     currency_pairs record the pinned robin-stocks 3.4.0 reads, fields
//     min_order_price_increment and min_order_quantity_increment). BTC-USD's
//     price increment is 0.01 and its quantity increment 0.00000001 in the
//     public examples of that record (github.com/mstrum/robinhood-python,
//     and robin-stocks issues #220 and #262). No public example gives
//     ETH-USD's; 0.000001 is taken as a step no finer than the broker's,
//     and the helper refuses to send an order off the broker's own
//     increments, so a wrong guess here refuses an order rather than
//     sending one the broker would round.
//   - Prices: Tiingo's crypto prices endpoint (tickers btcusd, ethusd) and
//     Twelve Data's crypto quotes (BTC/USD, ETH/USD) both cover these two
//     around the clock on their free plans
//     (https://www.tiingo.com/documentation/crypto,
//     https://twelvedata.com/pricing). Twelve Data's free plan names
//     "major crypto pairs" without listing them; BTC and ETH are the two
//     sherwood takes as covered, and no other coin is listed until both
//     sources are checked for it.
var list = []Coin{
	{Code: "BTC", Name: "Bitcoin", PriceIncrement: money.MustParsePrice("0.01"), QuantityPlaces: 8,
		TiingoTicker: "btcusd", TwelveDataSymbol: "BTC/USD"},
	{Code: "ETH", Name: "Ether", PriceIncrement: money.MustParsePrice("0.01"), QuantityPlaces: 6,
		TiingoTicker: "ethusd", TwelveDataSymbol: "ETH/USD"},
}

// All returns the allowed coins, in a fixed order.
func All() []Coin { return slices.Clone(list) }

// Symbols returns the allowed coins' symbols, in the same order.
func Symbols() []string {
	out := make([]string, len(list))
	for i, c := range list {
		out[i] = c.Symbol()
	}
	return out
}

// IsSymbol reports whether sym is written as a coin, CRYPTO:<code>, whether
// or not the coin is on the allowed list.
func IsSymbol(sym string) bool { return strings.HasPrefix(sym, Prefix) }

// Of returns the allowed coin whose symbol is sym.
func Of(sym string) (Coin, bool) {
	for _, c := range list {
		if c.Symbol() == sym {
			return c, true
		}
	}
	return Coin{}, false
}

// Policy is the quantity policy for sym: the coin's increment for a coin on
// the list, or the strategy file's share policy for anything else.
func Policy(sym string, fractional bool) money.QuantityPolicy {
	if c, ok := Of(sym); ok {
		return c.Policy()
	}
	return money.PolicyFor(fractional)
}

// RoundPrice rounds a computed price for sym: to the coin's increment for a
// coin, to the cent for anything else.
func RoundPrice(sym string, d decimal.Decimal) (money.Price, error) {
	if c, ok := Of(sym); ok {
		return c.RoundPrice(d)
	}
	return money.RoundPrice(d)
}
