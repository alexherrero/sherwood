package web

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"time"

	"github.com/alexherrero/sherwood/internal/clock"
	"github.com/alexherrero/sherwood/internal/coins"
	"github.com/alexherrero/sherwood/internal/config"
	"github.com/alexherrero/sherwood/internal/feed"
	"github.com/alexherrero/sherwood/internal/holdings"
	"github.com/alexherrero/sherwood/internal/limits"
	"github.com/alexherrero/sherwood/internal/money"
	"github.com/alexherrero/sherwood/internal/orders"
	"github.com/alexherrero/sherwood/internal/prices"
)

// stockPrefix starts every Stock Detail address: /stock/{symbol}.
const stockPrefix = "/stock/"

// stockOrders is how many of a stock's orders its page lists.
const stockOrders = 5

// errNotFound is what a view's load function returns when the page it was
// asked for does not exist; the view answers 404.
var errNotFound = errors.New("web: no such page")

// stockRange is one of the chart's ranges, counted back from the newest
// close it draws.
type stockRange struct {
	key, name           string
	years, months, days int

	// sessions is set on a short range, drawn from prices during the day: how
	// many trading days it covers, with a point every step, or every coinStep
	// when only coins are drawn.
	sessions       int
	step, coinStep time.Duration
}

var stockRanges = slices.Concat(dayRanges, []stockRange{
	{key: "1m", name: "1M", months: -1},
	{key: "3m", name: "3M", months: -3},
	{key: "1y", name: "1Y", years: -1},
})

// stockDefault is the range shown when none is asked for: a month.
const stockDefault = "1m"

// rangeWords say each range in full, for the chart's text alternative.
var rangeWords = map[string]string{"1d": "trading day", "3d": "three trading days",
	"5d": "five trading days", "1m": "month", "3m": "three months", "1y": "year"}

// sourceNames are the price sources as the page names them.
var sourceNames = map[string]string{"tiingo": "Tiingo", "twelvedata": "Twelve Data", "stooq": "Stooq"}

func sourceName(s string) string {
	if n, ok := sourceNames[s]; ok {
		return n
	}
	return s
}

// rangeOf is the range asked for or last picked; anything else is one month.
func rangeOf(r *http.Request) stockRange {
	k := askedRange(r)
	var def stockRange
	for _, sr := range stockRanges {
		if sr.key == k {
			return sr
		}
		if sr.key == stockDefault {
			def = sr
		}
	}
	return def
}

// stockData is what the Stock Detail view shows.
type stockData struct {
	Symbol string
	// Class is the symbol's asset-class tag, such as ETF, or "" for a stock.
	Class string

	// HasPrice is false when no close is stored for the stock at all.
	HasPrice  bool
	Close     string
	CloseDate string
	// At is when Close stood, such as "2:45 pm ET", while it is a price during
	// the day; "" when it is a daily close.
	At string
	// Checked is true when the close is a usable one: its day was complete
	// and the two sources agreed on it.
	Checked     bool
	Source      string
	CheckSource string
	// Change is the close against the previous trading day's, or nil when no
	// earlier close is stored.
	Change *delta

	Ranges []activityFilter
	// Chart is nil when the range holds fewer than two closes.
	Chart *chartView
	// ChartText says what the chart shows, for those who cannot see it.
	ChartText string
	// NoChart says why there is no chart.
	NoChart string

	Held     bool
	Position positionView
	// Orders are its newest orders, for any strategy, newest first.
	Orders []recentOrder
	// Waiting is how many buys of the stock wait for approval.
	Waiting int

	// Watched is true when the stock is on the watchlist; a stock not held
	// and not watched has a page because a strategy lists it.
	Watched bool
	// Research is the Dividends and Results cards, nil for a coin.
	Research *researchView
	// Case is the case for the stock on its figures, nil for a coin or a stock
	// with no close, and Tests how it does on each strategy that may buy it.
	Case  *stockCase
	Tests []*stockCase

	Suggestions []suggestionView
	// Note is the AI's latest note on a held stock, or its case for a
	// watched one, when the feed is fresh.
	Note      *feedItemView
	FeedStale bool
}

// positionView is the Your position card of a held stock.
type positionView struct {
	Shares      string
	AverageCost string
	Opened      string
	// Priced is false when the stock has no usable close, so it has no value.
	Priced bool
	Value  string
	Gain   delta
	// Share is the holding's part of the portfolio, such as "22.4%", or ""
	// when the portfolio's total cannot be worked out.
	Share string
	// Books are the strategy books holding the stock, unassigned last; the
	// figures above are their total.
	Books []bookLine
}

// bookLine is one strategy book's part of a position.
type bookLine struct {
	Name, Shares, AverageCost string
	Priced                    bool
	Value                     string
	Gain                      delta
	// Buy and Sell open the strategy's hand order form for the stock, on an
	// approval device for a strategy that takes hand orders; "" otherwise.
	Buy, Sell string

	strategy string
}

// storedBar is one stored close and the day's sources.
type storedBar struct {
	date          time.Time
	close         money.Price
	primary, chck string
}

// loadStock reads one stock's page in one read transaction. A stock that is
// neither held nor on the watchlist has no page.
func loadStock(s *Server, r *http.Request) (any, error) {
	ctx := r.Context()
	sym := r.PathValue("symbol")
	if !config.ValidAnySymbol(sym) {
		return nil, errNotFound
	}
	tx, err := s.store.Reader().BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	set, err := holdings.Current(ctx, tx)
	if err != nil && !errors.Is(err, holdings.ErrNone) {
		return nil, err
	}
	var held *holdings.Holding
	for i := range set.Holdings {
		if set.Holdings[i].Symbol == sym {
			held = &set.Holdings[i]
		}
	}
	watch, err := limits.Watchlist(ctx, tx, s.strategy)
	if err != nil {
		return nil, err
	}
	watched := slices.Contains(watch, sym)
	if held == nil && !watched && !s.inStrategy(sym) {
		return nil, errNotFound
	}

	s.viewed(sym)
	d := stockData{Symbol: sym, Class: s.strategy.ClassOf(sym).Label(), Held: held != nil, Watched: watched}
	rg := rangeOf(r)
	for _, sr := range stockRanges {
		d.Ranges = append(d.Ranges, activityFilter{Name: sr.name, Href: stockHref(sym, sr.key), Current: sr.key == rg.key})
	}

	if d.Suggestions, err = suggestionsFor(ctx, tx, sym); err != nil {
		return nil, err
	}
	bar, checked, err := latestBar(ctx, tx, sym)
	if err != nil {
		return nil, err
	}
	var shown *storedBar // bar, at its price during the day when there is one
	if bar != nil {
		shown = new(storedBar)
		*shown = *bar
		c, err := s.current(ctx, tx, sym, storedClose{price: bar.close, date: bar.date, source: bar.primary})
		if err != nil {
			return nil, err
		}
		shown.close = c.price
		d.HasPrice, d.Checked = true, checked
		d.Close = dollars(bar.close.Money())
		d.CloseDate = day(bar.date)
		d.Source, d.CheckSource = sourceName(bar.primary), sourceName(bar.chck)
		prev, err := previousClose(ctx, tx, bar.primary, sym, bar.date)
		if err != nil {
			return nil, err
		}
		if !c.at.IsZero() {
			d.Close, d.At, prev = dollars(c.price.Money()), asOf(c.at, s.clock.Now()), nil
			if c.prev.Valid {
				prev = &c.prev.V
			}
		}
		if prev != nil {
			g := gainOf(c.price.Money(), prev.Money())
			d.Change = &g
		}
		var closes []money.Price
		var times []string
		var dates []time.Time
		from := bar.date.AddDate(rg.years, rg.months, rg.days)
		if rg.sessions > 0 {
			d.NoChart = noDayPrices
			ps, err := s.stockDay(ctx, tx, sym, rg)
			if err != nil {
				return nil, err
			}
			for _, p := range ps {
				closes, times = append(closes, p.Price), append(times, moment(p.At))
			}
		} else {
			d.NoChart = "Not enough price history is stored yet to draw this range."
			hist, err := prices.History(ctx, tx, bar.primary, sym, from, bar.date)
			if err != nil {
				return nil, err
			}
			for _, b := range hist {
				closes, times, dates = append(closes, b.Close), append(times, day(b.Date)), append(dates, b.Date)
			}
			if !c.at.IsZero() {
				closes, times, dates = append(closes, c.price), append(times, moment(c.at)), append(dates, c.at)
			}
		}
		var refs []chartRef
		if held != nil {
			if cost, err := held.CostPrice(); err == nil {
				refs = append(refs, chartRef{Price: cost, Label: "Avg cost " + dollars(cost.Money()), Class: "chart-ref--cost"})
			}
		}
		if held != nil {
			if stop, ok := lowestStop(d.Suggestions); ok {
				refs = append(refs, chartRef{Price: stop, Label: "Stop " + dollars(stop.Money()), Class: "chart-ref--stop"})
			}
		}
		if rg.sessions > 0 && len(closes) > 0 {
			// Over a few days a level far from the prices would flatten them.
			lo, hi := slices.MinFunc(closes, money.Price.Cmp), slices.MaxFunc(closes, money.Price.Cmp)
			refs = slices.DeleteFunc(refs, func(r chartRef) bool { return r.Price.Cmp(lo) < 0 || r.Price.Cmp(hi) > 0 })
		}
		dc, ok := drawChartOver(closes, refs, dates, from)
		if rg.sessions > 0 {
			if dc, ok = drawChart(closes, refs); ok {
				dc.Axis = chartAxis{From: times[0], To: times[len(times)-1]}
			}
		}
		if ok {
			c := dc
			first, last := closes[0].Money(), closes[len(closes)-1].Money()
			move := pctOf
			if rg.sessions > 0 {
				move = moveWords
			}
			var worth, moves []string
			for _, p := range closes {
				worth, moves = append(worth, dollars(p.Money())), append(moves, move(p.Money(), first))
			}
			c.read(times, worth, moves)
			d.Chart = &c
			d.ChartText = fmt.Sprintf("Price chart for the past %s: %s on %s, %s on %s, %s.",
				rangeWords[rg.key], dollars(first), times[0], dollars(last), times[len(times)-1], gainOf(last, first).Text)
		}
	}

	if held != nil {
		if d.Position, err = s.positionOf(ctx, tx, *held, set, shown, checked); err != nil {
			return nil, err
		}
		if s.fromApprovalDevice(r) && !coins.IsSymbol(sym) {
			for i := range d.Position.Books {
				s.handLinks(&d.Position.Books[i], sym)
			}
		}
	}
	if !coins.IsSymbol(sym) {
		source, date := "", clock.DateOf(s.clock.Now())
		var closing *money.Price
		if bar != nil {
			source, date, closing = bar.primary, bar.date, &bar.close
		}
		if d.Research, err = researchOf(ctx, tx, sym, source, closing, date); err != nil {
			return nil, err
		}
		if d.Case, d.Tests, err = s.casesOf(ctx, tx, sym, watched); err != nil {
			return nil, err
		}
	}
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM orders WHERE symbol = ? AND state = ?`,
		sym, string(orders.AwaitingApproval)).Scan(&d.Waiting); err != nil {
		return nil, fmt.Errorf("web: counting waiting buys: %w", err)
	}
	recent, err := orders.RecentOf(ctx, tx, sym, stockOrders)
	if err != nil {
		return nil, err
	}
	if d.Orders, err = recentRows(ctx, tx, recent); err != nil {
		return nil, err
	}

	now := s.clock.Now()
	up, err := feed.LatestUpload(ctx, tx)
	if err != nil {
		return nil, err
	}
	d.FeedStale = up == nil || !feed.Fresh(up.At, now)
	var item *feed.Stored
	if held != nil {
		notes, err := feed.LatestNotes(ctx, tx, []string{sym})
		if err != nil {
			return nil, err
		}
		if n, ok := notes[sym]; ok {
			item = &n
		}
	} else {
		cands, err := feed.LatestCandidates(ctx, tx)
		if err != nil {
			return nil, err
		}
		for i := range cands {
			if cands[i].Symbol == sym {
				item = &cands[i]
				break
			}
		}
	}
	d.Note = freshItem(item, now)
	return d, nil
}

// PageTitle names the page after the stock.
func (d stockData) PageTitle() string { return d.Symbol }

// stockHref is a stock's page with a chart range; "" names none, and the page
// opens on the range last picked.
func stockHref(sym, rangeKey string) string {
	if rangeKey == "" {
		return stockPrefix + sym
	}
	return stockPrefix + sym + "?range=" + rangeKey
}

// latestBar reads the stock's newest usable close, and reports true. With no
// usable close it reads the primary source's newest stored one instead and
// reports false; with none at all it returns nil.
func latestBar(ctx context.Context, tx *sql.Tx, sym string) (*storedBar, bool, error) {
	for _, q := range []struct {
		query   string
		checked bool
	}{
		// A stock's day is checked in price_days, a coin's in crypto_checks.
		{`SELECT u.trading_date, u.close, coalesce(k.primary_source, d.primary_source), coalesce(k.check_source, d.check_source)
		  FROM usable_bars AS u
		  LEFT JOIN price_days AS d ON d.trading_date = u.trading_date AND u.symbol NOT GLOB 'CRYPTO:*'
		  LEFT JOIN crypto_checks AS k ON k.utc_date = u.trading_date AND k.symbol = u.symbol
		  WHERE u.symbol = ? AND coalesce(k.primary_source, d.primary_source) IS NOT NULL
		  ORDER BY u.trading_date DESC LIMIT 1`, true},
		{`SELECT b.trading_date, b.close, coalesce(k.primary_source, d.primary_source), coalesce(k.check_source, d.check_source)
		  FROM price_bars AS b
		  LEFT JOIN price_days AS d ON d.trading_date = b.trading_date AND b.symbol NOT GLOB 'CRYPTO:*'
		  LEFT JOIN crypto_checks AS k ON k.utc_date = b.trading_date AND k.symbol = b.symbol
		  WHERE b.symbol = ? AND b.source = coalesce(k.primary_source, d.primary_source)
		  ORDER BY b.trading_date DESC LIMIT 1`, false},
	} {
		var date string
		var b storedBar
		err := tx.QueryRowContext(ctx, q.query, sym).Scan(&date, &b.close, &b.primary, &b.chck)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, false, fmt.Errorf("web: reading the latest close: %w", err)
		}
		if b.date, err = time.ParseInLocation(clock.DateLayout, date, clock.Eastern); err != nil {
			return nil, false, fmt.Errorf("web: reading the latest close: %w", err)
		}
		return &b, q.checked, nil
	}
	return nil, false, nil
}

// previousClose reads the source's close for the stock on the trading day
// before date, or nil when none is stored.
func previousClose(ctx context.Context, tx *sql.Tx, source, sym string, date time.Time) (*money.Price, error) {
	var p money.Price
	err := tx.QueryRowContext(ctx,
		`SELECT close FROM price_bars WHERE source = ? AND symbol = ? AND trading_date < ?
		 ORDER BY trading_date DESC LIMIT 1`,
		source, sym, date.Format(clock.DateLayout)).Scan(&p)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("web: reading the previous close: %w", err)
	}
	return &p, nil
}

// suggestionsFor reads every strategy's suggestion for the stock from the
// newest rules run that made one for it.
func suggestionsFor(ctx context.Context, tx *sql.Tx, sym string) ([]suggestionView, error) {
	all, err := latestSuggestions(ctx, tx)
	if err != nil {
		return nil, err
	}
	return all[sym], nil
}

// lowestStop is the lowest stop the stock's suggestions name, the one that
// would act last.
func lowestStop(sugs []suggestionView) (money.Price, bool) {
	var low money.Price
	found := false
	for _, sg := range sugs {
		if !sg.stop.Valid {
			continue
		}
		if !found || sg.stop.V.Cmp(low) < 0 {
			low, found = sg.stop.V, true
		}
	}
	return low, found
}

// handLinks sets a book line's Buy and Sell links to its strategy's hand
// order form for sym, when the strategy takes hand orders.
func (s *Server) handLinks(line *bookLine, sym string) {
	if _, why := s.handDef(line.strategy); why != "" {
		return
	}
	base := strategiesPath + "/" + url.PathEscape(line.strategy) + "?" + handSymbolParam + "=" + url.QueryEscape(sym) + "&" + handSideParam + "="
	line.Buy, line.Sell = base+"buy#hand-order", base+"sell#hand-order"
}

// positionOf is the Your position card. The share of the portfolio is shown
// only when every holding has a usable close, as Portfolio's total is. bar
// carries the price to show, which during the day is not the close.
func (s *Server) positionOf(ctx context.Context, tx *sql.Tx, h holdings.Holding, set holdings.Set, bar *storedBar, checked bool) (positionView, error) {
	p := positionView{Shares: h.Quantity.String(), AverageCost: dollars(h.AverageCost), Opened: day(h.Opened)}
	bs, err := holdings.BooksOf(ctx, tx, &set, nil)
	if err != nil {
		return positionView{}, err
	}
	for _, name := range bs.Owners(h.Symbol) {
		bh, _ := bs.Find(name, h.Symbol)
		line := bookLine{Name: name, Shares: bh.Quantity.String(), AverageCost: dollars(bh.AverageCost), strategy: name}
		if name == holdings.Unassigned {
			line.Name = "Unassigned"
		}
		if bar != nil && checked {
			v := bh.Value(bar.close)
			line.Priced, line.Value, line.Gain = true, cents(v), gainOf(v, bh.Cost())
		}
		p.Books = append(p.Books, line)
	}
	if bar == nil || !checked {
		return p, nil
	}
	val := h.Value(bar.close)
	p.Priced = true
	p.Value = cents(val)
	p.Gain = gainOf(val, h.Cost())
	closes, err := s.shownPrices(ctx, tx)
	if err != nil {
		return positionView{}, err
	}
	var total money.Money
	for _, o := range set.Holdings {
		c, ok := closes[o.Symbol]
		if !ok {
			return p, nil
		}
		total = total.Add(o.Value(c.price))
	}
	if cash, err := holdings.LatestCash(ctx, tx); err == nil {
		total = total.Add(cash.Amount)
	} else if !errors.Is(err, holdings.ErrNone) {
		return positionView{}, err
	}
	if total.IsPositive() {
		p.Share = val.Decimal().Div(total.Decimal()).Mul(hundred).Round(1).StringFixed(1) + "%"
	}
	return p, nil
}

// inStrategy reports whether one of the strategies lists sym. Such a stock
// or coin has a page even when it is neither held nor on the watchlist.
func (s *Server) inStrategy(sym string) bool {
	for _, def := range s.strategy.Strategies {
		if slices.Contains(def.Stocks, sym) {
			return true
		}
	}
	return false
}
