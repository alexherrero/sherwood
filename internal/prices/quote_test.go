package prices

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/alexherrero/sherwood/internal/clock"
	"github.com/alexherrero/sherwood/internal/secret"
)

// The quote fixtures are hand-written in each source's documented shape,
// with made-up prices.

func TestParseTiingoQuote(t *testing.T) {
	q, err := ParseTiingoQuote("AAPL", fixture(t, "tiingo_quote.json"))
	if err != nil {
		t.Fatal(err)
	}
	// 201.135 rounds half away from zero to the cent.
	want := time.Date(2026, 12, 14, 15, 59, 58, 123456789, clock.Eastern)
	if q.Symbol != "AAPL" || q.Price.String() != "201.14" || !q.At.Equal(want) {
		t.Errorf("quote = %+v, want AAPL 201.14 at %v", q, want)
	}
	if _, err := ParseTiingoQuote("AAPL", fixture(t, "tiingo_quote_unpublished.json")); !errors.Is(err, ErrNoData) {
		t.Errorf("an unpublished price: %v, want ErrNoData", err)
	}
	if _, err := ParseTiingoQuote("MSFT", fixture(t, "tiingo_quote.json")); !errors.Is(err, ErrNoData) {
		t.Errorf("another ticker's snapshot: %v, want ErrNoData", err)
	}
	for _, bad := range []string{`[{"ticker":"aapl","timestamp":"soon","tngoLast":1.5}]`,
		`[{"ticker":"aapl","timestamp":"2026-12-14T10:00:00-05:00","tngoLast":-1.5}]`, `{"ticker":`, `[]x`} {
		if _, err := ParseTiingoQuote("AAPL", []byte(bad)); err == nil {
			t.Errorf("%s parsed", bad)
		}
	}
}

func TestParseTwelveDataQuote(t *testing.T) {
	q, err := ParseTwelveDataQuote("AAPL", fixture(t, "twelvedata_quote.json"))
	if err != nil {
		t.Fatal(err)
	}
	want := time.Date(2026, 12, 14, 15, 59, 0, 0, clock.Eastern)
	if q.Price.String() != "201.10" || !q.At.Equal(want) {
		t.Errorf("quote = %+v, want 201.10 at %v", q, want)
	}
	if _, err := ParseTwelveDataQuote("AAPL", fixture(t, "twelvedata_no_data.json")); !errors.Is(err, ErrNoData) {
		t.Errorf("no data: %v", err)
	}
	for _, name := range []string{"twelvedata_bad_key.json", "twelvedata_limit.json"} {
		if _, err := ParseTwelveDataQuote("AAPL", fixture(t, name)); !errors.Is(err, ErrBadResponse) {
			t.Errorf("%s: %v, want ErrBadResponse", name, err)
		}
	}
	if _, err := ParseTwelveDataQuote("MSFT", fixture(t, "twelvedata_quote.json")); !errors.Is(err, ErrBadResponse) {
		t.Errorf("an answer about another stock: %v", err)
	}
}

func TestQuoteRequests(t *testing.T) {
	var path, auth, query string
	body := "tiingo_quote.json"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path, auth, query = r.URL.Path, r.Header.Get("Authorization"), r.URL.RawQuery
		_, _ = w.Write(fixture(t, body))
	}))
	defer srv.Close()
	ctx := context.Background()

	ti := &Tiingo{Token: secret.New(madeUpKey), BaseURL: srv.URL, Client: srv.Client()}
	if q, err := ti.Quote(ctx, "AAPL"); err != nil || q.Price.String() != "201.14" {
		t.Fatalf("tiingo quote = %+v, %v", q, err)
	}
	if path != "/tiingo/equity/intraday/aapl" || auth != "Token "+madeUpKey || query != "" {
		t.Errorf("tiingo asked %s?%s with %q", path, query, auth)
	}

	body = "twelvedata_quote.json"
	td := &TwelveData{Key: secret.New(madeUpKey), BaseURL: srv.URL, Client: srv.Client(), MinInterval: time.Millisecond}
	if q, err := td.Quote(ctx, "AAPL"); err != nil || q.Price.String() != "201.10" {
		t.Fatalf("twelvedata quote = %+v, %v", q, err)
	}
	if path != "/quote" || auth != "apikey "+madeUpKey || query != "interval=1min&symbol=AAPL" {
		t.Errorf("twelvedata asked %s?%s with %q (the key must not be in the query)", path, query, auth)
	}
}
