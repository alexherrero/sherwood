package prices

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/shopspring/decimal"

	"github.com/alexherrero/sherwood/internal/clock"
	"github.com/alexherrero/sherwood/internal/coins"
	"github.com/alexherrero/sherwood/internal/config"
	"github.com/alexherrero/sherwood/internal/money"
	"github.com/alexherrero/sherwood/internal/store"
)

// Crypto prices. Both free sources price every coin on the allowed list in
// US dollars around the clock (see package coins for the coverage and its
// sources):
//
//   - Tiingo's crypto prices endpoint, /tiingo/crypto/prices, gives a
//     coin's bars at a resample frequency (1day, 30min, 1min and so on):
//     its current price is the close of its latest one-minute bar, and its
//     daily bar is the UTC calendar day.
//   - Twelve Data's quote and time_series endpoints take a coin as its pair,
//     such as BTC/USD; asked in UTC, its daily bar is the UTC calendar day
//     too.
//
// A coin's daily bar is dated by its UTC day, stored as that date, every
// day of the week: the bars a coin's rules read, and the back-test's daily
// closes at 00:00 UTC.

// tiingoCryptoQuoteWindow is how far back a current-price request asks for
// one-minute bars: enough to find the latest even after a quiet spell.
const tiingoCryptoQuoteWindow = time.Hour

// tiingoCrypto is one ticker's answer from Tiingo's crypto prices endpoint.
type tiingoCrypto struct {
	Ticker        string            `json:"ticker"`
	BaseCurrency  string            `json:"baseCurrency"`
	QuoteCurrency string            `json:"quoteCurrency"`
	PriceData     []tiingoCryptoBar `json:"priceData"`
}

// tiingoCryptoBar is one bar. date is the bar's start, in UTC.
type tiingoCryptoBar struct {
	Date   string      `json:"date"`
	Open   json.Number `json:"open"`
	High   json.Number `json:"high"`
	Low    json.Number `json:"low"`
	Close  json.Number `json:"close"`
	Volume json.Number `json:"volume"`
}

// IntradayBar is one intraday bar of a coin: its start, in UTC, and its
// prices in dollars.
type IntradayBar struct {
	Symbol string
	At     time.Time
	Open   decimal.Decimal
	High   decimal.Decimal
	Low    decimal.Decimal
	Close  decimal.Decimal
}

// tiingoCryptoGet asks Tiingo's crypto prices endpoint for one coin.
func (t *Tiingo) tiingoCryptoGet(ctx context.Context, c coins.Coin, q url.Values) ([]byte, error) {
	if t.Token.IsZero() || t.Token.Reveal() == "" {
		return nil, fmt.Errorf("tiingo: no API token configured (prices.tiingo_token)")
	}
	base := t.BaseURL
	if base == "" {
		base = TiingoBaseURL
	}
	q.Set("tickers", c.TiingoTicker)
	u := strings.TrimRight(base, "/") + "/tiingo/crypto/prices?" + q.Encode()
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
		return nil, fmt.Errorf("%w: tiingo does not know %s", ErrNoData, c.Symbol())
	case status != http.StatusOK:
		return nil, fmt.Errorf("tiingo: HTTP status %d for %s", status, c.Symbol())
	}
	return body, nil
}

// cryptoDaily fetches a coin's daily bars, one per UTC day from from to to.
func (t *Tiingo) cryptoDaily(ctx context.Context, c coins.Coin, from, to time.Time) ([]Bar, error) {
	q := url.Values{}
	q.Set("startDate", utcDay(from))
	q.Set("endDate", utcDay(to))
	q.Set("resampleFreq", "1day")
	body, err := t.tiingoCryptoGet(ctx, c, q)
	if err != nil {
		return nil, err
	}
	bars, err := ParseTiingoCrypto(c.Symbol(), body)
	if err != nil {
		return nil, err
	}
	return dailyOf(c, bars, from, to)
}

// cryptoQuote is a coin's current price: the close of Tiingo's latest
// one-minute bar, at the end of that minute.
func (t *Tiingo) cryptoQuote(ctx context.Context, c coins.Coin) (Quote, error) {
	q := url.Values{}
	var c0 clock.Clock = clock.Real{}
	if t.Clock != nil {
		c0 = t.Clock
	}
	now := c0.Now().UTC()
	q.Set("startDate", now.Add(-tiingoCryptoQuoteWindow).Format(time.RFC3339))
	q.Set("resampleFreq", "1min")
	body, err := t.tiingoCryptoGet(ctx, c, q)
	if err != nil {
		return Quote{}, err
	}
	return ParseTiingoCryptoQuote(c.Symbol(), body)
}

// IntradayBars fetches a coin's bars at a resample frequency Tiingo names,
// such as 30min, from from to to: the history the intraday back-test reads
// (sherwood fetch-bars -crypto-interval).
func (t *Tiingo) IntradayBars(ctx context.Context, symbol, freq string, from, to time.Time) ([]IntradayBar, error) {
	c, ok := coins.Of(symbol)
	if !ok {
		return nil, fmt.Errorf("prices: %q is not a coin on the allowed list", symbol)
	}
	if !resampleText(freq) {
		return nil, fmt.Errorf("prices: %q is not a resample frequency such as 30min or 1hour", freq)
	}
	q := url.Values{}
	q.Set("startDate", utcDay(from))
	q.Set("endDate", utcDay(to))
	q.Set("resampleFreq", freq)
	body, err := t.tiingoCryptoGet(ctx, c, q)
	if err != nil {
		return nil, err
	}
	return ParseTiingoCrypto(symbol, body)
}

// resampleText reports whether s is a Tiingo resample frequency: a whole
// number of minutes, hours or days.
func resampleText(s string) bool {
	for _, unit := range []string{"min", "hour", "day"} {
		n, ok := strings.CutSuffix(s, unit)
		if ok && n != "" && len(n) <= 4 && strings.Trim(n, "0123456789") == "" && strings.TrimLeft(n, "0") != "" {
			return true
		}
	}
	return false
}

// ParseTiingoCrypto reads a Tiingo crypto prices answer: a JSON array with
// one object per ticker, each with its priceData bars. It returns the
// coin's bars oldest first.
func ParseTiingoCrypto(symbol string, body []byte) ([]IntradayBar, error) {
	c, ok := coins.Of(symbol)
	if !ok {
		return nil, fmt.Errorf("prices: %q is not a coin on the allowed list", symbol)
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	var rows []tiingoCrypto
	if err := dec.Decode(&rows); err != nil {
		return nil, fmt.Errorf("%w: tiingo: not a JSON array of crypto prices", ErrBadResponse)
	}
	if dec.More() {
		return nil, fmt.Errorf("%w: tiingo: trailing data after the crypto prices", ErrBadResponse)
	}
	var found *tiingoCrypto
	for i := range rows {
		if strings.EqualFold(rows[i].Ticker, c.TiingoTicker) {
			if found != nil {
				return nil, fmt.Errorf("%w: tiingo lists %s twice", ErrBadResponse, symbol)
			}
			found = &rows[i]
		}
	}
	if found == nil || len(found.PriceData) == 0 {
		return nil, fmt.Errorf("%w: tiingo has no prices for %s in the range", ErrNoData, symbol)
	}
	if !strings.EqualFold(found.QuoteCurrency, "usd") {
		return nil, fmt.Errorf("%w: tiingo priced %s in %q, not US dollars", ErrBadResponse, symbol, found.QuoteCurrency)
	}
	out := make([]IntradayBar, len(found.PriceData))
	for i, r := range found.PriceData {
		at, err := time.Parse(time.RFC3339Nano, r.Date)
		if err != nil {
			return nil, fmt.Errorf("%w: tiingo: bar %d has date %q", ErrBadResponse, i, r.Date)
		}
		b := IntradayBar{Symbol: symbol, At: at.UTC()}
		for _, f := range []struct {
			name string
			text json.Number
			to   *decimal.Decimal
		}{{"open", r.Open, &b.Open}, {"high", r.High, &b.High}, {"low", r.Low, &b.Low}, {"close", r.Close, &b.Close}} {
			if *f.to, err = parseNumber(f.name, f.text.String()); err != nil {
				return nil, err
			}
			if !f.to.IsPositive() {
				return nil, fmt.Errorf("%w: tiingo: %s %s is zero", ErrBadResponse, symbol, f.name)
			}
		}
		if i > 0 && !b.At.After(out[i-1].At) {
			return nil, fmt.Errorf("%w: tiingo: bars are not in time order", ErrBadResponse)
		}
		out[i] = b
	}
	return out, nil
}

// ParseTiingoCryptoQuote reads a coin's current price from a Tiingo crypto
// prices answer at one-minute bars: the latest bar's close, at the end of
// its minute.
func ParseTiingoCryptoQuote(symbol string, body []byte) (Quote, error) {
	bars, err := ParseTiingoCrypto(symbol, body)
	if err != nil {
		return Quote{}, err
	}
	last := bars[len(bars)-1]
	p, err := coins.RoundPrice(symbol, last.Close)
	if err != nil {
		return Quote{}, fmt.Errorf("%w: tiingo close for %s: %w", ErrBadResponse, symbol, err)
	}
	return Quote{Symbol: symbol, Price: p, At: last.At.Add(time.Minute)}, nil
}

// dailyOf turns a coin's bars at one day into daily bars dated by their UTC
// day, keeping the days from from to to.
func dailyOf(c coins.Coin, bars []IntradayBar, from, to time.Time) ([]Bar, error) {
	lo, hi := utcDay(from), utcDay(to)
	var out []Bar
	for _, b := range bars {
		if !b.At.Equal(b.At.Truncate(24 * time.Hour)) {
			return nil, fmt.Errorf("%w: a daily bar for %s starts at %s, not 00:00 UTC", ErrBadResponse, c.Symbol(), b.At.Format(time.RFC3339))
		}
		day := b.At.Format(clock.DateLayout)
		if day < lo || day > hi {
			continue
		}
		d, err := parseDate(day)
		if err != nil {
			return nil, err
		}
		bar := Bar{Symbol: c.Symbol(), Date: d}
		for _, f := range []struct {
			v  decimal.Decimal
			to *money.Price
		}{{b.Open, &bar.Open}, {b.High, &bar.High}, {b.Low, &bar.Low}, {b.Close, &bar.Close}} {
			p, err := c.RoundPrice(f.v)
			if err != nil {
				return nil, fmt.Errorf("%w: %s: %w", ErrBadResponse, c.Symbol(), err)
			}
			*f.to = p
		}
		if err := bar.Check(); err != nil {
			return nil, err
		}
		out = append(out, bar)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("%w: no daily bar for %s from %s to %s", ErrNoData, c.Symbol(), lo, hi)
	}
	return out, nil
}

// utcDay is the calendar date of t's Eastern date, written as the UTC day
// it names: a coin's day is asked for by its date.
func utcDay(t time.Time) string { return t.In(clock.Eastern).Format(clock.DateLayout) }

// cryptoDaily fetches a coin's daily bars from Twelve Data, by UTC day.
func (t *TwelveData) cryptoDaily(ctx context.Context, c coins.Coin, from, to time.Time) ([]Bar, error) {
	q := url.Values{}
	q.Set("symbol", c.TwelveDataSymbol)
	q.Set("interval", "1day")
	q.Set("timezone", "UTC")
	q.Set("start_date", utcDay(from))
	// Twelve Data's end date is exclusive.
	q.Set("end_date", to.In(clock.Eastern).AddDate(0, 0, 1).Format(clock.DateLayout))
	q.Set("order", "asc")
	body, status, err := t.ask(ctx, "/time_series", q)
	if err != nil {
		return nil, err
	}
	bars, err := ParseTwelveDataCrypto(c.Symbol(), body)
	if err == nil && status != http.StatusOK {
		return nil, fmt.Errorf("twelvedata: HTTP status %d for %s", status, c.Symbol())
	}
	if err != nil {
		return nil, err
	}
	lo, hi := utcDay(from), utcDay(to)
	bars = slices.DeleteFunc(bars, func(b Bar) bool { return b.DateString() < lo || b.DateString() > hi })
	if len(bars) == 0 {
		return nil, fmt.Errorf("%w: no daily bar for %s from %s to %s", ErrNoData, c.Symbol(), lo, hi)
	}
	return bars, nil
}

// cryptoQuote fetches a coin's current price from Twelve Data's quote
// endpoint at a one-minute interval, asked as its pair.
func (t *TwelveData) cryptoQuote(ctx context.Context, c coins.Coin) (Quote, error) {
	q := url.Values{}
	q.Set("symbol", c.TwelveDataSymbol)
	q.Set("interval", "1min")
	body, status, err := t.ask(ctx, "/quote", q)
	if err != nil {
		return Quote{}, err
	}
	quote, err := ParseTwelveDataCryptoQuote(c.Symbol(), body)
	if err == nil && status != http.StatusOK {
		return Quote{}, fmt.Errorf("twelvedata: HTTP status %d for %s", status, c.Symbol())
	}
	return quote, err
}

// ask sends one GET to Twelve Data, spaced like every other request.
func (t *TwelveData) ask(ctx context.Context, path string, q url.Values) ([]byte, int, error) {
	if t.Key.IsZero() || t.Key.Reveal() == "" {
		return nil, 0, fmt.Errorf("twelvedata: no API key configured (prices.twelvedata_api_key)")
	}
	base := t.BaseURL
	if base == "" {
		base = TwelveDataBaseURL
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(base, "/")+path+"?"+q.Encode(), nil)
	if err != nil {
		return nil, 0, fmt.Errorf("twelvedata: building request: %s", redactedError(err))
	}
	req.Header.Set("Authorization", "apikey "+t.Key.Reveal())
	req.Header.Set("Accept", "application/json")
	if err := t.wait(ctx); err != nil {
		return nil, 0, err
	}
	status, body, err := get(defaultClient(t.Client), req, "twelvedata")
	return body, status, err
}

// ParseTwelveDataCrypto reads a Twelve Data daily time series for a coin,
// asked in UTC: each bar's datetime is its UTC day. A coin's volume may be
// left out; it is then zero. An error answer is read as ParseTwelveData
// reads one.
func ParseTwelveDataCrypto(symbol string, body []byte) ([]Bar, error) {
	c, ok := coins.Of(symbol)
	if !ok {
		return nil, fmt.Errorf("prices: %q is not a coin on the allowed list", symbol)
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	var s twelveDataSeries
	if err := dec.Decode(&s); err != nil || dec.More() || s.Status != "ok" || len(s.Values) == 0 {
		return ParseTwelveData(symbol, body) // its refusal, whichever it is
	}
	out := make([]Bar, len(s.Values))
	for i, v := range s.Values {
		d, err := parseDate(v.Datetime)
		if err != nil {
			return nil, err
		}
		b := Bar{Symbol: symbol, Date: d}
		for _, f := range []struct {
			name, text string
			to         *money.Price
		}{{"open", v.Open, &b.Open}, {"high", v.High, &b.High}, {"low", v.Low, &b.Low}, {"close", v.Close, &b.Close}} {
			n, err := parseNumber(f.name, f.text)
			if err != nil {
				return nil, err
			}
			if *f.to, err = c.RoundPrice(n); err != nil {
				return nil, fmt.Errorf("%w: %s: %w", ErrBadResponse, symbol, err)
			}
		}
		if v.Volume != "" {
			n, err := parseNumber("volume", v.Volume)
			if err != nil {
				return nil, err
			}
			b.Volume = n.IntPart()
		}
		if i > 0 && !b.Date.After(out[i-1].Date) {
			return nil, fmt.Errorf("%w: twelvedata: bars are not in date order", ErrBadResponse)
		}
		if err := b.Check(); err != nil {
			return nil, err
		}
		out[i] = b
	}
	return out, nil
}

// ParseTwelveDataCryptoQuote reads a coin's quote answer, which names the
// coin by its pair, such as BTC/USD.
func ParseTwelveDataCryptoQuote(symbol string, body []byte) (Quote, error) {
	c, ok := coins.Of(symbol)
	if !ok {
		return Quote{}, fmt.Errorf("prices: %q is not a coin on the allowed list", symbol)
	}
	return parseTwelveDataQuote(symbol, c.TwelveDataSymbol, body)
}

// CryptoDay is one UTC day's cross-check of the coins' daily bars.
type CryptoDay struct {
	// Date is the UTC day, as midnight Eastern of its date like every bar.
	Date          time.Time
	PrimarySource string
	CheckSource   string
	Tolerance     string
	Checks        []Check
}

// HaltSymbols lists the held coins whose sources disagreed.
func (d *CryptoDay) HaltSymbols() []string {
	var out []string
	for _, c := range d.Checks {
		if c.Halt {
			out = append(out, c.Symbol)
		}
	}
	return out
}

// Evidence describes the day's disagreements for a halt.
func (d *CryptoDay) Evidence() string {
	var parts []string
	for _, c := range d.Checks {
		if c.Halt {
			parts = append(parts, c.Symbol+": "+c.Detail)
		}
	}
	return "The price sources disagree on a held coin's daily bar for " + d.Date.Format(clock.DateLayout) +
		" (UTC): " + strings.Join(parts, "; ")
}

// FetchCryptoDay fetches each coin's daily bar for the UTC day date from
// both sources, cross-checks them, and records the bars and one
// crypto_checks row per coin; a check tried again replaces its rows. The
// primary source's history of HistoryDays days before is stored too, so
// the rules have their look-back. It returns an error before 00:00 UTC
// after the day, when the list names anything but a coin on the allowed
// list, or when the write fails; a source failing makes the coin missing.
func (f *Fetcher) FetchCryptoDay(ctx context.Context, date time.Time, list Stocks, tolerance config.Decimal) (*CryptoDay, error) {
	date = clock.DateOf(date)
	y, m, dd := date.Date()
	closes := time.Date(y, m, dd+1, 0, 0, 0, 0, time.UTC)
	now := f.Clock.Now()
	if now.Before(closes) {
		return nil, fmt.Errorf("%w: the UTC day %s closes at 00:00 UTC", ErrTooEarly, date.Format(clock.DateLayout))
	}
	tol, err := toleranceOf(tolerance)
	if err != nil {
		return nil, err
	}
	held := map[string]bool{}
	var symbols []string
	for i, l := range [][]string{list.Held, list.Watched} {
		for _, sym := range l {
			if _, ok := coins.Of(sym); !ok {
				return nil, fmt.Errorf("prices: %q is not a coin on the allowed list", sym)
			}
			if i == 0 {
				held[sym] = true
			}
			if !slices.Contains(symbols, sym) {
				symbols = append(symbols, sym)
			}
		}
	}
	slices.Sort(symbols)
	pName, cName := f.Primary.Name(), f.Check.Name()
	if pName == cName {
		return nil, fmt.Errorf("prices: the primary and cross-check sources are both %q", pName)
	}
	day := &CryptoDay{Date: date, PrimarySource: pName, CheckSource: cName, Tolerance: tolerance.String()}
	var keep []storedBar
	from := date.AddDate(0, 0, -f.HistoryDays)
	for _, sym := range symbols {
		pBars, pErr := f.Primary.DailyBars(ctx, sym, from, date)
		cBars, cErr := f.Check.DailyBars(ctx, sym, date, date)
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		pBar, cBar := barOn(pBars, sym, date, &pErr), barOn(cBars, sym, date, &cErr)
		if pErr == nil {
			for _, b := range pBars {
				keep = append(keep, storedBar{source: pName, Bar: b})
			}
		}
		if cErr == nil {
			keep = append(keep, storedBar{source: cName, Bar: *cBar})
		}
		c := Check{Symbol: sym, Held: held[sym]}
		switch {
		case pErr != nil || cErr != nil:
			c.Outcome = Missing
			var parts []string
			if pErr != nil {
				parts = append(parts, pName+": "+pErr.Error())
			}
			if cErr != nil {
				parts = append(parts, cName+": "+cErr.Error())
			}
			c.Detail = strings.Join(parts, "; ")
		default:
			if diff := compare(*pBar, *cBar, tol, pName, cName); diff != "" {
				c.Outcome, c.Detail, c.Halt = Disagreed, diff, c.Held
			} else {
				c.Outcome = Agreed
			}
		}
		day.Checks = append(day.Checks, c)
	}
	if err := writeCryptoDay(ctx, f.Store, day, keep, now); err != nil {
		return nil, err
	}
	if f.Log != nil {
		for _, c := range day.Checks {
			if c.Outcome != Agreed {
				f.Log.WarnContext(ctx, "coin's daily bar not usable", "trading_date", date.Format(clock.DateLayout),
					"symbol", c.Symbol, "halt_cause", haltText(c), "reason", c.Detail)
			}
		}
	}
	return day, nil
}

// barOn finds date's bar among bars, checking each is the coin's, in order
// and well formed; a problem is put in *err.
func barOn(bars []Bar, sym string, date time.Time, err *error) *Bar {
	if *err != nil {
		return nil
	}
	var found *Bar
	for i, b := range bars {
		switch {
		case b.Symbol != sym:
			*err = fmt.Errorf("%w: a bar for %q in the answer for %s", ErrBadResponse, b.Symbol, sym)
			return nil
		case i > 0 && !b.Date.After(bars[i-1].Date):
			*err = fmt.Errorf("%w: bars are not in date order", ErrBadResponse)
			return nil
		}
		if e := b.Check(); e != nil {
			*err = e
			return nil
		}
		if b.Date.Equal(date) {
			found = &bars[i]
		}
	}
	if found == nil {
		*err = fmt.Errorf("%w: no bar for %s", ErrNoData, date.Format(clock.DateLayout))
	}
	return found
}

// writeCryptoDay records a coin day's bars and checks in one transaction.
func writeCryptoDay(ctx context.Context, s *store.Store, d *CryptoDay, bars []storedBar, now time.Time) (err error) {
	tx, err := s.Writer().BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("prices: starting the write: %w", err)
	}
	defer func() {
		if err != nil {
			_ = tx.Rollback()
		}
	}()
	at := store.FormatTime(now)
	for _, b := range bars {
		if _, err = tx.ExecContext(ctx,
			`INSERT INTO price_bars (symbol, trading_date, source, open, high, low, close, volume, fetched_at)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
			 ON CONFLICT (symbol, trading_date, source) DO UPDATE SET
			     open = excluded.open, high = excluded.high, low = excluded.low, close = excluded.close,
			     volume = excluded.volume, fetched_at = excluded.fetched_at`,
			b.Symbol, b.DateString(), b.source, b.Open, b.High, b.Low, b.Close, b.Volume, at); err != nil {
			return fmt.Errorf("prices: storing %s %s from %s: %w", b.Symbol, b.DateString(), b.source, err)
		}
	}
	date := d.Date.Format(clock.DateLayout)
	for _, c := range d.Checks {
		if _, err = tx.ExecContext(ctx,
			`INSERT INTO crypto_checks (utc_date, symbol, primary_source, check_source, tolerance, held, outcome, halt, detail, checked_at)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			 ON CONFLICT (utc_date, symbol) DO UPDATE SET
			     primary_source = excluded.primary_source, check_source = excluded.check_source,
			     tolerance = excluded.tolerance, held = excluded.held, outcome = excluded.outcome,
			     halt = excluded.halt, detail = excluded.detail, checked_at = excluded.checked_at`,
			date, c.Symbol, d.PrimarySource, d.CheckSource, d.Tolerance, boolInt(c.Held), string(c.Outcome),
			boolInt(c.Halt), c.Detail, at); err != nil {
			return fmt.Errorf("prices: recording %s %s: %w", date, c.Symbol, err)
		}
	}
	if err = tx.Commit(); err != nil {
		return fmt.Errorf("prices: committing %s: %w", date, err)
	}
	return nil
}
