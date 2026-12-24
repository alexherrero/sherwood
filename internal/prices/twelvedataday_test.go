package prices

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/alexherrero/sherwood/internal/secret"
)

func TestDayPricesAsksForFiveMinuteBarsInUTC(t *testing.T) {
	var query map[string][]string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		query = r.URL.Query()
		_, _ = w.Write([]byte(`{"status":"ok","values":[
			{"datetime":"2026-11-16 14:30:00","open":"10","high":"11","low":"9","close":"10.123","volume":"5"},
			{"datetime":"2026-11-16 14:35:00","open":"10","high":"11","low":"9","close":"10.20","volume":"5"}]}`))
	}))
	defer srv.Close()
	td := &TwelveData{Key: secret.New("made-up"), BaseURL: srv.URL, MinInterval: time.Nanosecond}
	got, err := td.DayPrices(context.Background(), "AAAA", time.Date(2026, 11, 16, 9, 30, 0, 0, time.FixedZone("ET", -5*3600)))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || !got[0].Start.Equal(time.Date(2026, 11, 16, 14, 30, 0, 0, time.UTC)) || got[0].Price.String() != "10.12" {
		t.Errorf("prices are %+v", got)
	}
	for k, want := range map[string]string{"symbol": "AAAA", "interval": "5min", "timezone": "UTC", "start_date": "2026-11-16 14:30:00", "order": "asc"} {
		if len(query[k]) != 1 || query[k][0] != want {
			t.Errorf("%s is %q, want %q", k, query[k], want)
		}
	}
	if _, err := td.DayPrices(context.Background(), "CRYPTO:BTC", time.Date(2026, 11, 16, 0, 0, 0, 0, time.UTC)); err != nil || query["symbol"][0] != "BTC/USD" {
		t.Errorf("a coin was asked for as %q, %v", query["symbol"], err)
	}
}

func TestParseTwelveDataDayRefusesWhatItCannotRead(t *testing.T) {
	bar := func(at, price string) string { return `{"datetime":"` + at + `","close":"` + price + `"}` }
	for name, c := range map[string]struct {
		body string
		want error
	}{
		"not json":      {`<html>`, ErrBadResponse},
		"limit reached": {`{"status":"error","code":429}`, ErrBadResponse},
		"unknown":       {`{"status":"error","code":404}`, ErrNoData},
		"empty":         {`{"status":"ok","values":[]}`, ErrNoData},
		"a day's bar":   {`{"status":"ok","values":[` + bar("2026-11-16", "10") + `]}`, ErrBadResponse},
		"zero":          {`{"status":"ok","values":[` + bar("2026-11-16 14:30:00", "0") + `]}`, ErrBadResponse},
		"not a number":  {`{"status":"ok","values":[` + bar("2026-11-16 14:30:00", "ten") + `]}`, ErrBadResponse},
		"out of order":  {`{"status":"ok","values":[` + bar("2026-11-16 14:35:00", "10") + `,` + bar("2026-11-16 14:30:00", "10") + `]}`, ErrBadResponse},
	} {
		if got, err := ParseTwelveDataDay("AAAA", []byte(c.body)); !errors.Is(err, c.want) {
			t.Errorf("%s: got %v, %v; want %v", name, got, err, c.want)
		}
	}
}
