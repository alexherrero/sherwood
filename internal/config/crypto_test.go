package config

import (
	"slices"
	"strings"
	"testing"

	"github.com/alexherrero/sherwood/internal/clock"
	"github.com/alexherrero/sherwood/internal/coins"
)

// cryptoStrategy is validStrategy with a third strategy, gamma, holding
// Bitcoin on its own runs. extra is written under gamma's runs.
func cryptoStrategy(t *testing.T, stocks, extra string) string {
	t.Helper()
	return validStrategy + `  - name: gamma
    capital: "300.00"
    stocks: ` + stocks + `
    limits:
      max_holdings: 2
    runs: ["09:25", "09:30", "15:55", "16:00"]
` + extra + `    rules:
      - type: overnight_hold
        settings: {buy_at: "15:55", sell_at: "09:25"}
      - type: size_fixed_amount
        settings: {amount: 100}
`
}

// A coin is written CRYPTO:<code>, priced in dollars, with the crypto class
// implied; the strategy keeps the always-open market's hours.
func TestCryptoSymbolsAreRead(t *testing.T) {
	s, err := ParseStrategy([]byte(cryptoStrategy(t, "[CRYPTO:BTC, CRYPTO:ETH]", "    days: every_day\n    paper_only: true\n")))
	if err != nil {
		t.Fatal(err)
	}
	g := s.Strategies[2]
	if !slices.Equal(g.Stocks, []string{"CRYPTO:BTC", "CRYPTO:ETH"}) || !g.HoldsCrypto() || g.HoldsStocks() {
		t.Fatalf("gamma = %+v", g)
	}
	if g.Market() != clock.Crypto || g.Days != DaysEveryDay || !g.PaperOnly || g.CryptoFees != coins.ExchangeStandard {
		t.Errorf("gamma market %q, days %q, paper_only %v, fees %q", g.Market(), g.Days, g.PaperOnly, g.CryptoFees)
	}
	if c := s.ClassOf("CRYPTO:BTC"); c != ClassCrypto || c.Label() != "Crypto" {
		t.Errorf("class %q, label %q", c, c.Label())
	}
	if s.Sectors["CRYPTO:BTC"] != "crypto" {
		t.Errorf("sector %q; a coin counts under the crypto sector", s.Sectors["CRYPTO:BTC"])
	}
	if s.Strategies[0].PaperOnly || s.Strategies[0].Market() != clock.Stocks {
		t.Error("alpha changed")
	}
	if MarketOf("CRYPTO:ETH") != clock.Crypto || MarketOf("AAPL") != clock.Stocks {
		t.Error("MarketOf")
	}
	if !ValidAnySymbol("CRYPTO:BTC") || ValidAnySymbol("CRYPTO:DOGE") || !ValidAnySymbol("BRK.B") || ValidSymbol("CRYPTO:BTC") {
		t.Error("ValidAnySymbol")
	}
}

// A coin may sit beside stocks; the strategy then keeps the stock market's
// hours, so every_day is refused for it.
func TestCryptoBesideStocksKeepsTheStockHours(t *testing.T) {
	s, err := ParseStrategy([]byte(cryptoStrategy(t, "[CRYPTO:BTC, AAPL]", "")))
	if err != nil {
		t.Fatal(err)
	}
	if g := s.Strategies[2]; g.Market() != clock.Stocks || g.Days != DaysTradingDays {
		t.Errorf("market %q, days %q", g.Market(), g.Days)
	}
	refuse(t, cryptoStrategy(t, "[CRYPTO:BTC, AAPL]", "    days: every_day\n"), "days is every_day, but the stocks market is closed")
}

// A coin off the allowed list is refused at start, naming the list.
func TestACoinOffTheListIsRefused(t *testing.T) {
	refuse(t, cryptoStrategy(t, "[CRYPTO:DOGE]", ""),
		`strategy "gamma": stocks[0] is CRYPTO:DOGE, which is not on sherwood's allowed coin list (CRYPTO:BTC, CRYPTO:ETH)`)
	refuse(t, strings.Replace(validStrategy, "watchlist: [AAPL, MSFT, BRK.B]", "watchlist: [AAPL, CRYPTO:BTC]", 1),
		"watchlist[1] is CRYPTO:BTC, a coin; the watchlist holds stocks only")
	refuse(t, cryptoStrategy(t, "[CRYPTO:BTC]", "")+"asset_classes:\n  CRYPTO:BTC: etf\n",
		"asset_classes has CRYPTO:BTC, a coin")
}

// A strategy holding a coin must set runs, and says so.
func TestCryptoNeedsRuns(t *testing.T) {
	doc := strings.Replace(cryptoStrategy(t, "[CRYPTO:BTC]", ""), `    runs: ["09:25", "09:30", "15:55", "16:00"]`+"\n", "", 1)
	doc = strings.Replace(doc, "      - type: overnight_hold\n        settings: {buy_at: \"15:55\", sell_at: \"09:25\"}\n",
		"      - type: breakout\n", 1)
	refuse(t, doc, `strategy "gamma": it holds CRYPTO:BTC, so it must set runs: crypto is priced and traded only at a strategy's own runs`)
}

func TestCryptoFeesAreNamed(t *testing.T) {
	s, err := ParseStrategy([]byte(cryptoStrategy(t, "[CRYPTO:BTC]", "    crypto_fees: market_maker\n")))
	if err != nil {
		t.Fatal(err)
	}
	if s.Strategies[2].CryptoFees != coins.MarketMaker {
		t.Errorf("fees %q", s.Strategies[2].CryptoFees)
	}
	refuse(t, cryptoStrategy(t, "[CRYPTO:BTC]", "    crypto_fees: free\n"),
		`crypto_fees is "free"; give exchange_standard, exchange_reduced, market_maker`)
}
