package web

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"sort"
	"time"

	"github.com/alexherrero/sherwood/internal/books"
	"github.com/alexherrero/sherwood/internal/clock"
	"github.com/alexherrero/sherwood/internal/coins"
	"github.com/alexherrero/sherwood/internal/holdings"
	"github.com/alexherrero/sherwood/internal/intraday"
	"github.com/alexherrero/sherwood/internal/money"
	"github.com/alexherrero/sherwood/internal/store"
)

// During the day the pages show what things are worth now, from the prices
// package intraday keeps: newer than the last checked close, from one source,
// and checked against nothing. They are used here to show a value and draw a
// line, and nowhere else: approvals, hand orders, the paper record and every
// job keep to the checked closes. Once the evening run stores the day's
// checked closes, the pages show those again.

// dayRanges are the charts' ranges drawn from prices during the day.
var dayRanges = []stockRange{
	{key: "1d", name: "1D", sessions: 1, step: 5 * time.Minute, coinStep: 15 * time.Minute},
	{key: "3d", name: "3D", sessions: 3, step: 15 * time.Minute, coinStep: time.Hour},
	{key: "5d", name: "5D", sessions: 5, step: 30 * time.Minute, coinStep: 2 * time.Hour},
}

// noDayPrices says why a short range has no chart yet.
const noDayPrices = "No prices from during the day are stored yet. They are fetched while the market is open, and shortly after you open this page."

// clockTime writes an instant's time of day, such as "2:45 pm ET".
func clockTime(t time.Time) string { return t.In(clock.Eastern).Format("3:04 pm") + " ET" }

// asOf writes the time figures stand for as of now: the time of day alone only
// when it is today's, else "4:00 pm ET on Fri 13 Nov".
func asOf(t, now time.Time) string {
	if clock.DateOf(t).Equal(clock.DateOf(now)) {
		return clockTime(t)
	}
	return clockTime(t) + " on " + t.In(clock.Eastern).Format("Mon 2 Jan")
}

// moment writes a point of a short range, such as "Tue 17 Nov, 2:45 pm ET".
func moment(t time.Time) string { return t.In(clock.Eastern).Format("Mon 2 Jan, 3:04 pm") + " ET" }

// viewed asks for prices during the day of what a page shows.
func (s *Server) viewed(symbols ...string) {
	if s.dayPrices != nil && len(symbols) > 0 {
		s.dayPrices.Viewed(symbols...)
	}
}

func symbolsOf(hs []holdings.Holding) []string {
	out := make([]string, len(hs))
	for i, h := range hs {
		out[i] = h.Symbol
	}
	return out
}

// current puts sym's price during the day on its last checked close c, when
// there is a newer one. c keeps the close's own date and source.
func (s *Server) current(ctx context.Context, tx *sql.Tx, sym string, c storedClose) (storedClose, error) {
	p, ok, err := intraday.Before(ctx, tx, sym, s.clock.Now())
	if err != nil || !ok {
		return c, err
	}
	date, before, start, err := s.dayOf(sym, p.At)
	if err != nil {
		return c, err
	}
	if !date.After(c.date) {
		return c, nil
	}
	checked := c.price
	c.price, c.at, c.day = p.Price, p.At, date
	// The day's change is measured from the close before that day. When that
	// day's close was never checked, the last price of it stands in.
	if c.date.Equal(before) {
		c.prev = sql.Null[money.Price]{V: checked, Valid: true}
		return c, nil
	}
	last, ok, err := intraday.Before(ctx, tx, sym, start)
	if err != nil {
		return c, err
	}
	if ok {
		if d, _, _, err := s.dayOf(sym, last.At); err != nil {
			return c, err
		} else if d.Equal(before) {
			c.prev = sql.Null[money.Price]{V: last.Price, Valid: true}
		}
	}
	return c, nil
}

// dayOf is the date a price at at belongs to, the trading date before it, and
// when that date's prices start. A coin's date is its UTC day, as its closes
// are recorded. at is the end of a bar, so an instant earlier decides.
func (s *Server) dayOf(sym string, at time.Time) (date, before, start time.Time, err error) {
	at = at.Add(-time.Second)
	if coins.IsSymbol(sym) {
		y, m, d := at.UTC().Date()
		date = time.Date(y, m, d, 0, 0, 0, 0, clock.Eastern)
		return date, clock.DateOf(date.AddDate(0, 0, -1)), time.Date(y, m, d, 0, 0, 0, 0, time.UTC), nil
	}
	date = clock.DateOf(at)
	if before, err = s.calendar.PreviousTradingDay(date); err != nil {
		return date, before, start, fmt.Errorf("web: %w", err)
	}
	return date, before, date, nil
}

// shownPrices is every current holding's price to show: its newest price
// during the day, else its latest checked close. A holding with no checked
// close is left out, as latestCloses leaves it.
func (s *Server) shownPrices(ctx context.Context, tx *sql.Tx) (map[string]storedClose, error) {
	out, err := latestCloses(ctx, tx)
	if err != nil {
		return nil, err
	}
	for sym, c := range out {
		if out[sym], err = s.current(ctx, tx, sym, c); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// oldestOf is the earliest time among the prices during the day that value
// hs, so a figure made of several never claims to be newer than it is; the
// zero time when every price is a checked close.
func oldestOf(hs []holdings.Holding, shown map[string]storedClose) time.Time {
	var out time.Time
	for _, h := range hs {
		if at := shown[h.Symbol].at; !at.IsZero() && (out.IsZero() || at.Before(out)) {
			out = at
		}
	}
	return out
}

// newestDay is the day a change of hs is of: the newest date any of them has a
// price from. A coin's date may be tomorrow's already; the change is then of
// today.
func newestDay(hs []holdings.Holding, shown map[string]storedClose, now time.Time) time.Time {
	var out time.Time
	for _, h := range hs {
		if d := shown[h.Symbol].day; d.After(out) {
			out = d
		}
	}
	if today := clock.DateOf(now); out.After(today) {
		return today
	}
	return out
}

// tradedSince is what the trades since the previous close add to what a book
// was worth at that close: what its buys cost less what its sells brought in,
// with the shares taken at that close out of today's count. With it a stock
// bought today counts from the price it was bought at, and one sold today up
// to the price it was sold at. book "" is every book.
func tradedSince(ctx context.Context, tx *sql.Tx, book string, hs []holdings.Holding, shown map[string]storedClose, newest time.Time) (money.Money, error) {
	var out money.Money
	if newest.IsZero() {
		return out, nil
	}
	rows, err := tx.QueryContext(ctx,
		`SELECT o.symbol, o.side, f.trading_date, f.filled_at, f.quantity, f.value, coalesce(f.fee, '0.00')
		 FROM fills AS f JOIN orders AS o ON o.id = f.order_id
		 WHERE (? = '' OR o.strategy = ?) AND f.trading_date >= ?`,
		book, book, store.FormatDate(newest.AddDate(0, 0, -14)))
	if err != nil {
		return out, fmt.Errorf("web: reading the day's trades: %w", err)
	}
	type trade struct {
		symbol, side, date, at string
		quantity               money.Quantity
		value, fee             money.Money
	}
	var all []trade
	for rows.Next() {
		var t trade
		if err := rows.Scan(&t.symbol, &t.side, &t.date, &t.at, &t.quantity, &t.value, &t.fee); err != nil {
			_ = rows.Close()
			return out, fmt.Errorf("web: reading the day's trades: %w", err)
		}
		all = append(all, t)
	}
	if err := rows.Close(); err != nil {
		return out, fmt.Errorf("web: reading the day's trades: %w", err)
	}
	for _, t := range all {
		c, held := shown[t.symbol]
		held = held && slices.ContainsFunc(hs, func(h holdings.Holding) bool { return h.Symbol == t.symbol })
		// The first day whose trades count: the price's own, or the one after
		// when the price is still the close the change is measured from.
		from := newest
		if held {
			if from = c.day; c.day.Before(newest) {
				from = c.day.AddDate(0, 0, 1)
			}
		}
		if coins.IsSymbol(t.symbol) {
			start := time.Date(from.Year(), from.Month(), from.Day(), 0, 0, 0, 0, time.UTC)
			if t.at < store.FormatTime(start) {
				continue
			}
		} else if t.date < store.FormatDate(from) {
			continue
		}
		var prev money.Price
		switch {
		case held && c.day.Before(newest):
			prev = c.price
		case held && !c.at.IsZero():
			if !c.prev.Valid {
				continue
			}
			prev = c.prev.V
		default:
			err := tx.QueryRowContext(ctx, `SELECT close FROM usable_bars WHERE symbol = ? AND trading_date < ? ORDER BY trading_date DESC LIMIT 1`,
				t.symbol, store.FormatDate(from)).Scan(&prev)
			if errors.Is(err, sql.ErrNoRows) {
				continue
			}
			if err != nil {
				return out, fmt.Errorf("web: reading closing prices: %w", err)
			}
		}
		if at := prev.Mul(t.quantity); t.side == "buy" {
			out = out.Add(t.value).Add(t.fee).Sub(at)
		} else {
			out = out.Add(at).Sub(t.value).Add(t.fee)
		}
	}
	return out, nil
}

// valueOf is the holdings at the shown prices plus cash; false when one has
// no price.
func valueOf(hs []holdings.Holding, cash money.Money, price func(sym string) (money.Price, bool)) (money.Money, bool) {
	for _, h := range hs {
		p, ok := price(h.Symbol)
		if !ok {
			return money.Money{}, false
		}
		cash = cash.Add(h.Value(p))
	}
	return cash, true
}

// revalue puts each row's worth now on it, and at the end of its line, while
// a holding has a price during the day. A row whose newest record was skipped
// is given a worth too, once everything it holds has a price from the skipped
// date or later: a book holding a coin is skipped every trading evening until
// the coin's day closes, and one that has since sold everything is its cash.
func (s *Server) revalue(rows []strategyRow, b holdings.Books, shown map[string]storedClose, moves books.CapitalMoves) {
	if !b.HasSet {
		return
	}
	var newest time.Time
	for _, h := range b.Set.Holdings {
		if at := shown[h.Symbol].at; at.After(newest) {
			newest = at
		}
	}
	for i := range rows {
		row := &rows[i]
		skipped := !row.Valued && !row.skippedOn.IsZero()
		if !skipped && (!row.Valued || newest.IsZero()) {
			continue
		}
		hs := b.Holdings(row.Name)
		v, ok := valueOf(hs, b.CashOf(row.Name), func(sym string) (money.Price, bool) {
			c, ok := shown[sym]
			return c.price, ok && (!skipped || !c.day.Before(row.skippedOn))
		})
		if !ok {
			continue
		}
		var date time.Time
		if !newest.IsZero() {
			date = clock.DateOf(newest)
		}
		if skipped {
			if date.Before(row.skippedOn) {
				date = row.skippedOn
			}
			row.Valued, row.Why = true, ""
			row.skips = slices.DeleteFunc(row.skips, date.Equal)
		}
		// The books as they stand now count every move made.
		now := books.Value{Strategy: row.Name, Date: date, At: s.clock.Now(), Value: v}
		if n := len(row.series); n > 0 && row.series[n-1].date.Before(date) {
			row.add(now, moves)
		} else if n > 0 {
			row.replaceLast(now, moves)
		}
		row.Value = cents(v)
		if at := oldestOf(hs, shown); !at.IsZero() {
			row.At = asOf(at, s.clock.Now())
		}
		row.sinceStart()
	}
}

// priced is a symbol's prices over a short range, oldest first: the prices
// during the day, with each checked close standing at the end of its day.
type priced []intraday.Price

// at is the newest price no later than t.
func (p priced) at(t time.Time) (money.Price, bool) {
	i := sort.Search(len(p), func(i int) bool { return p[i].At.After(t) })
	if i == 0 {
		return money.Price{}, false
	}
	return p[i-1].Price, true
}

// pricesSince reads sym's prices for a chart that starts at from. The closes
// reach further back, so the chart's first point has a price.
func (s *Server) pricesSince(ctx context.Context, tx *sql.Tx, sym string, from time.Time) (priced, error) {
	day, err := intraday.Since(ctx, tx, sym, from)
	if err != nil {
		return nil, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT trading_date, close FROM usable_bars WHERE symbol = ? AND trading_date >= ? ORDER BY trading_date`,
		sym, store.FormatDate(clock.DateOf(from.AddDate(0, 0, -14))))
	if err != nil {
		return nil, fmt.Errorf("web: reading closing prices: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out priced
	for rows.Next() {
		var text string
		var p intraday.Price
		if err := rows.Scan(&text, &p.Price); err != nil {
			return nil, fmt.Errorf("web: reading closing prices: %w", err)
		}
		date, err := time.ParseInLocation(clock.DateLayout, text, clock.Eastern)
		if err != nil {
			return nil, fmt.Errorf("web: reading closing prices: %w", err)
		}
		if coins.IsSymbol(sym) {
			p.At = time.Date(date.Year(), date.Month(), date.Day()+1, 0, 0, 0, 0, time.UTC)
		} else {
			ses, err := s.calendar.Session(date)
			if err != nil {
				return nil, fmt.Errorf("web: %w", err)
			}
			p.At = ses.Close
		}
		out = append(out, p)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("web: reading closing prices: %w", err)
	}
	// A price during the day at the very time of a checked close gives way
	// to it.
	for _, p := range day {
		if !slices.ContainsFunc(out, func(c intraday.Price) bool { return c.At.Equal(p.At) }) {
			out = append(out, p)
		}
	}
	slices.SortStableFunc(out, func(a, b intraday.Price) int { return a.At.Compare(b.At) })
	return out, nil
}

// grid is a short range's points in time for these symbols: the close before
// it starts, then every step of each session up to the newest price. Nights
// and weekends take no room. Coins alone have no sessions, so theirs is the
// last days around the clock. It is nil with no price during the day.
func (s *Server) grid(ctx context.Context, tx *sql.Tx, symbols []string, rg stockRange) ([]time.Time, error) {
	var newest, newestStock time.Time
	for _, sym := range symbols {
		p, ok, err := intraday.Before(ctx, tx, sym, s.clock.Now())
		if err != nil {
			return nil, err
		}
		if !ok {
			continue
		}
		if p.At.After(newest) {
			newest = p.At
		}
		if !coins.IsSymbol(sym) && p.At.After(newestStock) {
			newestStock = p.At
		}
	}
	if newest.IsZero() {
		return nil, nil
	}
	if newestStock.IsZero() {
		var out []time.Time
		for t := newest.Add(-time.Duration(rg.sessions) * 24 * time.Hour); t.Before(newest); t = t.Add(rg.coinStep) {
			out = append(out, t)
		}
		return append(out, newest), nil
	}
	ses, err := intraday.LatestSession(s.calendar, newestStock)
	if err != nil {
		return nil, err
	}
	all := []clock.Session{ses}
	for range rg.sessions {
		if ses, err = intraday.SessionBefore(s.calendar, ses); err != nil {
			return nil, err
		}
		all = append(all, ses)
	}
	slices.Reverse(all)
	out := []time.Time{all[0].Close}
	for _, ses := range all[1:] {
		for t := ses.Open.Add(rg.step); !t.After(ses.Close) && !t.After(newestStock); t = t.Add(rg.step) {
			out = append(out, t)
		}
	}
	if newestStock.After(out[len(out)-1]) {
		out = append(out, newestStock)
	}
	return out, nil
}

// dayLines is what the whole account and each book named were worth at each
// point of a short range, from the holdings and cash as they were at that
// moment. A moment at which something held has no price is left out of the
// lines it would belong to.
type dayLines struct {
	times []time.Time
	total []point
	books map[string][]point
	// yields are how each book has done at each of its points.
	yields map[string][]books.Yield
}

func (s *Server) dayLinesIn(ctx context.Context, tx *sql.Tx, rg stockRange, names []string) (dayLines, error) {
	d := dayLines{books: map[string][]point{}, yields: map[string][]books.Yield{}}
	set, err := holdings.Current(ctx, tx)
	if errors.Is(err, holdings.ErrNone) {
		return d, nil
	}
	if err != nil {
		return d, err
	}
	if d.times, err = s.grid(ctx, tx, symbolsOf(set.Holdings), rg); err != nil || len(d.times) == 0 {
		return d, err
	}
	from := d.times[0]
	changes, err := changesBetween(ctx, tx, from, d.times[len(d.times)-1])
	if err != nil {
		return d, err
	}
	capital, err := books.ReadCapitalMoves(ctx, tx)
	if err != nil {
		return d, err
	}
	known := map[string]priced{}
	given, chains := map[string]money.Money{}, map[string]*books.Chain{}
	for _, name := range names {
		chains[name] = &books.Chain{}
	}
	var b holdings.Books
	next := 0
	for i, t := range d.times {
		changed := i == 0
		for next < len(changes) && !changes[next].After(t) {
			next++
			changed = true
		}
		if changed {
			// The first point is a close, valued with what was held as the next
			// session opened: a paper fill is written down after the close.
			as := t
			if i == 0 && len(d.times) > 1 && d.times[1].Sub(t) > rg.coinStep {
				as = d.times[1].Add(-rg.step)
			}
			if b, err = booksAt(ctx, tx, as); err != nil {
				return d, err
			}
			for _, name := range names {
				given[name] = capital.Into(name, func(m books.CapitalMove) bool { return !m.Since.After(as) })
			}
			for _, h := range b.Set.Holdings {
				if _, ok := known[h.Symbol]; !ok {
					if known[h.Symbol], err = s.pricesSince(ctx, tx, h.Symbol, from); err != nil {
						return d, err
					}
				}
			}
		}
		if !b.HasSet && !b.HasCash {
			continue
		}
		price := func(sym string) (money.Price, bool) { return known[sym].at(t) }
		if v, ok := valueOf(b.Set.Holdings, b.Cash.Amount, price); ok {
			d.total = append(d.total, point{date: t, value: v})
		}
		for _, name := range names {
			if v, ok := valueOf(b.Holdings(name), b.CashOf(name), price); ok {
				d.books[name] = append(d.books[name], point{date: t, value: v})
				d.yields[name] = append(d.yields[name], chains[name].Add(v, given[name]))
			}
		}
	}
	return d, nil
}

// changesBetween lists the times holdings or cash were recorded after from
// and no later than to, in order.
func changesBetween(ctx context.Context, tx *sql.Tx, from, to time.Time) ([]time.Time, error) {
	a, z := store.FormatTime(from), store.FormatTime(to)
	rows, err := tx.QueryContext(ctx,
		`SELECT as_of FROM holding_snapshots WHERE as_of > ? AND as_of <= ?
		 UNION SELECT as_of FROM cash_snapshots WHERE as_of > ? AND as_of <= ? ORDER BY 1`, a, z, a, z)
	if err != nil {
		return nil, fmt.Errorf("web: reading when holdings changed: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []time.Time
	for rows.Next() {
		var text string
		if err := rows.Scan(&text); err != nil {
			return nil, fmt.Errorf("web: reading when holdings changed: %w", err)
		}
		t, err := store.ParseTime(text)
		if err != nil {
			return nil, fmt.Errorf("web: reading when holdings changed: %w", err)
		}
		out = append(out, t)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("web: reading when holdings changed: %w", err)
	}
	return out, nil
}

// booksAt is the books as they stood at t, empty before any were recorded.
func booksAt(ctx context.Context, tx *sql.Tx, t time.Time) (holdings.Books, error) {
	var set *holdings.Set
	var cash *holdings.Cash
	switch got, err := holdings.AsOf(ctx, tx, t); {
	case err == nil:
		set = &got
	case !errors.Is(err, holdings.ErrNone):
		return holdings.Books{}, err
	}
	switch got, err := holdings.CashAsOf(ctx, tx, t); {
	case err == nil:
		cash = &got
	case !errors.Is(err, holdings.ErrNone):
		return holdings.Books{}, err
	}
	return holdings.BooksOf(ctx, tx, set, cash)
}

// stockDay is one stock's or coin's own prices over a short range.
func (s *Server) stockDay(ctx context.Context, tx *sql.Tx, sym string, rg stockRange) ([]intraday.Price, error) {
	times, err := s.grid(ctx, tx, []string{sym}, rg)
	if err != nil || len(times) == 0 {
		return nil, err
	}
	all, err := s.pricesSince(ctx, tx, sym, times[0])
	if err != nil {
		return nil, err
	}
	var out []intraday.Price
	for _, t := range times {
		if p, ok := all.at(t); ok {
			out = append(out, intraday.Price{At: t, Price: p})
		}
	}
	return out, nil
}
