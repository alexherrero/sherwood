package prices

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/shopspring/decimal"

	"github.com/alexherrero/sherwood/internal/clock"
	"github.com/alexherrero/sherwood/internal/secret"
)

// TwelveDataBaseURL is Twelve Data's API address.
const TwelveDataBaseURL = "https://api.twelvedata.com"

// TwelveDataMinInterval is the least time between two requests to Twelve
// Data. Its free plan allows 8 requests a minute, so 8 seconds apart keeps
// well inside it however many stocks are checked.
const TwelveDataMinInterval = 8 * time.Second

// TwelveData is the cross-check source: Twelve Data's daily time series on its
// free plan, which needs a free API key and allows 8 requests a minute and 800
// a day. Only the trading date's own bar is compared with the primary's, so
// Twelve Data's own split adjustment never matters.
type TwelveData struct {
	// Key is the API key. It is sent in the Authorization header, never in
	// the URL.
	Key secret.Secret
	// BaseURL defaults to TwelveDataBaseURL. Tests point it at a local server.
	BaseURL string
	// Client defaults to a client with DefaultTimeout.
	Client *http.Client
	// MinInterval is the least time between two requests; zero means
	// TwelveDataMinInterval. Tests set it short.
	MinInterval time.Duration
	// Clock times the spacing between requests; nil means clock.Real.
	Clock clock.Clock

	mu   sync.Mutex
	last time.Time
}

// Name returns "twelvedata".
func (*TwelveData) Name() string { return "twelvedata" }

// twelveDataSeries is Twelve Data's time series answer. An error comes back as
// status "error" with a code, sometimes with HTTP status 200.
type twelveDataSeries struct {
	Status string          `json:"status"`
	Code   int             `json:"code"`
	Values []twelveDataBar `json:"values"`
}

// twelveDataBar is one daily bar. Twelve Data writes every number as a
// string.
type twelveDataBar struct {
	Datetime string `json:"datetime"`
	Open     string `json:"open"`
	High     string `json:"high"`
	Low      string `json:"low"`
	Close    string `json:"close"`
	Volume   string `json:"volume"`
}

// DailyBars fetches the stock's daily bars from Twelve Data.
func (t *TwelveData) DailyBars(ctx context.Context, symbol string, from, to time.Time) ([]Bar, error) {
	if err := CheckSymbol(symbol); err != nil {
		return nil, err
	}
	if t.Key.IsZero() || t.Key.Reveal() == "" {
		return nil, fmt.Errorf("twelvedata: no API key configured (prices.twelvedata_api_key)")
	}
	base := t.BaseURL
	if base == "" {
		base = TwelveDataBaseURL
	}
	q := url.Values{}
	q.Set("symbol", symbol)
	q.Set("interval", "1day")
	q.Set("start_date", from.In(clock.Eastern).Format(clock.DateLayout))
	// Twelve Data's end date is exclusive.
	q.Set("end_date", to.In(clock.Eastern).AddDate(0, 0, 1).Format(clock.DateLayout))
	q.Set("order", "asc")
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(base, "/")+"/time_series?"+q.Encode(), nil)
	if err != nil {
		return nil, fmt.Errorf("twelvedata: building request: %s", redactedError(err))
	}
	req.Header.Set("Authorization", "apikey "+t.Key.Reveal())
	req.Header.Set("Accept", "application/json")

	if err := t.wait(ctx); err != nil {
		return nil, err
	}
	status, body, err := get(defaultClient(t.Client), req, "twelvedata")
	if err != nil {
		return nil, err
	}
	bars, err := ParseTwelveData(symbol, body)
	if err == nil && status != http.StatusOK {
		return nil, fmt.Errorf("twelvedata: HTTP status %d for %s", status, symbol)
	}
	return bars, err
}

// wait holds the request until MinInterval has passed since the last one.
func (t *TwelveData) wait(ctx context.Context) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	c := t.Clock
	if c == nil {
		c = clock.Real{}
	}
	gap := t.MinInterval
	if gap <= 0 {
		gap = TwelveDataMinInterval
	}
	if !t.last.IsZero() {
		if d := gap - c.Now().Sub(t.last); d > 0 {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-c.After(d):
			}
		}
	}
	t.last = c.Now()
	return nil
}

// ParseTwelveData reads a Twelve Data time series answer: an object with a
// values array of bars, oldest first when the request asks for ascending
// order. An error answer names a code: 400 with no data for the dates or 404
// for an unknown symbol is ErrNoData; a refused key or a reached limit is
// ErrBadResponse. Twelve Data's message text is never repeated.
func ParseTwelveData(symbol string, body []byte) ([]Bar, error) {
	dec := json.NewDecoder(bytes.NewReader(body))
	var s twelveDataSeries
	if err := dec.Decode(&s); err != nil {
		return nil, fmt.Errorf("%w: twelvedata: not a JSON time series", ErrBadResponse)
	}
	if dec.More() {
		return nil, fmt.Errorf("%w: twelvedata: trailing data after the time series", ErrBadResponse)
	}
	if s.Status == "error" {
		switch s.Code {
		case http.StatusBadRequest, http.StatusNotFound:
			return nil, fmt.Errorf("%w: twelvedata has no bars for %s in the range (code %d)", ErrNoData, symbol, s.Code)
		case http.StatusUnauthorized, http.StatusForbidden:
			return nil, fmt.Errorf("%w: twelvedata refused the API key (code %d)", ErrBadResponse, s.Code)
		case http.StatusTooManyRequests:
			return nil, fmt.Errorf("%w: twelvedata: the request limit is reached", ErrBadResponse)
		default:
			return nil, fmt.Errorf("%w: twelvedata: error code %d for %s", ErrBadResponse, s.Code, symbol)
		}
	}
	if s.Status != "ok" {
		return nil, fmt.Errorf("%w: twelvedata: the answer has no ok status", ErrBadResponse)
	}
	if len(s.Values) == 0 {
		return nil, fmt.Errorf("%w: twelvedata has no bars for %s in the range", ErrNoData, symbol)
	}
	one := decimal.NewFromInt(1)
	raw := make([]rawBar, len(s.Values))
	for i, v := range s.Values {
		var err error
		rb := rawBar{split: one}
		if rb.date, err = parseDate(v.Datetime); err != nil {
			return nil, err
		}
		if rb.open, err = parseNumber("open", v.Open); err != nil {
			return nil, err
		}
		if rb.high, err = parseNumber("high", v.High); err != nil {
			return nil, err
		}
		if rb.low, err = parseNumber("low", v.Low); err != nil {
			return nil, err
		}
		if rb.close, err = parseNumber("close", v.Close); err != nil {
			return nil, err
		}
		if rb.volume, err = parseNumber("volume", v.Volume); err != nil {
			return nil, err
		}
		if i > 0 && !rb.date.After(raw[i-1].date) {
			return nil, fmt.Errorf("%w: twelvedata: bars are not in date order", ErrBadResponse)
		}
		raw[i] = rb
	}
	return splitAdjust(symbol, raw)
}
