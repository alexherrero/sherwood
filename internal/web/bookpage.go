package web

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"time"

	"github.com/alexherrero/sherwood/internal/holdings"
	"github.com/alexherrero/sherwood/internal/money"
	"github.com/alexherrero/sherwood/internal/orders"
)

// bookPageView is one strategy's page, under Holdings' Strategies.
var bookPageView = view{path: strategiesPath + "/{name}", name: "Strategy", content: "strategy", tab: "/portfolio",
	up: &backLink{Path: strategiesPath, Name: "Strategies"}, load: loadBookPage}

// recentOrders is how many of a strategy's orders its page lists.
const recentOrders = 10

// bookPage is what a strategy's page shows.
type bookPage struct {
	strategyRow
	// Unassigned is true on the unassigned book's page, which has no
	// limits and no orders of its own.
	Unassigned bool
	Ranges     []activityFilter
	RangeWords string
	// Chart is nil when the range holds fewer than two values.
	Chart     *chartView
	ChartText string
	// NoChart says why there is no chart.
	NoChart string
	// Holdings are the book's rows, as Portfolio shows them.
	Holdings []holdingView
	Count    int
	Limits   []strategyLimitView
	Orders   []recentOrder
	// FilterHref is Portfolio narrowed to this book.
	FilterHref string
	// Hand is the hand order card, shown on an approval device for a
	// strategy that takes hand orders; nil otherwise.
	Hand *handForm
	// Result is the last hand order's outcome, shown once.
	Result *notice
	// Action is the outcome of a tighten or resume on this page.
	Action *pushResult
	// PausedAt says when a paused strategy paused, and PausedWhy why.
	PausedAt, PausedWhy string
}

// PageTitle names the page after the strategy.
func (d bookPage) PageTitle() string {
	if d.Unassigned {
		return "Unassigned"
	}
	return d.Name
}

// loadBookPage reads one strategy's page in one read transaction. A name
// with no book, no strategy and no record is not found.
func loadBookPage(s *Server, r *http.Request) (any, error) {
	ctx := r.Context()
	name := r.PathValue("name")
	tx, err := s.store.Reader().BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	shown, err := s.shownPrices(ctx, tx)
	if err != nil {
		return nil, err
	}
	rows, end, err := s.strategyRows(ctx, tx, shown)
	if err != nil {
		return nil, err
	}
	var d bookPage
	found := false
	for _, row := range rows {
		if row.Name == name {
			d.strategyRow, found = row, true
		}
	}
	if !found {
		return nil, errNotFound
	}
	d.Unassigned = name == holdings.Unassigned
	d.FilterHref = "/portfolio?" + bookParam + "=" + url.QueryEscape(name)

	rg := compareRangeOf(r)
	d.RangeWords = compareRangeWords[rg.key]
	d.Ranges = rangeLinks(d.Href, rg)
	if !end.IsZero() {
		in, yields, say := inRange(d.series, rg.since(end)), d.yields, day
		d.NoChart = "Not enough values are recorded yet to draw " + d.RangeWords + ". Each evening run adds one."
		if rg.sessions > 0 {
			dl, err := s.dayLinesIn(ctx, tx, rg, []string{name})
			if err != nil {
				return nil, err
			}
			in, yields, say = inRange(dl.books[name], time.Time{}), dl.yields[name], moment
			d.NoChart = noDayPrices
		}
		ys := yieldsOf(in, yields)
		if len(in) > 1 && d.Valued {
			d.Range = yieldPill(ys)
		}
		// The line follows what the strategy made or lost, so money moved in or
		// out is no step in it.
		values := make([]money.Price, 0, len(in))
		for i := range in {
			pr, err := money.RoundPrice(drawnAt(ys, i))
			if err != nil {
				return nil, err
			}
			values = append(values, pr)
		}
		dates := make([]time.Time, len(in))
		for i, p := range in {
			dates[i] = p.date
		}
		c, ok := drawChartOver(values, nil, dates, rg.since(end))
		if rg.sessions > 0 {
			if c, ok = drawChart(values, nil); ok {
				c.Axis = chartAxis{From: say(dates[0]), To: say(dates[len(dates)-1])}
			}
		}
		if ok {
			var when, worth, changes []string
			for i, p := range in {
				made := pctOf(ys[i].Value, ys[i].Base)
				if rg.sessions > 0 {
					made = moveWords(p.value, ys[i].Put)
				}
				when, worth, changes = append(when, say(p.date)), append(worth, cents(p.value)), append(changes, made)
			}
			c.read(when, worth, changes)
			d.Chart = &c
			first, last := in[0], in[len(in)-1]
			d.ChartText = fmt.Sprintf("Chart of the book's value over %s: %s on %s, %s on %s, %s.", d.RangeWords,
				cents(first.value), say(first.date), cents(last.value), say(last.date), gainWords(ys))
		}
	}

	b, err := holdings.CurrentBooks(ctx, tx)
	if err != nil && !errors.Is(err, holdings.ErrNone) {
		return nil, err
	}
	var pd portfolioData
	s.viewed(symbolsOf(b.Holdings(name))...)
	if err := pd.summarize(ctx, tx, name, b.Holdings(name), nil, shown, s.clock.Now()); err != nil {
		return nil, err
	}
	s.tagClasses(pd.Holdings)
	if err := sparklines(ctx, tx, pd.Holdings); err != nil {
		return nil, err
	}
	d.Holdings, d.Count = pd.Holdings, pd.Count

	if d.InFile {
		views, err := s.loadStrategies(ctx, tx)
		if err != nil {
			return nil, err
		}
		for _, v := range views {
			if v.Name == name {
				d.Limits, d.PausedAt, d.PausedWhy = v.Limits, v.PausedAt, v.Paused
			}
		}
		if res, ok := strategyResults[r.URL.Query().Get(strategyField)]; ok {
			d.Action = &res
		}
	}
	if d.Unassigned {
		return d, nil
	}
	if r.URL.Query().Get("result") == "hand" {
		d.Result = s.hands.take(r.URL.Query().Get(noticeParam))
	}
	if s.fromApprovalDevice(r) {
		if d.Hand, err = s.handCard(name, b.Holdings(name), s.clock.Now()); err != nil {
			return nil, err
		}
		if d.Hand != nil {
			d.Hand.prefill(r.URL.Query().Get(handSymbolParam), r.URL.Query().Get(handSideParam))
		}
	}
	recent, err := orders.RecentFor(ctx, tx, name, recentOrders)
	if err != nil {
		return nil, err
	}
	if d.Orders, err = recentRows(ctx, tx, recent); err != nil {
		return nil, err
	}
	return d, nil
}
