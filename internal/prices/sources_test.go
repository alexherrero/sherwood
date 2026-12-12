package prices

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alexherrero/sherwood/internal/clock"
	"github.com/alexherrero/sherwood/internal/secret"
)

// madeUpKey is an obviously fake key for the test servers.
const madeUpKey = "example-key-not-real"

func fixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name)) //nolint:gosec // a fixture name from this file
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func day(t *testing.T, s string) time.Time {
	t.Helper()
	d, err := time.ParseInLocation(clock.DateLayout, s, clock.Eastern)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// barText renders bars compactly for comparison.
func barText(bars []Bar) string {
	var sb strings.Builder
	for _, b := range bars {
		fmt.Fprintf(&sb, "%s %s %s %s %s %s %d\n", b.Symbol, b.DateString(), b.Open, b.High, b.Low, b.Close, b.Volume)
	}
	return sb.String()
}

func TestParseTiingoAdjustsForSplits(t *testing.T) {
	bars, err := ParseTiingo("AAPL", fixture(t, "tiingo_daily.json"))
	if err != nil {
		t.Fatal(err)
	}
	// The two-for-one split on 7 January halves the earlier prices and
	// doubles their volumes. 103.125 rounds half away from zero; the raw
	// 102.554 rounds to the cent.
	want := "" +
		"AAPL 2026-01-05 100.00 105.00 99.00 102.00 2000000\n" +
		"AAPL 2026-01-06 102.25 103.13 100.55 102.50 2400002\n" +
		"AAPL 2026-01-07 102.10 103.00 101.00 102.55 2500000\n"
	if got := barText(bars); got != want {
		t.Errorf("bars:\n%s\nwant:\n%s", got, want)
	}
	for _, b := range bars {
		if !b.Date.Equal(clock.DateOf(b.Date)) {
			t.Errorf("%s is not midnight Eastern", b.Date)
		}
	}
}

func TestParseTiingoReverseSplitVolumeRoundsDown(t *testing.T) {
	body := `[
	  {"date":"2026-01-05T00:00:00.000Z","open":1.5,"high":1.6,"low":1.4,"close":1.55,"volume":1005,"splitFactor":1.0},
	  {"date":"2026-01-06T00:00:00.000Z","open":15.5,"high":16,"low":15,"close":15.75,"volume":100,"splitFactor":0.1}
	]`
	bars, err := ParseTiingo("MSFT", []byte(body))
	if err != nil {
		t.Fatal(err)
	}
	want := "" +
		"MSFT 2026-01-05 15.00 16.00 14.00 15.50 100\n" +
		"MSFT 2026-01-06 15.50 16.00 15.00 15.75 100\n"
	if got := barText(bars); got != want {
		t.Errorf("bars:\n%s\nwant:\n%s", got, want)
	}
}

func TestParseTiingoRefusesBadShapes(t *testing.T) {
	good := `{"date":"2026-01-05T00:00:00.000Z","open":1,"high":2,"low":1,"close":1.5,"volume":10,"splitFactor":1.0}`
	tests := []struct {
		name, body string
		want       error
	}{
		{"empty array", `[]`, ErrNoData},
		{"not json", `<html></html>`, ErrBadResponse},
		{"an object", `{"detail":"Error: made up"}`, ErrBadResponse},
		{"exponent", strings.Replace(`[`+good+`]`, `"close":1.5`, `"close":1.5e2`, 1), ErrBadResponse},
		{"negative", strings.Replace(`[`+good+`]`, `"open":1`, `"open":-1`, 1), ErrBadResponse},
		{"null price", strings.Replace(`[`+good+`]`, `"close":1.5`, `"close":null`, 1), ErrBadResponse},
		{"missing split factor", strings.Replace(`[`+good+`]`, `,"splitFactor":1.0`, ``, 1), ErrBadResponse},
		{"zero split factor", strings.Replace(`[`+good+`]`, `"splitFactor":1.0`, `"splitFactor":0`, 1), ErrBadResponse},
		{"bad date", strings.Replace(`[`+good+`]`, `2026-01-05T`, `2026-13-05T`, 1), ErrBadResponse},
		{"date with junk", strings.Replace(`[`+good+`]`, `2026-01-05T00:00:00.000Z`, `2026-01-05X`, 1), ErrBadResponse},
		{"out of order", `[` + good + `,` + good + `]`, ErrBadResponse},
		{"trailing data", `[` + good + `] []`, ErrBadResponse},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := ParseTiingo("AAPL", []byte(tt.body))
			if !errors.Is(err, tt.want) {
				t.Errorf("err = %v, want %v", err, tt.want)
			}
		})
	}
}

func TestParseTwelveData(t *testing.T) {
	bars, err := ParseTwelveData("AAPL", fixture(t, "twelvedata_daily.json"))
	if err != nil {
		t.Fatal(err)
	}
	want := "" +
		"AAPL 2026-01-05 100.10 105.20 99.05 102.30 2000100\n" +
		"AAPL 2026-01-06 102.25 103.10 100.50 102.45 2400000\n" +
		"AAPL 2026-01-07 102.20 103.05 100.95 102.60 2510000\n"
	if got := barText(bars); got != want {
		t.Errorf("bars:\n%s\nwant:\n%s", got, want)
	}
}

func TestParseTwelveDataRefusesOtherAnswers(t *testing.T) {
	good := `{"datetime":"2026-01-05","open":"1.0","high":"2.0","low":"1.0","close":"1.5","volume":"10"}`
	series := func(values string) []byte { return []byte(`{"values":[` + values + `],"status":"ok"}`) }
	tests := []struct {
		name string
		body []byte
		want error
	}{
		{"no data", fixture(t, "twelvedata_no_data.json"), ErrNoData},
		{"unknown symbol", []byte(`{"code":404,"message":"symbol not found","status":"error"}`), ErrNoData},
		{"empty values", series(""), ErrNoData},
		{"bad key", fixture(t, "twelvedata_bad_key.json"), ErrBadResponse},
		{"limit", fixture(t, "twelvedata_limit.json"), ErrBadResponse},
		{"other error", []byte(`{"code":500,"message":"x","status":"error"}`), ErrBadResponse},
		{"no status", []byte(`{"values":[` + good + `]}`), ErrBadResponse},
		{"empty", nil, ErrBadResponse},
		{"web page", []byte("<!DOCTYPE html><html></html>"), ErrBadResponse},
		{"number not string", series(strings.Replace(good, `"close":"1.5"`, `"close":1.5`, 1)), ErrBadResponse},
		{"exponent", series(strings.Replace(good, `"close":"1.5"`, `"close":"1.5e1"`, 1)), ErrBadResponse},
		{"negative", series(strings.Replace(good, `"low":"1.0"`, `"low":"-1.0"`, 1)), ErrBadResponse},
		{"missing volume", series(strings.Replace(good, `,"volume":"10"`, ``, 1)), ErrBadResponse},
		{"bad date", series(strings.Replace(good, `2026-01-05`, `2026-13-05`, 1)), ErrBadResponse},
		{"date with time", series(strings.Replace(good, `2026-01-05`, `2026-01-05 09:30:00`, 1)), ErrBadResponse},
		{"out of order", series(good + `,` + good), ErrBadResponse},
		{"trailing data", append(series(good), []byte(` {}`)...), ErrBadResponse},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := ParseTwelveData("AAPL", tt.body)
			if !errors.Is(err, tt.want) {
				t.Errorf("err = %v, want %v", err, tt.want)
			}
		})
	}
}

func TestTiingoRequest(t *testing.T) {
	var gotPath, gotAuth string
	var gotQuery map[string][]string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotAuth, gotQuery = r.URL.Path, r.Header.Get("Authorization"), r.URL.Query()
		_, _ = w.Write(fixture(t, "tiingo_daily.json"))
	}))
	defer srv.Close()
	src := &Tiingo{Token: secret.New(madeUpKey), BaseURL: srv.URL, Client: srv.Client()}
	bars, err := src.DailyBars(context.Background(), "BRK.B", day(t, "2026-01-05"), day(t, "2026-01-07"))
	if err != nil {
		t.Fatal(err)
	}
	if len(bars) != 3 || bars[0].Symbol != "BRK.B" {
		t.Errorf("bars = %v", barText(bars))
	}
	if gotPath != "/tiingo/daily/brk-b/prices" {
		t.Errorf("path = %q", gotPath)
	}
	if gotAuth != "Token "+madeUpKey {
		t.Errorf("Authorization = %q", gotAuth)
	}
	if fmt.Sprint(gotQuery) != "map[endDate:[2026-01-07] startDate:[2026-01-05]]" {
		t.Errorf("query = %v (the token must not be in it)", gotQuery)
	}
}

func TestTiingoStatuses(t *testing.T) {
	status := http.StatusNotFound
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
		_, _ = w.Write(fixture(t, "tiingo_not_found.json"))
	}))
	defer srv.Close()
	src := &Tiingo{Token: secret.New(madeUpKey), BaseURL: srv.URL, Client: srv.Client()}
	d := day(t, "2026-01-05")
	if _, err := src.DailyBars(context.Background(), "AAPL", d, d); !errors.Is(err, ErrNoData) {
		t.Errorf("404: err = %v, want ErrNoData", err)
	}
	status = http.StatusTooManyRequests
	_, err := src.DailyBars(context.Background(), "AAPL", d, d)
	if err == nil || !strings.Contains(err.Error(), "429") {
		t.Errorf("429: err = %v", err)
	}
}

func TestTwelveDataRequest(t *testing.T) {
	var gotPath, gotAuth string
	var gotQuery map[string][]string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotAuth, gotQuery = r.URL.Path, r.Header.Get("Authorization"), r.URL.Query()
		_, _ = w.Write(fixture(t, "twelvedata_daily.json"))
	}))
	defer srv.Close()
	src := &TwelveData{Key: secret.New(madeUpKey), BaseURL: srv.URL, Client: srv.Client(), MinInterval: time.Nanosecond}
	bars, err := src.DailyBars(context.Background(), "BRK.B", day(t, "2026-01-05"), day(t, "2026-01-07"))
	if err != nil {
		t.Fatal(err)
	}
	if len(bars) != 3 || bars[2].Symbol != "BRK.B" {
		t.Errorf("bars = %v", barText(bars))
	}
	if gotPath != "/time_series" {
		t.Errorf("path = %q", gotPath)
	}
	if gotAuth != "apikey "+madeUpKey {
		t.Errorf("Authorization = %q", gotAuth)
	}
	// The end date is the day after the last one asked for: Twelve Data's is
	// exclusive.
	want := "map[end_date:[2026-01-08] interval:[1day] order:[asc] start_date:[2026-01-05] symbol:[BRK.B]]"
	if fmt.Sprint(gotQuery) != want {
		t.Errorf("query = %v, want %v (the key must not be in it)", gotQuery, want)
	}
}

func TestTwelveDataStatuses(t *testing.T) {
	status, body := http.StatusOK, fixture(t, "twelvedata_bad_key.json")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
		_, _ = w.Write(body)
	}))
	defer srv.Close()
	src := &TwelveData{Key: secret.New(madeUpKey), BaseURL: srv.URL, Client: srv.Client(), MinInterval: time.Nanosecond}
	d := day(t, "2026-01-05")
	// Twelve Data may send an error answer with HTTP status 200.
	if _, err := src.DailyBars(context.Background(), "AAPL", d, d); !errors.Is(err, ErrBadResponse) || strings.Contains(err.Error(), madeUpKey) {
		t.Errorf("bad key: err = %v", err)
	}
	status, body = http.StatusTooManyRequests, fixture(t, "twelvedata_limit.json")
	if _, err := src.DailyBars(context.Background(), "AAPL", d, d); err == nil || !strings.Contains(err.Error(), "limit") {
		t.Errorf("429: err = %v", err)
	}
	// A good-looking series with a failing HTTP status is still refused.
	status, body = http.StatusInternalServerError, fixture(t, "twelvedata_daily.json")
	if _, err := src.DailyBars(context.Background(), "AAPL", d, d); err == nil || !strings.Contains(err.Error(), "500") {
		t.Errorf("500: err = %v", err)
	}
}

// stepClock is a clock that moves only when the pacer waits: After moves it
// forward by exactly the wait asked for. Gaps measured on it are the pacer's
// own, free of the scheduler and network jitter that real time adds.
type stepClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *stepClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *stepClock) After(d time.Duration) <-chan time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
	ch := make(chan time.Time, 1)
	ch <- c.now
	return ch
}

func TestTwelveDataPacesRequests(t *testing.T) {
	clk := &stepClock{now: time.Date(2026, 1, 7, 12, 0, 0, 0, time.UTC)}
	var times []time.Time
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		times = append(times, clk.Now())
		_, _ = w.Write(fixture(t, "twelvedata_daily.json"))
	}))
	defer srv.Close()
	gap := 60 * time.Millisecond
	src := &TwelveData{Key: secret.New(madeUpKey), BaseURL: srv.URL, Client: srv.Client(), MinInterval: gap, Clock: clk}
	d := day(t, "2026-01-07")
	for range 3 {
		if _, err := src.DailyBars(context.Background(), "AAPL", d, d); err != nil {
			t.Fatal(err)
		}
	}
	for i := 1; i < len(times); i++ {
		if got := times[i].Sub(times[i-1]); got < gap {
			t.Errorf("request %d came %v after the one before, want at least %v", i, got, gap)
		}
	}
	// A context that ends while waiting stops the wait. The real clock's
	// hour never arrives, so only the context can end it.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	src.Clock = clock.Real{}
	src.MinInterval = time.Hour
	if _, err := src.DailyBars(ctx, "AAPL", d, d); !errors.Is(err, context.Canceled) {
		t.Errorf("canceled: err = %v", err)
	}
	if len(times) != 3 {
		t.Errorf("%d requests sent, want 3", len(times))
	}
}

func TestTwelveDataErrorsNeverCarryTheKey(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	src := &TwelveData{Key: secret.New(madeUpKey), BaseURL: srv.URL, Client: srv.Client(), MinInterval: time.Nanosecond}
	d := day(t, "2026-01-05")
	_, err := src.DailyBars(context.Background(), "AAPL", d, d)
	if err == nil || strings.Contains(err.Error(), madeUpKey) {
		t.Errorf("HTTP 500: err = %v", err)
	}
	srv.Close()
	_, err = src.DailyBars(context.Background(), "AAPL", d, d)
	if err == nil || strings.Contains(err.Error(), madeUpKey) {
		t.Errorf("transport error: err = %v", err)
	}
	var ue *url.Error
	if errors.As(err, &ue) {
		t.Errorf("the error still wraps the URL error: %v", err)
	}
}

func TestSourcesRefuseWithoutKeyOrGoodSymbol(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, _ *http.Request) {
		t.Error("no request should be sent")
	}))
	defer srv.Close()
	d := day(t, "2026-01-05")
	for _, src := range []Source{&Tiingo{BaseURL: srv.URL}, &TwelveData{BaseURL: srv.URL}} {
		if _, err := src.DailyBars(context.Background(), "AAPL", d, d); err == nil {
			t.Errorf("%s: no key should be refused", src.Name())
		}
	}
	for _, src := range []Source{&Tiingo{Token: secret.New(madeUpKey), BaseURL: srv.URL}, &TwelveData{Key: secret.New(madeUpKey), BaseURL: srv.URL}} {
		if _, err := src.DailyBars(context.Background(), "aapl/../x", d, d); err == nil {
			t.Errorf("%s: a bad symbol should be refused", src.Name())
		}
	}
}

func TestOversizedResponseRefused(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(strings.Repeat(" ", maxBody+10)))
	}))
	defer srv.Close()
	src := &Tiingo{Token: secret.New(madeUpKey), BaseURL: srv.URL, Client: srv.Client()}
	d := day(t, "2026-01-05")
	if _, err := src.DailyBars(context.Background(), "AAPL", d, d); !errors.Is(err, ErrBadResponse) {
		t.Errorf("err = %v, want ErrBadResponse", err)
	}
}
