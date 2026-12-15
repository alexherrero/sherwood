package coins

import (
	"strings"
	"testing"

	"github.com/shopspring/decimal"

	"github.com/alexherrero/sherwood/internal/money"
)

func TestAllowedList(t *testing.T) {
	syms := Symbols()
	if len(syms) == 0 || syms[0] != "CRYPTO:BTC" {
		t.Fatalf("Symbols = %v, want CRYPTO:BTC first", syms)
	}
	for _, c := range All() {
		if !IsSymbol(c.Symbol()) || len(c.Symbol()) > 10 {
			t.Errorf("%s: symbol %q is not a stored coin symbol", c.Code, c.Symbol())
		}
		// Every price on the list is whole cents, the money.Price rule.
		if !c.PriceIncrement.Equal(money.MustParsePrice("0.01")) {
			t.Errorf("%s: price increment %s; a coin on the list must trade in cents", c.Code, c.PriceIncrement)
		}
		if c.QuantityPlaces < 0 || c.QuantityPlaces > money.MaxPlaces {
			t.Errorf("%s: %d quantity places", c.Code, c.QuantityPlaces)
		}
		if c.TiingoTicker == "" || !strings.Contains(c.TwelveDataSymbol, "/USD") {
			t.Errorf("%s: no source names", c.Code)
		}
	}
	if _, ok := Of("CRYPTO:DOGE"); ok {
		t.Error("a coin off the list was found")
	}
	if !IsSymbol("CRYPTO:DOGE") || IsSymbol("BTC") {
		t.Error("IsSymbol reads the prefix wrong")
	}
}

// A coin's quantities are fractional to its increment and exact.
func TestCoinQuantities(t *testing.T) {
	btc, _ := Of("CRYPTO:BTC")
	p := btc.Policy()
	if n, err := p.Places(); err != nil || n != 8 {
		t.Fatalf("BTC places = %d, %v", n, err)
	}
	if err := p.Check(money.MustParseQuantity("0.00012345")); err != nil {
		t.Errorf("eight places refused: %v", err)
	}
	q, err := p.SharesFor(money.MustParseMoney("100"), money.MustParsePrice("97123.45"))
	if err != nil || q.String() != "0.00102961" {
		t.Errorf("$100 of BTC at 97123.45 = %v, %v; want 0.00102961", q, err)
	}
	if btc.Increment().String() != "0.00000001" {
		t.Errorf("increment = %s", btc.Increment())
	}
	eth, _ := Of("CRYPTO:ETH")
	if err := eth.Policy().Check(money.MustParseQuantity("0.0000001")); err == nil {
		t.Error("ETH took a quantity finer than its increment")
	}
	if Policy("AAPL", false) != money.WholeShares || Policy("CRYPTO:BTC", false) != p {
		t.Error("Policy picks the wrong policy")
	}
	got, err := RoundPrice("CRYPTO:BTC", decimal.RequireFromString("97123.455"))
	if err != nil || got.String() != "97123.46" {
		t.Errorf("RoundPrice = %v, %v", got, err)
	}
}

// The tier comes from the trailing volume, and a tier change changes the fee.
func TestFees(t *testing.T) {
	value := money.MustParseMoney("1000")
	cases := []struct {
		model  FeeModel
		volume string
		fee    string
		tier   string
	}{
		{ExchangeStandard, "0", "9.50", "$0-10K"},
		{ExchangeStandard, "9999.99", "9.50", "$0-10K"},
		{ExchangeStandard, "10000", "7.50", "$10K-50K"},
		{ExchangeStandard, "60000", "2.50", "$50K-250K"},
		{ExchangeReduced, "60000", "1.25", "$50K-250K"},
		{ExchangeStandard, "30000000", "0.30", "$25M+"},
		{ExchangeReduced, "30000000", "0.00", "$25M+"},
		{MarketMaker, "60000", "9.50", ""},
	}
	for _, c := range cases {
		fee, why, err := Fee(c.model, value, money.MustParseMoney(c.volume))
		if err != nil {
			t.Fatal(err)
		}
		if fee.String() != c.fee || !strings.Contains(why, c.tier) {
			t.Errorf("%s at volume %s: fee %s (%s), want %s in tier %q", c.model, c.volume, fee, why, c.fee, c.tier)
		}
	}
	// A fee is rounded to the cent: 0.95% of $123.45 is $1.172775.
	if fee, _, _ := Fee(ExchangeStandard, money.MustParseMoney("123.45"), money.Money{}); fee.String() != "1.17" {
		t.Errorf("rounded fee = %s", fee)
	}
	if _, _, err := Fee("cheap", value, money.Money{}); err == nil {
		t.Error("an unknown model was taken")
	}
}
