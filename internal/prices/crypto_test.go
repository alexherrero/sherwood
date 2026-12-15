package prices

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/alexherrero/sherwood/internal/clock"
	"github.com/alexherrero/sherwood/internal/coins"
	"github.com/alexherrero/sherwood/internal/secret"
)

// The crypto fixtures hold made-up prices in each source's documented shape.
// They are written for BTC; cryptoServer serves them for any coin by
// swapping the pair's names, so every coin on the allowed list is priced
// through the same run-price interface.

// cryptoServer answers both sources' crypto requests from the fixtures,
// for whichever coin is asked, and records what was asked.
func cryptoServer(t *testing.T, asked *[]string) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		*asked = append(*asked, r.URL.Path+"?"+r.URL.RawQuery)
		q := r.URL.Query()
		var name, from, to string
		switch r.URL.Path {
		case "/tiingo/crypto/prices":
			name = "tiingo_crypto_daily.json"
			if q.Get("resampleFreq") == "1min" {
				name = "tiingo_crypto_quote.json"
			}
			from, to = "btcusd", q.Get("tickers")
		case "/time_series":
			name, from, to = "twelvedata_crypto_daily.json", "BTC/USD", q.Get("symbol")
		case "/quote":
			name, from, to = "twelvedata_crypto_quote.json", "BTC/USD", q.Get("symbol")
		default:
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(strings.ReplaceAll(string(fixture(t, name)), from, to))) //nolint:gosec // a test server answering with a fixture

	}))
}

func TestEveryCoinIsPricedByBothSources(t *testing.T) {
	var asked []string
	srv := cryptoServer(t, &asked)
	defer srv.Close()
	ctx := context.Background()
	now := time.Date(2031, 1, 4, 20, 55, 0, 0, time.UTC)
	ti := &Tiingo{Token: secret.New(madeUpKey), BaseURL: srv.URL, Client: srv.Client(), Clock: clock.NewFake(now)}
	td := &TwelveData{Key: secret.New(madeUpKey), BaseURL: srv.URL, Client: srv.Client(), MinInterval: time.Nanosecond}
	for _, c := range coins.All() {
		sym := c.Symbol()
		for _, src := range []Quoter{ti, td} {
			q, err := src.Quote(ctx, sym)
			if err != nil {
				t.Fatalf("%s %s: %v", src.Name(), sym, err)
			}
			if q.Symbol != sym || q.Price.IsZero() || q.At.Sub(now).Abs() > MaxQuoteAge {
				t.Errorf("%s %s quote = %+v", src.Name(), sym, q)
			}
		}
		day := time.Date(2031, 1, 4, 0, 0, 0, 0, clock.Eastern) // a Saturday
		for _, src := range []Source{ti, td} {
			bars, err := src.DailyBars(ctx, sym, day, day)
			if err != nil {
				t.Fatalf("%s %s daily: %v", src.Name(), sym, err)
			}
			if len(bars) != 1 || bars[0].Symbol != sym || bars[0].DateString() != "2031-01-04" {
				t.Errorf("%s %s daily = %+v, want the Saturday's UTC bar alone", src.Name(), sym, bars)
			}
		}
	}
	joined := strings.Join(asked, "\n")
	for _, want := range []string{
		"/tiingo/crypto/prices?endDate=2031-01-04&resampleFreq=1day&startDate=2031-01-04&tickers=ethusd",
		"/tiingo/crypto/prices?resampleFreq=1min&startDate=2031-01-04T19%3A55%3A00Z&tickers=btcusd",
		"/time_series?end_date=2031-01-05&interval=1day&order=asc&start_date=2031-01-04&symbol=ETH%2FUSD&timezone=UTC",
		"/quote?interval=1min&symbol=BTC%2FUSD",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("never asked %s; asked:\n%s", want, joined)
		}
	}
}

func TestParseCryptoAnswers(t *testing.T) {
	q, err := ParseTiingoCryptoQuote("CRYPTO:BTC", fixture(t, "tiingo_crypto_quote.json"))
	if err != nil {
		t.Fatal(err)
	}
	// The latest minute's close, 51212.345, rounds to the coin's cent
	// increment; the price is as of the end of that minute.
	if q.Price.String() != "51212.35" || !q.At.Equal(time.Date(2031, 1, 4, 20, 55, 0, 0, time.UTC)) {
		t.Errorf("tiingo quote = %+v", q)
	}
	q, err = ParseTwelveDataCryptoQuote("CRYPTO:BTC", fixture(t, "twelvedata_crypto_quote.json"))
	if err != nil || q.Price.String() != "51210.10" || !q.At.Equal(time.Date(2031, 1, 4, 20, 54, 0, 0, time.UTC)) {
		t.Errorf("twelvedata quote = %+v, %v", q, err)
	}
	if _, err := ParseTwelveDataCryptoQuote("CRYPTO:ETH", fixture(t, "twelvedata_crypto_quote.json")); !errors.Is(err, ErrBadResponse) {
		t.Errorf("an answer about another pair: %v", err)
	}
	bars, err := ParseTwelveDataCrypto("CRYPTO:BTC", fixture(t, "twelvedata_crypto_daily.json"))
	if err != nil || len(bars) != 2 || bars[1].Close.String() != "51230.00" || bars[1].Volume != 0 {
		t.Errorf("twelvedata daily = %+v, %v", bars, err)
	}
	for _, name := range []string{"twelvedata_bad_key.json", "twelvedata_limit.json"} {
		if _, err := ParseTwelveDataCrypto("CRYPTO:BTC", fixture(t, name)); !errors.Is(err, ErrBadResponse) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := ParseTwelveDataCrypto("CRYPTO:BTC", fixture(t, "twelvedata_no_data.json")); !errors.Is(err, ErrNoData) {
		t.Errorf("no data: %v", err)
	}
	intra, err := ParseTiingoCrypto("CRYPTO:BTC", fixture(t, "tiingo_crypto_daily.json"))
	if err != nil || len(intra) != 2 || intra[0].Close.String() != "51000.005" {
		t.Errorf("tiingo bars = %+v, %v", intra, err)
	}
	if _, err := ParseTiingoCrypto("CRYPTO:ETH", fixture(t, "tiingo_crypto_daily.json")); !errors.Is(err, ErrNoData) {
		t.Errorf("another pair's answer: %v", err)
	}
	eur := strings.ReplaceAll(string(fixture(t, "tiingo_crypto_daily.json")), `"usd"`, `"eur"`)
	if _, err := ParseTiingoCrypto("CRYPTO:BTC", []byte(eur)); !errors.Is(err, ErrBadResponse) {
		t.Errorf("a euro price: %v", err)
	}
	if _, err := ParseTiingoCrypto("CRYPTO:DOGE", fixture(t, "tiingo_crypto_daily.json")); err == nil {
		t.Error("a coin off the list was read")
	}
	for _, f := range []string{"30min", "1hour", "1day", "5min"} {
		if !resampleText(f) {
			t.Errorf("%s refused", f)
		}
	}
	for _, f := range []string{"", "min", "0min", "30", "30 min", "1week", "99999min"} {
		if resampleText(f) {
			t.Errorf("%q accepted", f)
		}
	}
}

func TestCheckSymbolTakesCoinsOnTheList(t *testing.T) {
	if err := CheckSymbol("CRYPTO:BTC"); err != nil {
		t.Error(err)
	}
	for _, bad := range []string{"CRYPTO:DOGE", "CRYPTO:", "BTC/USD"} {
		if CheckSymbol(bad) == nil {
			t.Errorf("%s accepted", bad)
		}
	}
	if _, _, err := stockList(Stocks{Watched: []string{"CRYPTO:BTC"}}); err == nil {
		t.Error("the after-close stock list took a coin")
	}
}
