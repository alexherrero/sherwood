package web

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/alexherrero/sherwood/internal/clock"
	"github.com/alexherrero/sherwood/internal/orders"
)

// activityPath is the Activity view's address.
const activityPath = "/activity"

// ordersPath was the Orders view's address. It now sends the reader on to
// Activity's order list, so old links and bookmarks still land somewhere.
const ordersPath = "/orders"

// activityDays is how many trading days one page of Activity lists, newest
// first.
const activityDays = 30

// Activity's filters, as the show query parameter names them. Anything else
// is all.
const (
	showAll = ""
	// showPending lists only the orders not finished yet.
	showPending = "pending"
	showOrders  = "orders"
	showJobs    = "jobs"
)

// activityData is what the Activity view shows.
type activityData struct {
	Show    string
	Filters []activityFilter
	Days    []activityDay
	// Older links to the next page back, or is "" when there is none.
	Older string
}

// activityFilter is one choice of the All / Orders / Jobs control.
type activityFilter struct {
	Name    string
	Href    string
	Current bool
}

// activityDay is one trading day's orders and job runs.
type activityDay struct {
	Date   string
	Orders []orderView
	Jobs   []jobView
}

// showOf reads the show parameter; an unknown value is all.
func showOf(r *http.Request) string {
	switch s := r.URL.Query().Get("show"); s {
	case showPending, showOrders, showJobs:
		return s
	}
	return showAll
}

// activityHref is Activity's address with a filter and, when before is not
// zero, a page that starts before that trading date.
func activityHref(show string, before time.Time) string {
	q := url.Values{}
	if show != showAll {
		q.Set("show", show)
	}
	if !before.IsZero() {
		q.Set("before", before.Format(clock.DateLayout))
	}
	if len(q) == 0 {
		return activityPath
	}
	return activityPath + "?" + q.Encode()
}

// loadActivity reads one page of trading days with orders or job runs, in one
// read transaction so the page comes from one moment.
func loadActivity(s *Server, r *http.Request) (any, error) {
	ctx := r.Context()
	show := showOf(r)
	var before time.Time
	if b := r.URL.Query().Get("before"); b != "" {
		// A before that is not a date is ignored: the page starts at the newest day.
		if t, err := time.ParseInLocation(clock.DateLayout, b, clock.Eastern); err == nil {
			before = t
		}
	}
	tx, err := s.store.Reader().BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	dates, more, err := activityDates(ctx, tx, show, before)
	if err != nil {
		return nil, err
	}
	d := activityData{Show: show}
	for _, f := range []struct{ name, show string }{{"All", showAll}, {"Pending", showPending}, {"Orders", showOrders}, {"Jobs", showJobs}} {
		d.Filters = append(d.Filters, activityFilter{Name: f.name, Href: activityHref(f.show, time.Time{}), Current: f.show == show})
	}
	for _, date := range dates {
		ad := activityDay{Date: day(date)}
		if show != showJobs {
			list, err := orders.ForDate(ctx, tx, date)
			if err != nil {
				return nil, err
			}
			for _, o := range list {
				if show == showPending && !pending(o.State) {
					continue
				}
				v, err := orderRow(ctx, tx, o)
				if err != nil {
					return nil, err
				}
				ad.Orders = append(ad.Orders, v)
			}
		}
		if show != showOrders && show != showPending {
			if ad.Jobs, err = runsOn(ctx, tx, date); err != nil {
				return nil, err
			}
		}
		d.Days = append(d.Days, ad)
	}
	if more {
		d.Older = activityHref(show, dates[len(dates)-1])
	}
	return d, nil
}

// pendingStates are the states of an order that is not finished, as SQL.
const pendingStates = `'proposed', 'awaiting_approval', 'approved', 'submitted', 'accepted', 'partially_filled', 'unknown'`

// pending reports whether an order in state st is not finished: it waits for
// you, for its send or for the broker, or its true state is unclear.
func pending(st orders.State) bool {
	return strings.Contains(pendingStates, "'"+string(st)+"'")
}

// pendingOrders counts the orders not finished.
func pendingOrders(ctx context.Context, tx *sql.Tx) (int, error) {
	var n int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM orders WHERE state IN (`+pendingStates+`)`).Scan(&n); err != nil {
		return 0, fmt.Errorf("web: counting pending orders: %w", err)
	}
	return n, nil
}

// The trading dates each filter lists, newest first: one query per filter, so
// no SQL is built from parts.
const (
	activityDatesAll = `SELECT DISTINCT trading_date FROM (
		SELECT trading_date FROM orders UNION SELECT trading_date FROM job_runs)
		WHERE trading_date < ? ORDER BY trading_date DESC LIMIT ?`
	activityDatesOrders = `SELECT DISTINCT trading_date FROM orders
		WHERE trading_date < ? ORDER BY trading_date DESC LIMIT ?`
	activityDatesPending = `SELECT DISTINCT trading_date FROM orders
		WHERE trading_date < ? AND state IN (` + pendingStates + `) ORDER BY trading_date DESC LIMIT ?`
	activityDatesJobs = `SELECT DISTINCT trading_date FROM job_runs
		WHERE trading_date < ? ORDER BY trading_date DESC LIMIT ?`
)

// activityDates lists the newest trading days, before the given date when it
// is not zero, that have something the filter shows, and whether there are
// older ones.
func activityDates(ctx context.Context, tx *sql.Tx, show string, before time.Time) ([]time.Time, bool, error) {
	query := activityDatesAll
	switch show {
	case showPending:
		query = activityDatesPending
	case showOrders:
		query = activityDatesOrders
	case showJobs:
		query = activityDatesJobs
	}
	// The far-future bound stands in for "no bound", so one query serves both.
	bound := "9999-12-31"
	if !before.IsZero() {
		bound = before.Format(clock.DateLayout)
	}
	rows, err := tx.QueryContext(ctx, query, bound, activityDays+1)
	if err != nil {
		return nil, false, fmt.Errorf("web: reading activity dates: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []time.Time
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			return nil, false, fmt.Errorf("web: reading activity dates: %w", err)
		}
		t, err := time.ParseInLocation(clock.DateLayout, s, clock.Eastern)
		if err != nil {
			return nil, false, fmt.Errorf("web: reading activity dates: %w", err)
		}
		out = append(out, t)
	}
	if err := rows.Err(); err != nil {
		return nil, false, fmt.Errorf("web: reading activity dates: %w", err)
	}
	if len(out) > activityDays {
		return out[:activityDays], true, nil
	}
	return out, false, nil
}

// runsOn reads every job run for a trading date, in the order they started.
func runsOn(ctx context.Context, tx *sql.Tx, date time.Time) ([]jobView, error) {
	rows, err := tx.QueryContext(ctx,
		`SELECT job_name, trading_date, outcome, started_at, finished_at, detail
		 FROM job_runs WHERE trading_date = ? ORDER BY started_at, id`,
		date.Format(clock.DateLayout))
	if err != nil {
		return nil, fmt.Errorf("web: reading job runs: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []jobView
	for rows.Next() {
		var name, on, outcome, started, detail string
		var finished sql.NullString
		if err := rows.Scan(&name, &on, &outcome, &started, &finished, &detail); err != nil {
			return nil, fmt.Errorf("web: reading job runs: %w", err)
		}
		v, err := jobRow(name, on, outcome, started, finished, detail)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("web: reading job runs: %w", err)
	}
	return out, nil
}

// redirectOrders sends a request for the old Orders view to Activity's order
// list.
func redirectOrders(w http.ResponseWriter, r *http.Request) {
	http.Redirect(w, r, activityHref(showOrders, time.Time{}), http.StatusSeeOther)
}
