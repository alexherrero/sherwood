package web

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"

	"github.com/alexherrero/sherwood/internal/holdings"
	"github.com/alexherrero/sherwood/internal/money"
	"github.com/alexherrero/sherwood/internal/orders"
	"github.com/alexherrero/sherwood/internal/signals"
)

// bookPageView is one strategy's page, under Home, which lists the
// strategies.
var bookPageView = view{path: strategiesPath + "/{name}", name: "Strategy", content: "strategy", tab: "/", load: loadBookPage}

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
	// Holdings are the book's rows, as Portfolio shows them.
	Holdings []holdingView
	Count    int
	Limits   []strategyLimitView
	Orders   []bookOrder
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

// bookOrder is one of the strategy's recent orders.
type bookOrder struct {
	Date   string
	Buy    bool
	Symbol string
	Shares string
	State  string
	Badge  string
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
	rows, end, err := s.strategyRows(ctx, tx)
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
		in := inRange(d.series, rg.since(end))
		if len(in) > 1 && d.Valued {
			d.Range = pillOf(in[len(in)-1].value, in[0].value)
		}
		values := make([]money.Price, 0, len(in))
		for _, p := range in {
			pr, err := money.RoundPrice(p.value.Decimal())
			if err != nil {
				return nil, err
			}
			values = append(values, pr)
		}
		if c, ok := drawChart(values, nil); ok {
			d.Chart = &c
			first, last := in[0], in[len(in)-1]
			d.ChartText = fmt.Sprintf("Chart of the book's value over %s: %s on %s, %s on %s, %s.", d.RangeWords,
				cents(first.value), day(first.date), cents(last.value), day(last.date), gainOf(last.value, first.value).Text)
		}
	}

	b, err := holdings.CurrentBooks(ctx, tx)
	if err != nil && !errors.Is(err, holdings.ErrNone) {
		return nil, err
	}
	var pd portfolioData
	if err := pd.summarize(ctx, tx, b.Holdings(name), nil); err != nil {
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
	for _, o := range recent {
		words, badge := stateOf(o.State)
		d.Orders = append(d.Orders, bookOrder{Date: day(o.Date), Buy: o.Side == signals.SideBuy, Symbol: o.Symbol,
			Shares: o.Quantity.String(), State: words, Badge: badge})
	}
	return d, nil
}
