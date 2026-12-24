package prices

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"time"

	"github.com/shopspring/decimal"

	"github.com/alexherrero/sherwood/internal/coins"
	"github.com/alexherrero/sherwood/internal/money"
)

// DayBar is how long each of DayPrices' bars lasts.
const DayBar = 5 * time.Minute

// DayPrice is the last price in one five-minute bar, and when the bar began,
// in UTC. The newest bar may still be forming.
type DayPrice struct {
	Start time.Time
	Price money.Price
}

// twelveDataTime is how Twelve Data writes a bar's start.
const twelveDataTime = "2006-01-02 15:04:05"

// DayPrices fetches the stock's or coin's five-minute prices from from until
// now, oldest first. One request brings them all, for one credit. The free
// plan gives US stocks in real time during the regular session only, so a
// stock's bars run from 09:30 to 16:00 ET. They are for showing: one source
// gives them, so nothing that trades may read them.
func (t *TwelveData) DayPrices(ctx context.Context, symbol string, from time.Time) ([]DayPrice, error) {
	if err := CheckSymbol(symbol); err != nil {
		return nil, err
	}
	asked := symbol
	if c, ok := coins.Of(symbol); ok {
		asked = c.TwelveDataSymbol
	}
	q := url.Values{}
	q.Set("symbol", asked)
	q.Set("interval", "5min")
	q.Set("timezone", "UTC")
	q.Set("start_date", from.UTC().Format(twelveDataTime))
	q.Set("order", "asc")
	body, status, err := t.ask(ctx, "/time_series", q)
	if err != nil {
		return nil, err
	}
	out, err := ParseTwelveDataDay(symbol, body)
	if err == nil && status != http.StatusOK {
		return nil, fmt.Errorf("twelvedata: HTTP status %d for %s", status, symbol)
	}
	return out, err
}

// ParseTwelveDataDay reads a five-minute time series asked for in UTC and in
// ascending order. An error answer is read as ParseTwelveData reads one.
func ParseTwelveDataDay(symbol string, body []byte) ([]DayPrice, error) {
	dec := json.NewDecoder(bytes.NewReader(body))
	var s twelveDataSeries
	if err := dec.Decode(&s); err != nil || dec.More() || s.Status != "ok" || len(s.Values) == 0 {
		_, err := ParseTwelveData(symbol, body)
		if err == nil {
			err = fmt.Errorf("%w: twelvedata: not a time series", ErrBadResponse)
		}
		return nil, err
	}
	out := make([]DayPrice, len(s.Values))
	for i, v := range s.Values {
		at, err := time.Parse(twelveDataTime, v.Datetime)
		if err != nil {
			return nil, fmt.Errorf("%w: twelvedata: a bar's time is not a date and time", ErrBadResponse)
		}
		if i > 0 && !at.After(out[i-1].Start) {
			return nil, fmt.Errorf("%w: twelvedata: bars are not in time order", ErrBadResponse)
		}
		d, err := parseNumber("close", v.Close)
		if err != nil {
			return nil, err
		}
		if !d.IsPositive() {
			return nil, fmt.Errorf("%w: twelvedata: a price for %s is zero", ErrBadResponse, symbol)
		}
		p, err := toPrice("close", d, decimal.NewFromInt(1))
		if err != nil {
			return nil, err
		}
		out[i] = DayPrice{Start: at, Price: p}
	}
	return out, nil
}
