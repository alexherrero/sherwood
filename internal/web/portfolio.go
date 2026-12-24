package web

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/alexherrero/sherwood/internal/clock"
	"github.com/alexherrero/sherwood/internal/holdings"
	"github.com/alexherrero/sherwood/internal/limits"
	"github.com/alexherrero/sherwood/internal/money"
	"github.com/alexherrero/sherwood/internal/orders"
	"github.com/alexherrero/sherwood/internal/signals"
)

// portfolioData is what the Portfolio view shows. Every figure is text
// already formatted from the money types.
type portfolioData struct {
	// shown is every holding's price, read once for the whole page.
	shown map[string]storedClose

	// Imported is false until holdings have been recorded at least once.
	Imported bool
	// AsOf and Source say when the current holdings were read and where
	// they came from.
	AsOf   string
	Source string
	// Count is how many holdings the current set has; all of them are
	// listed, even past the limit.
	Count     int
	Limit     int
	OverLimit bool
	Holdings  []holdingView

	// HasCash is false until a cash reading has been recorded.
	HasCash    bool
	Cash       string
	CashAsOf   string
	CashSource string

	// Unpriced counts holdings with no checked closing price stored. While
	// any is unpriced, no total is shown, because it would be wrong.
	Unpriced int
	// Invested, Value and Gain total the priced holdings; Total adds cash.
	// Each is shown only when every holding is priced (and, for Total,
	// when cash is known).
	Invested string
	Value    string
	Gain     delta
	Total    string
	// At is when those figures stood, such as "2:45 pm ET", while they use
	// prices from during the day; "" at the checked closes.
	At string
	// DayChange is the holdings' change since the previous trading day's
	// closes, or nil when not every holding has both closes; DayWhy then
	// says why it is missing.
	DayChange *delta
	DayWhy    string
	// Day says which day DayChange is of: "Today", or a date such as
	// "Fri 13 Nov" while nothing has a price from today.
	Day string
	// AccountDay is the same change measured against Total, cash and all, so
	// it can stand beside it; nil when Total or DayChange is missing.
	AccountDay *delta

	// The rest is Portfolio's alone; Home reads only the summary above.

	// Show is "" for My Stocks and showIdeas for AI Ideas, and Segments the
	// switch between them.
	Show     string
	Segments []activityFilter
	// Watchlist lists the watched stocks not held, on My Stocks.
	Watchlist []watchView
	// Ideas is the research feed's candidates, on AI Ideas.
	Ideas *feedData

	// Book is the strategy My Stocks is narrowed to, or "" for all; the
	// summary and rows are then that book's alone. Books is the filter:
	// All, then each strategy. UnknownBook is a book asked for that does
	// not exist, shown as a notice over the whole portfolio.
	Book        string
	Books       []activityFilter
	UnknownBook string
}

// bookParam is My Stocks' strategy filter, as the query names it.
const bookParam = "book"

// showIdeas is Portfolio's AI Ideas segment, as the show parameter names it.
const showIdeas = "ideas"

// watchView is one row of the watchlist.
type watchView struct {
	Symbol string
	// Class is the symbol's asset-class tag, such as ETF, or "" for a stock.
	Class string
	Href  string
	// Waiting is true when an order for the stock awaits approval.
	Waiting bool
	// HasPrice is false until a close is stored for the stock.
	HasPrice bool
	Close    string
	// Checked is false when the close shown was not cross-checked.
	Checked bool
	// DayPct is the day's change as a signed percentage, or "" with no
	// earlier close.
	DayPct   string
	DayClass string
	Spark    *chartView
}

// holdingView is one row of the holdings list.
type holdingView struct {
	Symbol string
	// Class is the symbol's asset-class tag, such as ETF, or "" for a stock.
	Class       string
	Quantity    string
	AverageCost string
	Invested    string
	Opened      string
	// Priced is false when no checked closing price is stored for the
	// stock yet; then Close, CloseDate, Value and Gain are empty.
	Priced    bool
	Close     string
	CloseDate string
	Value     string
	Gain      delta
	// Suggestions are the rules' suggestions for the stock from its latest
	// rules run, one per strategy that holds it.
	Suggestions []suggestionView
	// Tag is the rules' suggestion in one word: Hold, Add, Trim or Sell
	// when every strategy agrees, Mixed when they differ, "" with none.
	Tag string
	// GainPct is Gain as a signed percentage, such as "+20.0%", and
	// PctClass its direction as the percentage shows it.
	GainPct  string
	PctClass string
	Href     string
	Spark    *chartView

	close      storedClose
	prevClosed bool
	prev       money.Price
}

// suggestionView is one strategy's suggestion for a holding.
type suggestionView struct {
	Strategy string
	// Words is the suggestion: Hold, Add, Trim or Sell.
	Words string
	// Reason is the rule's reason, or "" for a hold no rule decided.
	Reason string
	// Stop is the stop the strategy's stop rules give the holding, or "".
	Stop string
	// Date is the trading day of the rules run.
	Date string
	// stop is Stop as a price, for the Stock Detail chart's stop line.
	stop sql.Null[money.Price]
}

// suggestionWords says each suggestion as a word.
var suggestionWords = map[signals.Suggestion]string{
	signals.Hold:        "Hold",
	signals.SuggestAdd:  "Add",
	signals.SuggestTrim: "Trim",
	signals.SuggestSell: "Sell",
}

// sources says in words where a set of figures came from.
var sources = map[holdings.Source]string{
	holdings.SourceImport:    "imported from the broker",
	holdings.SourceFills:     "worked out from sherwood's own fills",
	holdings.SourceReconcile: "taken from the broker after a reconciliation",
	holdings.SourcePaper:     "deposited for paper trading",
	holdings.SourceDividend:  "raised by a dividend paid in cash",
}

// storedClose is a stock's latest checked closing price, and the source it
// came from that day.
type storedClose struct {
	price  money.Price
	date   time.Time
	source string
	// day is the date price belongs to: date, or a later one with at set.
	day time.Time
	// at is set when price is instead one from during the day, newer than the
	// close of date (see Server.current): when it stood, with the close of
	// the trading day before it in prev, if known.
	at   time.Time
	prev sql.Null[money.Price]
}

// dayLine is the day's change and the day it is of.
type dayLine struct {
	Day    string
	Change delta
}

// DayLine is the change Holdings shows by its total, nil when there is none.
func (d portfolioData) DayLine() *dayLine {
	switch {
	case d.AccountDay != nil:
		return &dayLine{d.Day, *d.AccountDay}
	case d.DayChange != nil:
		return &dayLine{d.Day, *d.DayChange}
	}
	return nil
}

// loadPortfolio reads Portfolio's data in one read transaction, so the
// holdings, cash and closing prices all come from the same moment.
func loadPortfolio(s *Server, r *http.Request) (any, error) {
	ctx := r.Context()
	tx, err := s.store.Reader().BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	d, err := s.portfolioIn(ctx, tx)
	if err != nil {
		return nil, err
	}
	if r.URL.Query().Get("show") == showIdeas {
		d.Show = showIdeas
	}
	if d.Segments, err = holdingsSegments(ctx, tx, d.Show); err != nil {
		return nil, err
	}
	if d.Show == showIdeas {
		f, err := s.feedIn(ctx, tx, r)
		if err != nil {
			return nil, err
		}
		d.Ideas = &f
		return d, nil
	}
	if d, err = s.narrow(ctx, tx, d, r.URL.Query().Get(bookParam)); err != nil {
		return nil, err
	}
	if err := sparklines(ctx, tx, d.Holdings); err != nil {
		return nil, err
	}
	if d.Book != "" {
		return d, nil
	}
	if d.Watchlist, err = s.watchRows(ctx, tx); err != nil {
		return nil, err
	}
	return d, nil
}

// sparklines draws each priced holding's sparkline.
func sparklines(ctx context.Context, tx *sql.Tx, hs []holdingView) error {
	for i := range hs {
		h := &hs[i]
		if !h.Priced {
			continue
		}
		var err error
		if h.Spark, err = sparkline(ctx, tx, h.close.source, h.Symbol, h.close.date); err != nil {
			return err
		}
	}
	return nil
}

// narrow sets My Stocks' strategy filter and, when name is a book, makes
// the summary and rows that book's alone: its holdings at their closes,
// its cash, and its strategy's max_holdings. Any other name leaves the
// whole portfolio, with a notice.
func (s *Server) narrow(ctx context.Context, tx *sql.Tx, d portfolioData, name string) (portfolioData, error) {
	b, err := holdings.CurrentBooks(ctx, tx)
	if errors.Is(err, holdings.ErrNone) {
		return d, nil
	}
	if err != nil {
		return portfolioData{}, err
	}
	lims, err := limits.StrategiesInForce(ctx, tx, s.strategy)
	if err != nil {
		return portfolioData{}, err
	}
	var names []string
	for _, def := range s.strategy.Strategies {
		names = append(names, def.Name)
	}
	for _, n := range b.Names() {
		if !slices.Contains(names, n) {
			names = append(names, n)
		}
	}
	if name != "" && !slices.Contains(names, name) {
		d.UnknownBook, name = name, ""
	}
	d.Books = []activityFilter{{Name: "All", Href: "/portfolio", Current: name == ""}}
	for _, n := range names {
		label := n
		if n == holdings.Unassigned {
			label = "Unassigned"
		}
		d.Books = append(d.Books, activityFilter{Name: label, Href: "/portfolio?" + bookParam + "=" + url.QueryEscape(n), Current: n == name})
	}
	if name == "" {
		return d, nil
	}
	nd := portfolioData{Imported: true, AsOf: d.AsOf, Source: d.Source, HasCash: d.HasCash, CashAsOf: d.CashAsOf,
		CashSource: d.CashSource, Limit: holdings.Limit, Show: d.Show, Segments: d.Segments, Book: name, Books: d.Books}
	if l, ok := lims[name]; ok {
		nd.Limit = l.MaxHoldings
	}
	var cash *money.Money
	if d.HasCash {
		c := b.CashOf(name)
		cash, nd.Cash = &c, cents(c)
	}
	if err := nd.summarize(ctx, tx, name, b.Holdings(name), cash, d.shown, s.clock.Now()); err != nil {
		return portfolioData{}, err
	}
	s.tagClasses(nd.Holdings)
	return nd, nil
}

// watchRows reads the watchlist in force, less the stocks held, each with
// its latest close, day's change and sparkline.
func (s *Server) watchRows(ctx context.Context, tx *sql.Tx) ([]watchView, error) {
	watch, err := limits.Watchlist(ctx, tx, s.strategy)
	if err != nil {
		return nil, err
	}
	held := map[string]bool{}
	rows, err := tx.QueryContext(ctx, `SELECT symbol FROM current_holdings`)
	if err != nil {
		return nil, fmt.Errorf("web: reading the held symbols: %w", err)
	}
	for rows.Next() {
		var sym string
		if err := rows.Scan(&sym); err != nil {
			_ = rows.Close()
			return nil, fmt.Errorf("web: reading the held symbols: %w", err)
		}
		held[sym] = true
	}
	if err := rows.Close(); err != nil {
		return nil, fmt.Errorf("web: reading the held symbols: %w", err)
	}
	var out []watchView
	for _, sym := range watch {
		if held[sym] {
			continue
		}
		v := watchView{Symbol: sym, Class: s.strategy.ClassOf(sym).Label(), Href: stockHref(sym, "")}
		var n int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM orders WHERE symbol = ? AND state = ?`,
			sym, string(orders.AwaitingApproval)).Scan(&n); err != nil {
			return nil, fmt.Errorf("web: counting waiting orders: %w", err)
		}
		v.Waiting = n > 0
		bar, checked, err := latestBar(ctx, tx, sym)
		if err != nil {
			return nil, err
		}
		if bar != nil {
			v.HasPrice, v.Checked = true, checked
			v.Close = dollars(bar.close.Money())
			prev, err := previousClose(ctx, tx, bar.primary, sym, bar.date)
			if err != nil {
				return nil, err
			}
			if prev != nil {
				v.DayPct = pctOf(bar.close.Money(), prev.Money())
				v.DayClass = pctClass(v.DayPct)
			}
			if v.Spark, err = sparkline(ctx, tx, bar.primary, sym, bar.date); err != nil {
				return nil, err
			}
		}
		out = append(out, v)
	}
	return out, nil
}

// portfolioIn reads the Portfolio view's data inside tx. Home's portfolio
// card reads its summary from here too, so the two never disagree.
func (s *Server) portfolioIn(ctx context.Context, tx *sql.Tx) (portfolioData, error) {

	d := portfolioData{Limit: holdings.Limit}
	cash, err := holdings.LatestCash(ctx, tx)
	switch {
	case errors.Is(err, holdings.ErrNone):
	case err != nil:
		return portfolioData{}, err
	default:
		d.HasCash = true
		d.Cash = cents(cash.Amount)
		d.CashAsOf = when(cash.AsOf)
		d.CashSource = sources[cash.Source]
	}

	set, err := holdings.Current(ctx, tx)
	if errors.Is(err, holdings.ErrNone) {
		return d, nil
	}
	if err != nil {
		return portfolioData{}, err
	}
	d.Imported = true
	d.AsOf = when(set.AsOf)
	d.Source = sources[set.Source]
	d.OverLimit = set.OverLimit
	var amount *money.Money
	if d.HasCash {
		amount = &cash.Amount
	}
	if d.shown, err = s.shownPrices(ctx, tx); err != nil {
		return portfolioData{}, err
	}
	s.viewed(symbolsOf(set.Holdings)...)
	if err := d.summarize(ctx, tx, "", set.Holdings, amount, d.shown, s.clock.Now()); err != nil {
		return portfolioData{}, err
	}
	s.tagClasses(d.Holdings)
	return d, nil
}

// tagClasses sets each row's asset-class tag from the strategy file.
func (s *Server) tagClasses(hs []holdingView) {
	for i := range hs {
		hs[i].Class = s.strategy.ClassOf(hs[i].Symbol).Label()
	}
}

// summarize fills d's holding rows and totals from hs at closes, the prices
// to show (Server.shownPrices), adding cash to the total when it is known. hs
// is the book's holdings, or everyone's with book "".
func (d *portfolioData) summarize(ctx context.Context, tx *sql.Tx, book string, hs []holdings.Holding, cash *money.Money,
	closes map[string]storedClose, now time.Time) error {
	d.Count = len(hs)
	suggestions, err := latestSuggestions(ctx, tx)
	if err != nil {
		return err
	}
	newest := newestDay(hs, closes, now)
	if d.Day = "Today"; !newest.Equal(clock.DateOf(now)) {
		d.Day = newest.Format("Mon 2 Jan")
	}
	before, err := tradedSince(ctx, tx, book, hs, closes, newest)
	if err != nil {
		return err
	}
	var invested, value money.Money
	allPrev := true
	for _, h := range hs {
		v := holdingView{
			Symbol:      h.Symbol,
			Quantity:    h.Quantity.String(),
			AverageCost: dollars(h.AverageCost),
			Invested:    cents(h.Cost()),
			Opened:      day(h.Opened),
			Suggestions: suggestions[h.Symbol],
			Tag:         tagOf(suggestions[h.Symbol]),
			Href:        stockHref(h.Symbol, ""),
		}
		invested = invested.Add(h.Cost())
		if c, ok := closes[h.Symbol]; ok {
			val := h.Value(c.price)
			value = value.Add(val)
			v.Priced = true
			v.Close = dollars(c.price.Money())
			v.CloseDate = day(c.date)
			v.Value = cents(val)
			v.Gain = gainOf(val, h.Cost())
			v.GainPct = pctOf(val, h.Cost())
			v.PctClass = pctClass(v.GainPct)
			v.close = c
			var prev *money.Price
			if c.day.Before(newest) {
				// No price from the day the change is of: it has not moved yet.
				prev = &c.price
			} else if c.at.IsZero() {
				if prev, err = previousClose(ctx, tx, c.source, h.Symbol, c.date); err != nil {
					return err
				}
			} else if c.prev.Valid {
				prev = &c.prev.V
			}
			if prev != nil {
				v.prevClosed, v.prev = true, *prev
				before = before.Add(h.Value(*prev))
			} else {
				allPrev = false
			}
		} else {
			d.Unpriced++
		}
		d.Holdings = append(d.Holdings, v)
	}
	if at := oldestOf(hs, closes); !at.IsZero() {
		d.At = asOf(at, now)
	}
	if d.Unpriced == 0 {
		d.Invested = cents(invested)
		d.Value = cents(value)
		d.Gain = gainOf(value, invested)
		if cash != nil {
			d.Total = cents(value.Add(*cash))
		}
		if allPrev && len(hs) > 0 {
			c := gainOf(value, before)
			d.DayChange = &c
			if cash != nil {
				a := gainOf(value.Add(*cash), before.Add(*cash))
				d.AccountDay = &a
			}
		} else if len(hs) > 0 {
			d.DayWhy = "Today's change is not shown until every holding has a close stored for the trading day before its latest."
		}
	}
	return nil
}

// tagOf words the strategies' suggestions for one holding as one tag.
func tagOf(sugs []suggestionView) string {
	if len(sugs) == 0 {
		return ""
	}
	for _, sg := range sugs[1:] {
		if sg.Words != sugs[0].Words {
			return "Mixed"
		}
	}
	return sugs[0].Words
}

// pctOf is value against base as a signed percentage to one place, such as
// "+20.0%", "−3.1%" or "0.0%", or "" when base is not above zero.
func pctOf(value, base money.Money) string {
	if !base.IsPositive() {
		return ""
	}
	p := value.Sub(base).Decimal().Div(base.Decimal()).Mul(hundred).Round(1)
	switch p.Sign() {
	case 1:
		return "+" + p.StringFixed(1) + "%"
	case -1:
		return minus + p.Abs().StringFixed(1) + "%"
	}
	return "0.0%"
}

// pctClass is a percentage's direction as a delta class, read from its
// sign: a change that rounds to 0.0% is flat.
func pctClass(pct string) string {
	switch {
	case strings.HasPrefix(pct, "+"):
		return "delta--up"
	case strings.HasPrefix(pct, minus):
		return "delta--down"
	}
	return "delta--flat"
}

// sparkDays is how many closes a sparkline draws.
const sparkDays = 30

// sparkline draws a stock's last sparkDays closes from source, up to and
// including date, or returns nil when fewer than two are stored.
func sparkline(ctx context.Context, tx *sql.Tx, source, sym string, date time.Time) (*chartView, error) {
	rows, err := tx.QueryContext(ctx,
		`SELECT close FROM price_bars WHERE source = ? AND symbol = ? AND trading_date <= ?
		 ORDER BY trading_date DESC LIMIT ?`,
		source, sym, date.Format(clock.DateLayout), sparkDays)
	if err != nil {
		return nil, fmt.Errorf("web: reading a sparkline: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var closes []money.Price
	for rows.Next() {
		var p money.Price
		if err := rows.Scan(&p); err != nil {
			return nil, fmt.Errorf("web: reading a sparkline: %w", err)
		}
		closes = append(closes, p)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("web: reading a sparkline: %w", err)
	}
	slices.Reverse(closes)
	c, ok := drawSparkline(closes)
	if !ok {
		return nil, nil
	}
	return &c, nil
}

// latestSuggestions reads, for each current holding, every strategy's
// suggestion from the newest rules run that made one for it, keyed by symbol.
// It reads current_holdings in the same transaction as the caller's
// holdings.Current, so both see the same set.
func latestSuggestions(ctx context.Context, tx *sql.Tx) (map[string][]suggestionView, error) {
	out := make(map[string][]suggestionView)
	rows, err := tx.QueryContext(ctx,
		`SELECT h.symbol, h.strategy, h.trading_date, h.suggestion, h.reason, h.stop FROM holding_suggestions AS h
		 WHERE h.symbol IN (SELECT symbol FROM current_holdings)
		   AND h.trading_date = (SELECT max(g.trading_date) FROM holding_suggestions AS g WHERE g.symbol = h.symbol)
		 ORDER BY h.symbol, h.strategy`)
	if err != nil {
		return nil, fmt.Errorf("web: reading suggestions: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var symbol, date, suggestion string
		var v suggestionView
		var stop sql.Null[money.Price]
		if err := rows.Scan(&symbol, &v.Strategy, &date, &suggestion, &v.Reason, &stop); err != nil {
			return nil, fmt.Errorf("web: reading suggestions: %w", err)
		}
		d, err := time.ParseInLocation(clock.DateLayout, date, clock.Eastern)
		if err != nil {
			return nil, fmt.Errorf("web: reading suggestions: %w", err)
		}
		v.Date = day(d)
		v.Words = suggestion
		if w, ok := suggestionWords[signals.Suggestion(suggestion)]; ok {
			v.Words = w
		}
		if stop.Valid {
			v.Stop = dollars(stop.V.Money())
			v.stop = stop
		}
		out[symbol] = append(out[symbol], v)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("web: reading suggestions: %w", err)
	}
	return out, nil
}

// latestCloses reads each current holding's newest closing price that the
// rules may use: from a day whose prices were complete, from the primary
// source, and with both sources agreeing. A stock with no such price is left
// out. It reads current_holdings in the same transaction as the caller's
// holdings.Current, so both see the same set.
func latestCloses(ctx context.Context, tx *sql.Tx) (map[string]storedClose, error) {
	out := make(map[string]storedClose)
	rows, err := tx.QueryContext(ctx, `SELECT DISTINCT symbol FROM current_holdings`)
	if err != nil {
		return nil, fmt.Errorf("web: reading the held symbols: %w", err)
	}
	var symbols []string
	for rows.Next() {
		var sym string
		if err := rows.Scan(&sym); err != nil {
			_ = rows.Close()
			return nil, fmt.Errorf("web: reading the held symbols: %w", err)
		}
		symbols = append(symbols, sym)
	}
	if err := rows.Close(); err != nil {
		return nil, fmt.Errorf("web: reading the held symbols: %w", err)
	}
	// Each symbol's newest close is read back from the end of the index. One
	// query for them all goes through every price stored, which grows daily.
	for _, sym := range symbols {
		var date string
		var c storedClose
		err := tx.QueryRowContext(ctx,
			`SELECT u.trading_date, u.close, coalesce(
			     (SELECT k.primary_source FROM crypto_checks AS k WHERE k.utc_date = u.trading_date AND k.symbol = u.symbol),
			     (SELECT d.primary_source FROM price_days AS d WHERE d.trading_date = u.trading_date AND u.symbol NOT GLOB 'CRYPTO:*'))
			 FROM usable_bars AS u WHERE u.symbol = ? ORDER BY u.trading_date DESC LIMIT 1`, sym).Scan(&date, &c.price, &c.source)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("web: reading closing prices: %w", err)
		}
		if c.date, err = time.ParseInLocation(clock.DateLayout, date, clock.Eastern); err != nil {
			return nil, fmt.Errorf("web: reading closing prices: %w", err)
		}
		c.day = c.date
		out[sym] = c
	}
	return out, nil
}
