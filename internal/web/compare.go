package web

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/shopspring/decimal"

	"github.com/alexherrero/sherwood/internal/books"
	"github.com/alexherrero/sherwood/internal/holdings"
	"github.com/alexherrero/sherwood/internal/limits"
	"github.com/alexherrero/sherwood/internal/money"
)

// Home compares the strategies by the values their books were recorded at
// after each run (books.RecordValues), and each strategy has a page of its
// own under strategiesPath, which lists them all.
const strategiesPath = "/strategies"

// compareRanges are the comparison chart's ranges; the last, All, has no
// limit. The default is compareDefault.
var compareRanges = slices.Concat(dayRanges, []stockRange{
	{key: "1m", name: "1M", months: -1},
	{key: "3m", name: "3M", months: -3},
	{key: "1y", name: "1Y", years: -1},
	{key: "all", name: "All"},
})

// compareDefault is the range shown when none is asked for: three months.
const compareDefault = "3m"

// compareRangeWords say each range in full, for the chart's text.
var compareRangeWords = map[string]string{"1d": "the latest trading day", "3d": "the past three trading days",
	"5d": "the past five trading days", "1m": "the past month",
	"3m": "the past three months", "1y": "the past year", "all": "the whole record"}

// compareRangeShort say each range beside a figure.
var compareRangeShort = map[string]string{"1d": "Latest day", "3d": "Past 3 days", "5d": "Past 5 days", "1m": "Past month",
	"3m": "Past 3 months", "1y": "Past year", "all": "Since the start"}

// compareRangeOf is the range asked for or last picked; anything else is the
// default.
func compareRangeOf(r *http.Request) stockRange {
	k := askedRange(r)
	var def stockRange
	for _, cr := range compareRanges {
		if cr.key == k {
			return cr
		}
		if cr.key == compareDefault {
			def = cr
		}
	}
	return def
}

// rangeLinks are the range segments for the page at base. Each names its
// range, the default's too, because an address without one opens on the range
// last picked.
func rangeLinks(base string, rg stockRange) []activityFilter {
	var out []activityFilter
	for _, cr := range compareRanges {
		out = append(out, activityFilter{Name: cr.name, Href: base + "?range=" + cr.key, Current: cr.key == rg.key})
	}
	return out
}

// since is the first date the range covers, counted back from end; the zero
// time for All.
func (sr stockRange) since(end time.Time) time.Time {
	if sr.key == "all" {
		return time.Time{}
	}
	return end.AddDate(sr.years, sr.months, sr.days)
}

// compareData is Home's comparison of the strategies: the chart and a card
// for each.
type compareData struct {
	// Recorded is false until a book value has been recorded.
	Recorded bool
	// AsOf is the newest trading date with a recorded value.
	AsOf   string
	Ranges []activityFilter
	// RangeWords says the selected range in full, such as "the past three
	// months".
	RangeWords string
	// RangeShort says it in a few words, such as "Past 3 months", and Account
	// is the whole account's change over it, as its line on the chart ends;
	// nil when the chart has no such line.
	RangeShort string
	Account    *pill
	// Chart is nil when the range holds fewer than two dates; NoChart then
	// says why.
	Chart     *linesView
	ChartText string
	NoChart   string
	// Strategies are the strategy file's strategies in its order, then any
	// other book with a recorded value.
	Strategies []strategyRow
	Unassigned *strategyRow
}

// accountLine names the line for the whole account, every book together.
const accountLine = "Account"

// strategyRow is one strategy's figures.
type strategyRow struct {
	Name string
	Href string
	// InFile is false for a book the strategy file no longer names.
	InFile bool
	// Crypto is true for a strategy that trades coins.
	Crypto bool
	Paused bool
	// Line is the class of the strategy's line on the chart, or "" when the
	// chart does not draw it; the row shows a sample of it.
	Line string
	// Valued is false when the strategy's newest record is skipped and what
	// it holds has no newer price; Why then says why. Value and the returns
	// are shown only when valued.
	Valued bool
	Why    string
	Value  string
	// At is when Value stood, such as "2:45 pm ET", while it uses prices from
	// during the day; "" when it is the value recorded at the checked closes.
	At string
	// Range is the return over the selected range, and Since the return
	// since the first recorded value; either is nil with no base to
	// measure from.
	Range *pill
	Since *pill
	// WorstDrop is the largest fall from a peak in the whole record, such
	// as "−12.3%".
	WorstDrop string
	Holdings  int
	// Cash is the book's cash now, or "" before any holdings are recorded.
	Cash string
	// MaxHoldings is the strategy's max_holdings in force; 0 for a book
	// the file does not name.
	MaxHoldings int
	// Trades counts the strategy's orders with a fill.
	Trades int
	// WinRate is the share of its sells with a known cost that made
	// money, such as "75%", or "None yet"; WinOf counts them, such as
	// "3 of 4 sells".
	WinRate, WinOf string

	// series is the book's valued records, one per date, and skips the
	// dates whose newest record was skipped.
	series []point
	skips  []time.Time
	// skippedOn is the date of the newest record when that one was skipped.
	skippedOn time.Time
	// yields are how the book has done at each of series, and chain measures
	// the next. stood are the records series came from, which say what
	// capital each counts.
	yields []books.Yield
	chain  books.Chain
	stood  []books.Value
	// Moved is true when capital moved after the first value, so the page
	// says the returns leave it out.
	Moved bool
}

// pill is a signed percentage, such as "+4.5%", "−1.3%" or "0.0%", with its
// direction as a delta class. The page adds a ▲ or ▼, and the sign says it
// too, so up and down never rely on color.
type pill struct {
	Text  string
	Class string
}

// point is one date's value of a book.
type point struct {
	date  time.Time
	value money.Money
}

// pillOf is value against base as a pill, or nil when base is not above
// zero.
func pillOf(value, base money.Money) *pill {
	pct := pctOf(value, base)
	if pct == "" {
		return nil
	}
	return &pill{Text: pct, Class: pctClass(pct)}
}

// compareIn reads the comparison inside tx over the range rg, its range
// links pointing at base.
func (s *Server) compareIn(ctx context.Context, tx *sql.Tx, rg stockRange, base string, shown map[string]storedClose) (compareData, error) {
	rows, end, err := s.strategyRows(ctx, tx, shown)
	if err != nil {
		return compareData{}, err
	}
	capital, err := books.ReadCapitalMoves(ctx, tx)
	if err != nil {
		return compareData{}, err
	}
	d := compareData{RangeWords: compareRangeWords[rg.key], RangeShort: compareRangeShort[rg.key], Ranges: rangeLinks(base, rg)}
	if end.IsZero() {
		d.Strategies = rows[:len(rows)-1]
		return d, nil
	}
	d.Recorded = true
	d.AsOf = day(end)
	from, say := rg.since(end), day
	total, series := totalSeries(rows), func(row *strategyRow) ([]point, []books.Yield) { return row.series, row.yields }
	evenOut(total, rows, capital)
	dates := datesOf(rows, from)
	d.NoChart = "Not enough values are recorded yet to draw " + d.RangeWords + ". Each evening run adds one."
	if rg.sessions > 0 {
		dl, err := s.dayLinesIn(ctx, tx, rg, namesOf(rows))
		if err != nil {
			return compareData{}, err
		}
		from, say, dates, total = time.Time{}, moment, dl.times, dl.total
		series = func(row *strategyRow) ([]point, []books.Yield) { return dl.books[row.Name], dl.yields[row.Name] }
		d.NoChart = noDayPrices
	}
	var lines []lineSeries
	var words []string
	if in := inRange(total, from); len(in) > 1 {
		if l, ok := lineOf(accountLine, in, plainYields(in), rg.sessions > 0); ok {
			l.Total = true
			d.Account = pillOf(in[len(in)-1].value, in[0].value)
			lines = append(lines, l)
			words = append(words, fmt.Sprintf("the whole account %s to %s", pctOf(in[len(in)-1].value, in[0].value), say(in[len(in)-1].date)))
		}
	}
	for i := range rows {
		row := &rows[i]
		all, yields := series(row)
		in := inRange(all, from)
		ys := yieldsOf(in, yields)
		// A return needs two values: one alone measures no time.
		if len(in) > 1 && row.Valued {
			row.Range = yieldPill(ys)
		}
		if row.Name == holdings.Unassigned {
			continue
		}
		if l, ok := lineOf(row.Name, in, ys, rg.sessions > 0); ok {
			lines = append(lines, l)
			words = append(words, fmt.Sprintf("%s %s to %s", row.Name, yieldPct(ys), say(in[len(in)-1].date)))
		}
	}
	d.Strategies, d.Unassigned = rows[:len(rows)-1], &rows[len(rows)-1]
	c, ok := drawLinesOver(lines, dates, from, say)
	if rg.sessions > 0 {
		c, ok = drawLines(lines, dates, say)
	}
	if ok {
		d.Chart = &c
		for _, l := range c.Lines {
			for i := range d.Strategies {
				if d.Strategies[i].Name == l.Name {
					d.Strategies[i].Line = l.Class
				}
			}
		}
		d.ChartText = fmt.Sprintf("Chart of the whole account's and each strategy's value over %s, as a change from the start: %s.",
			d.RangeWords, strings.Join(words, "; "))
	}
	return d, nil
}

// namesOf is each row's name.
func namesOf(rows []strategyRow) []string {
	out := make([]string, len(rows))
	for i, row := range rows {
		out[i] = row.Name
	}
	return out
}

// totalSeries is the whole account's value on each date any book has a
// record: every book's newest value on or before that date, added up. A
// book with no record yet adds nothing, and a book with no record on a
// date, such as a stock book on a weekend a coin book ran, adds its last
// value. A date on which any book's newest record is skipped has no total:
// that book's worth is not known.
func totalSeries(rows []strategyRow) []point {
	var dates []time.Time
	for _, row := range rows {
		for _, p := range row.series {
			if !slices.ContainsFunc(dates, p.date.Equal) {
				dates = append(dates, p.date)
			}
		}
		for _, d := range row.skips {
			if !slices.ContainsFunc(dates, d.Equal) {
				dates = append(dates, d)
			}
		}
	}
	slices.SortFunc(dates, func(a, b time.Time) int { return a.Compare(b) })
	var out []point
	for _, d := range dates {
		sum, known := money.Money{}, true
		for _, row := range rows {
			var last *point
			for i := range row.series {
				if row.series[i].date.After(d) {
					break
				}
				last = &row.series[i]
			}
			for _, sk := range row.skips {
				if !sk.After(d) && (last == nil || !sk.Before(last.date)) {
					known = false
				}
			}
			if last != nil {
				sum = money.FromDecimal(sum.Decimal().Add(last.value.Decimal()))
			}
		}
		if known {
			out = append(out, point{date: d, value: sum})
		}
	}
	return out
}

// strategyRows reads every book's figures inside tx: the file's strategies,
// then any other book that holds something or was ever worth something, then
// the unassigned book, which is always last. end is the newest date with a recorded value, or
// zero when none is recorded.
func (s *Server) strategyRows(ctx context.Context, tx *sql.Tx, shown map[string]storedClose) ([]strategyRow, time.Time, error) {
	values, err := books.ReadValues(ctx, tx)
	if err != nil {
		return nil, time.Time{}, err
	}
	lims, err := limits.StrategiesInForce(ctx, tx, s.strategy)
	if err != nil {
		return nil, time.Time{}, err
	}
	moves, err := books.ReadCapitalMoves(ctx, tx)
	if err != nil {
		return nil, time.Time{}, err
	}
	paused, err := books.Paused(ctx, tx)
	if err != nil {
		return nil, time.Time{}, err
	}
	held, err := holdings.CurrentBooks(ctx, tx)
	hasBooks := err == nil
	if err != nil && !errors.Is(err, holdings.ErrNone) {
		return nil, time.Time{}, err
	}
	trades, wins, sells, err := tradeCounts(ctx, tx)
	if err != nil {
		return nil, time.Time{}, err
	}

	var names []string
	crypto := map[string]bool{}
	for _, def := range s.strategy.Strategies {
		names = append(names, def.Name)
		crypto[def.Name] = def.HoldsCrypto()
	}
	for _, v := range values {
		if v.Strategy != holdings.Unassigned && !slices.Contains(names, v.Strategy) {
			names = append(names, v.Strategy)
		}
	}
	names = append(names, holdings.Unassigned)

	var end time.Time
	rows := make([]strategyRow, 0, len(names))
	for _, name := range names {
		row := strategyRow{Name: name, Href: strategiesPath + "/" + url.PathEscape(name), Holdings: len(held.Holdings(name)),
			Trades: trades[name], Crypto: crypto[name]}
		row.WinRate, row.WinOf = winWords(wins[name], sells[name])
		if hasBooks {
			row.Cash = cents(held.CashOf(name))
		}
		if l, ok := lims[name]; ok {
			row.InFile, row.MaxHoldings = true, l.MaxHoldings
		}
		_, row.Paused = paused[name]
		// every is each value recorded, a date's earlier ones too.
		var every []books.Yield
		var latest *books.Value
		for j := range values {
			v := &values[j]
			if v.Strategy != name {
				continue
			}
			latest = v
			if v.Date.After(end) {
				end = v.Date
			}
			if v.Skipped != "" {
				if n := len(row.skips); n == 0 || !row.skips[n-1].Equal(v.Date) {
					row.skips = append(row.skips, v.Date)
				}
				continue
			}
			// A later run valuing the book again on the same date answers
			// that date's skip.
			if n := len(row.skips); n > 0 && row.skips[n-1].Equal(v.Date) {
				row.skips = row.skips[:n-1]
			}
			if n := len(row.series); n > 0 && row.series[n-1].date.Equal(v.Date) {
				row.replaceLast(*v, moves)
			} else {
				row.add(*v, moves)
			}
			every = append(every, row.yields[len(row.yields)-1])
		}
		switch {
		case latest == nil:
			row.Why = "No value recorded yet: the first comes after the next evening run."
		case latest.Skipped != "":
			row.skippedOn = latest.Date
			row.Why = "Not valued at the " + day(latest.Date) + " close: " + latest.Skipped + "."
		default:
			row.Valued = true
			row.Value = cents(latest.Value)
		}
		row.sinceStart()
		row.WorstDrop = dropWords(books.WorstDrop(every))
		// A strategy taken out of the file whose record was handed to another
		// one has nothing left to show.
		if !row.InFile && name != holdings.Unassigned && row.Holdings == 0 && held.CashOf(name).IsZero() &&
			len(row.skips) == 0 && firstPositive(row.series) == nil {
			continue
		}
		rows = append(rows, row)
	}
	s.revalue(rows, held, shown, moves)
	return rows, end, nil
}

// firstPositive is the points from the first value above zero, the base a
// return is measured from.
func firstPositive(ps []point) []point {
	for i, p := range ps {
		if p.value.IsPositive() {
			return ps[i:]
		}
	}
	return nil
}

// inRange is the points on or after from, starting at the first above zero.
func inRange(ps []point, from time.Time) []point {
	for i, p := range ps {
		if !p.date.Before(from) && p.value.IsPositive() {
			return ps[i:]
		}
	}
	return nil
}

// dropWords is a fall as a negative percentage to one place, or "0.0%".
func dropWords(d decimal.Decimal) string {
	p := d.Mul(hundred).Round(1)
	if !p.IsPositive() {
		return "0.0%"
	}
	return minus + p.StringFixed(1) + "%"
}

// winWords says a win rate, "75%" and "3 of 4 sells", or "None yet" with
// no sell counted.
func winWords(wins, sells int) (rate, of string) {
	if sells == 0 {
		return "None yet", "No closed trades"
	}
	unit := " sells"
	if sells == 1 {
		unit = " sell"
	}
	// To the nearest whole percent, halves up.
	return strconv.Itoa((wins*200+sells)/(2*sells)) + "%", strconv.Itoa(wins) + " of " + strconv.Itoa(sells) + unit
}

// tradeCounts counts, by strategy, the orders with a fill, and the sell
// orders whose fills all have a known cost (orders.Fill.Cost) and how many
// of them sold above it: all their fills' value against all their shares'
// cost, so an order filled in parts counts once.
func tradeCounts(ctx context.Context, tx *sql.Tx) (trades, wins, sells map[string]int, err error) {
	trades, wins, sells = map[string]int{}, map[string]int{}, map[string]int{}
	rows, err := tx.QueryContext(ctx, `SELECT o.strategy, count(DISTINCT o.id) FROM orders AS o
		JOIN fills AS f ON f.order_id = o.id GROUP BY o.strategy`)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("web: counting trades: %w", err)
	}
	for rows.Next() {
		var name string
		var n int
		if err := rows.Scan(&name, &n); err != nil {
			_ = rows.Close()
			return nil, nil, nil, fmt.Errorf("web: counting trades: %w", err)
		}
		trades[name] = n
	}
	if err := rows.Close(); err != nil {
		return nil, nil, nil, fmt.Errorf("web: counting trades: %w", err)
	}
	rows, err = tx.QueryContext(ctx, `SELECT o.id, o.strategy, f.value, f.quantity, f.cost FROM orders AS o
		JOIN fills AS f ON f.order_id = o.id WHERE o.side = 'sell'
		AND NOT EXISTS (SELECT 1 FROM fills AS g WHERE g.order_id = o.id AND g.cost IS NULL)
		ORDER BY o.id, f.id`)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("web: counting wins: %w", err)
	}
	defer func() { _ = rows.Close() }()
	type sale struct {
		id          int64
		strategy    string
		value, cost decimal.Decimal
	}
	var sales []*sale
	for rows.Next() {
		var s sale
		var value, cost money.Money
		var qty money.Quantity
		if err := rows.Scan(&s.id, &s.strategy, &value, &qty, &cost); err != nil {
			return nil, nil, nil, fmt.Errorf("web: counting wins: %w", err)
		}
		if n := len(sales); n == 0 || sales[n-1].id != s.id {
			sales = append(sales, &s)
		}
		last := sales[len(sales)-1]
		last.value = last.value.Add(value.Decimal())
		last.cost = last.cost.Add(cost.Decimal().Mul(qty.Decimal()))
	}
	if err := rows.Err(); err != nil {
		return nil, nil, nil, fmt.Errorf("web: counting wins: %w", err)
	}
	for _, s := range sales {
		sells[s.strategy]++
		if s.value.GreaterThan(s.cost) {
			wins[s.strategy]++
		}
	}
	return trades, wins, sells, nil
}

// datesOf lists every date on or after from with a value of any book, in
// order: the chart's x axis.
func datesOf(rows []strategyRow, from time.Time) []time.Time {
	var out []time.Time
	for _, row := range rows {
		for _, p := range row.series {
			if !p.date.Before(from) && !slices.ContainsFunc(out, p.date.Equal) {
				out = append(out, p.date)
			}
		}
	}
	slices.SortFunc(out, func(a, b time.Time) int { return a.Compare(b) })
	return out
}

// lineOf is a strategy's points as basis points of return from the first
// (ys, from yieldsOf), for drawLines, its moves in words as dollars when
// asked; false with fewer than two points.
func lineOf(name string, ps []point, ys []books.Yield, inDollars bool) (lineSeries, bool) {
	if len(ps) < 2 {
		return lineSeries{}, false
	}
	l := lineSeries{Name: name}
	for i, p := range ps {
		base := ys[i].Base.Decimal()
		bp := ys[i].Value.Decimal().Sub(base).Mul(decimal.NewFromInt(10000)).Div(base).Round(0).IntPart()
		lp := linePoint{date: p.date, bp: bp, value: cents(p.value)}
		if inDollars {
			lp.move = moveWords(p.value, ys[i].Put)
		}
		l.points = append(l.points, lp)
	}
	return l, true
}
