package prices

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/shopspring/decimal"

	"github.com/alexherrero/sherwood/internal/clock"
	"github.com/alexherrero/sherwood/internal/coins"
	"github.com/alexherrero/sherwood/internal/secret"
)

// TiingoBaseURL is Tiingo's API address.
const TiingoBaseURL = "https://api.tiingo.com"

// Tiingo is the primary source: Tiingo's end-of-day prices API on its free
// plan, which needs a free API token. It reads the raw open, high, low, close
// and volume with each date's split factor, and adjusts for splits itself;
// Tiingo's own adjusted columns also adjust for dividends, which the rules do
// not want.
type Tiingo struct {
	// Token is the account's API token. It is sent in the Authorization
	// header, never in the URL.
	Token secret.Secret
	// BaseURL defaults to TiingoBaseURL. Tests point it at a local server.
	BaseURL string
	// Client defaults to a client with DefaultTimeout.
	Client *http.Client
	// Clock dates a coin's current-price request; nil means clock.Real.
	Clock clock.Clock
}

// Name returns "tiingo".
func (*Tiingo) Name() string { return "tiingo" }

// tiingoBar is one element of Tiingo's daily prices array. Numbers are kept
// as their JSON text.
type tiingoBar struct {
	Date        string      `json:"date"`
	Open        json.Number `json:"open"`
	High        json.Number `json:"high"`
	Low         json.Number `json:"low"`
	Close       json.Number `json:"close"`
	Volume      json.Number `json:"volume"`
	SplitFactor json.Number `json:"splitFactor"`
	DivCash     json.Number `json:"divCash"`
}

// DailyBars fetches the stock's daily bars from Tiingo.
func (t *Tiingo) DailyBars(ctx context.Context, symbol string, from, to time.Time) ([]Bar, error) {
	if err := CheckSymbol(symbol); err != nil {
		return nil, err
	}
	if c, ok := coins.Of(symbol); ok {
		return t.cryptoDaily(ctx, c, from, to)
	}
	body, err := t.daily(ctx, symbol, from, to)
	if err != nil {
		return nil, err
	}
	return ParseTiingo(symbol, body)
}

// daily fetches a stock's raw daily prices response from from to to.
func (t *Tiingo) daily(ctx context.Context, symbol string, from, to time.Time) ([]byte, error) {
	if err := CheckSymbol(symbol); err != nil {
		return nil, err
	}
	if coins.IsSymbol(symbol) {
		return nil, fmt.Errorf("%w: tiingo: %s is a coin", ErrNoData, symbol)
	}
	if t.Token.IsZero() || t.Token.Reveal() == "" {
		return nil, fmt.Errorf("tiingo: no API token configured (prices.tiingo_token)")
	}
	base := t.BaseURL
	if base == "" {
		base = TiingoBaseURL
	}
	q := url.Values{}
	q.Set("startDate", from.In(clock.Eastern).Format(clock.DateLayout))
	q.Set("endDate", to.In(clock.Eastern).Format(clock.DateLayout))
	u := strings.TrimRight(base, "/") + "/tiingo/daily/" + url.PathEscape(sourceTicker(symbol)) + "/prices?" + q.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, fmt.Errorf("tiingo: building request: %s", redactedError(err))
	}
	req.Header.Set("Authorization", "Token "+t.Token.Reveal())
	req.Header.Set("Accept", "application/json")

	status, body, err := get(defaultClient(t.Client), req, "tiingo")
	if err != nil {
		return nil, err
	}
	switch {
	case status == http.StatusNotFound:
		return nil, fmt.Errorf("%w: tiingo does not know %s", ErrNoData, symbol)
	case status != http.StatusOK:
		return nil, fmt.Errorf("tiingo: HTTP status %d for %s", status, symbol)
	}
	return body, nil
}

// ParseTiingo reads a Tiingo daily prices response: a JSON array of objects
// with date, open, high, low, close, volume and splitFactor. It returns the
// bars oldest first, split-adjusted as of the last one.
func ParseTiingo(symbol string, body []byte) ([]Bar, error) {
	raw, err := parseTiingoRows(symbol, body)
	if err != nil {
		return nil, err
	}
	return splitAdjust(symbol, raw)
}

// Action is a dividend or a split on one ex-date, as the source reported
// it: the dividend in cash per share on that day's share basis, never
// split-adjusted. Either may be zero, but not both.
type Action struct {
	Date     time.Time
	Dividend decimal.Decimal
	Split    decimal.Decimal
}

// Actions fetches the stock's dividends and splits from Tiingo's daily
// prices between from and to, both inclusive. Unlike DailyBars it keeps no
// prices, so it may reach back before the exchange calendar sherwood
// checks bars against: research uses it once per stock for a long dividend
// history, with the same single request a day's prices take.
func (t *Tiingo) Actions(ctx context.Context, symbol string, from, to time.Time) ([]Action, error) {
	body, err := t.daily(ctx, symbol, from, to)
	if err != nil {
		return nil, err
	}
	return ParseTiingoActions(symbol, body)
}

// ParseTiingoActions reads a Tiingo daily prices response and returns its
// dividends and splits, oldest first.
func ParseTiingoActions(symbol string, body []byte) ([]Action, error) {
	raw, err := parseTiingoRows(symbol, body)
	if err != nil {
		return nil, err
	}
	var out []Action
	for _, r := range raw {
		if r.badDiv != nil {
			return nil, r.badDiv
		}
		a := Action{Date: r.date}
		if r.div.IsPositive() {
			a.Dividend = r.div
		}
		if !r.split.Equal(decimal.NewFromInt(1)) {
			a.Split = r.split
		}
		if !a.Dividend.IsZero() || !a.Split.IsZero() {
			out = append(out, a)
		}
	}
	return out, nil
}

// parseTiingoRows reads a Tiingo daily prices response into raw bars,
// oldest first.
func parseTiingoRows(symbol string, body []byte) ([]rawBar, error) {
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	var rows []tiingoBar
	if err := dec.Decode(&rows); err != nil {
		return nil, fmt.Errorf("%w: tiingo: not a JSON array of bars", ErrBadResponse)
	}
	if dec.More() {
		return nil, fmt.Errorf("%w: tiingo: trailing data after the bars", ErrBadResponse)
	}
	if len(rows) == 0 {
		return nil, fmt.Errorf("%w: tiingo has no bars for %s in the range", ErrNoData, symbol)
	}
	raw := make([]rawBar, len(rows))
	for i, r := range rows {
		var err error
		rb := rawBar{}
		// Tiingo writes each date as midnight UTC, such as
		// 2026-01-05T00:00:00.000Z; the calendar date is the trading date.
		if len(r.Date) < len(clock.DateLayout) || (len(r.Date) > len(clock.DateLayout) && r.Date[len(clock.DateLayout)] != 'T') {
			return nil, fmt.Errorf("%w: tiingo: bar %d has date %q", ErrBadResponse, i, r.Date)
		}
		if rb.date, err = parseDate(r.Date[:len(clock.DateLayout)]); err != nil {
			return nil, err
		}
		if rb.open, err = parseNumber("open", r.Open.String()); err != nil {
			return nil, err
		}
		if rb.high, err = parseNumber("high", r.High.String()); err != nil {
			return nil, err
		}
		if rb.low, err = parseNumber("low", r.Low.String()); err != nil {
			return nil, err
		}
		if rb.close, err = parseNumber("close", r.Close.String()); err != nil {
			return nil, err
		}
		if rb.volume, err = parseNumber("volume", r.Volume.String()); err != nil {
			return nil, err
		}
		if rb.split, err = parseNumber("splitFactor", r.SplitFactor.String()); err != nil {
			return nil, err
		}
		if !rb.split.IsPositive() {
			return nil, fmt.Errorf("%w: tiingo: bar %d has split factor 0", ErrBadResponse, i)
		}
		// divCash is absent from some responses; absent means none. One
		// that cannot be read leaves the day's prices standing: the bar is
		// kept without its dividend, and the long dividend fetch, which
		// reads only these, refuses the response instead.
		if r.DivCash != "" {
			rb.reported = true
			if rb.div, err = parseAmount("divCash", r.DivCash.String()); err != nil {
				rb.div, rb.badDiv = decimal.Zero, fmt.Errorf("tiingo: bar %d (%s): %w", i, r.Date[:len(clock.DateLayout)], err)
			}
		}
		if i > 0 && !rb.date.After(raw[i-1].date) {
			return nil, fmt.Errorf("%w: tiingo: bars are not in date order", ErrBadResponse)
		}
		raw[i] = rb
	}
	return raw, nil
}

// tiingoQuote is one element of Tiingo's 24x5 consolidated snapshot. Numbers
// are kept as their JSON text; tngoLast may be null when the feed has not
// published it.
type tiingoQuote struct {
	Ticker    string       `json:"ticker"`
	Timestamp string       `json:"timestamp"`
	TngoLast  *json.Number `json:"tngoLast"`
}

// Quote fetches the stock's current price from Tiingo's 24x5 consolidated
// real-time snapshot (/tiingo/equity/intraday/<ticker>), which its free plan
// includes: Sunday 8:00 p.m. through Friday 8:00 p.m. ET, the overnight and
// extended hours with the regular session. The price is tngoLast, Tiingo's
// last trade or mid price, rounded to the cent.
func (t *Tiingo) Quote(ctx context.Context, symbol string) (Quote, error) {
	if err := CheckSymbol(symbol); err != nil {
		return Quote{}, err
	}
	if c, ok := coins.Of(symbol); ok {
		return t.cryptoQuote(ctx, c)
	}
	if t.Token.IsZero() || t.Token.Reveal() == "" {
		return Quote{}, fmt.Errorf("tiingo: no API token configured (prices.tiingo_token)")
	}
	base := t.BaseURL
	if base == "" {
		base = TiingoBaseURL
	}
	u := strings.TrimRight(base, "/") + "/tiingo/equity/intraday/" + url.PathEscape(sourceTicker(symbol))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return Quote{}, fmt.Errorf("tiingo: building request: %s", redactedError(err))
	}
	req.Header.Set("Authorization", "Token "+t.Token.Reveal())
	req.Header.Set("Accept", "application/json")
	status, body, err := get(defaultClient(t.Client), req, "tiingo")
	if err != nil {
		return Quote{}, err
	}
	switch {
	case status == http.StatusNotFound:
		return Quote{}, fmt.Errorf("%w: tiingo does not know %s", ErrNoData, symbol)
	case status != http.StatusOK:
		return Quote{}, fmt.Errorf("tiingo: HTTP status %d for %s", status, symbol)
	}
	return ParseTiingoQuote(symbol, body)
}

// ParseTiingoQuote reads a Tiingo snapshot answer: a JSON array holding one
// object for the ticker asked (a bare object is read the same way), with
// its timestamp and tngoLast.
func ParseTiingoQuote(symbol string, body []byte) (Quote, error) {
	dec := json.NewDecoder(bytes.NewReader(bytes.TrimSpace(body)))
	dec.UseNumber()
	var rows []tiingoQuote
	if trimmed := bytes.TrimSpace(body); len(trimmed) > 0 && trimmed[0] == '{' {
		var one tiingoQuote
		if err := dec.Decode(&one); err != nil {
			return Quote{}, fmt.Errorf("%w: tiingo: not a JSON snapshot", ErrBadResponse)
		}
		rows = []tiingoQuote{one}
	} else if err := dec.Decode(&rows); err != nil {
		return Quote{}, fmt.Errorf("%w: tiingo: not a JSON snapshot", ErrBadResponse)
	}
	if dec.More() {
		return Quote{}, fmt.Errorf("%w: tiingo: trailing data after the snapshot", ErrBadResponse)
	}
	var found *tiingoQuote
	for i := range rows {
		if strings.EqualFold(rows[i].Ticker, sourceTicker(symbol)) {
			if found != nil {
				return Quote{}, fmt.Errorf("%w: tiingo lists %s twice", ErrBadResponse, symbol)
			}
			found = &rows[i]
		}
	}
	if found == nil {
		return Quote{}, fmt.Errorf("%w: tiingo has no current price for %s", ErrNoData, symbol)
	}
	if found.TngoLast == nil {
		return Quote{}, fmt.Errorf("%w: tiingo has published no current price for %s yet", ErrNoData, symbol)
	}
	d, err := parseNumber("tngoLast", found.TngoLast.String())
	if err != nil {
		return Quote{}, err
	}
	if !d.IsPositive() {
		return Quote{}, fmt.Errorf("%w: tiingo: tngoLast for %s is zero", ErrBadResponse, symbol)
	}
	p, err := toPrice("tngoLast", d, decimal.NewFromInt(1))
	if err != nil {
		return Quote{}, err
	}
	at, err := time.Parse(time.RFC3339Nano, found.Timestamp)
	if err != nil {
		return Quote{}, fmt.Errorf("%w: tiingo: timestamp %q for %s is not a time", ErrBadResponse, found.Timestamp, symbol)
	}
	return Quote{Symbol: symbol, Price: p, At: at}, nil
}
