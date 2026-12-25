package web

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/alexherrero/sherwood/internal/clock"
	"github.com/alexherrero/sherwood/internal/config"
	"github.com/alexherrero/sherwood/internal/halt"
	"github.com/alexherrero/sherwood/internal/orders"
	"github.com/alexherrero/sherwood/internal/store"
)

// homeData is what the Home view shows, top to bottom: anything wrong or
// waiting for you, what the account is worth, how it and each strategy have
// done, and in one quiet line, what runs next.
type homeData struct {
	// Live is true in live mode. The banner says which mode in words.
	Live bool
	// Gate is the live-mode gate: in live mode, the banner says whether
	// live trading is on, and if not, why (live.go).
	Gate liveView
	// Result is the outcome of the last stop switch action, if any.
	Result *notice
	// Switch is the stop switch: on or off, and the halts that turned it on.
	Switch switchView
	// Orders is what goes out next, as Orders shows it.
	Orders orderPlan
	// PricesChecked is the date of the latest price check, or "" if prices
	// have never been checked.
	PricesChecked string
	// Portfolio is the Holdings view's own data; Home shows its summary.
	Portfolio portfolioData
	// Compare is the chart of the whole account and each strategy, and a
	// card for each strategy.
	Compare compareData
	// Next is the job that runs next, and LastClose the latest after-close
	// run (nil before the first).
	Next      nextView
	LastClose *jobView
}

// waiting is the count on the Orders tab, from the plan Home already holds.
func (d homeData) waiting() int { return d.Orders.waiting() }

// NeedsYou is true when the page has something to say before your money: live
// mode, a halt, a failed run, orders on hold or asking for your approval, or
// the outcome of what you just did.
func (d homeData) NeedsYou() bool {
	return d.Live || d.Switch.On || d.Result != nil || d.CloseFailed() || d.Orders.Held != "" || d.Orders.Asking > 0
}

// State changes when the page's own shape does, such as a halt or a failed run,
// so an open page knows to load itself again rather than refresh its figures.
func (d homeData) State() string {
	return fmt.Sprintf("%t %t %d %t %s", d.NeedsYou(), d.Switch.On, len(d.Switch.Halts), d.CloseFailed(), d.Orders.Held)
}

// CloseFailed is true when the latest after-close run failed.
func (d homeData) CloseFailed() bool { return d.LastClose != nil && d.LastClose.Outcome == "Failed" }

// nextView is the job that runs next, in words.
type nextView struct {
	// Known is false when no schedule was given or it could not say.
	Known bool
	Name  string
	At    string
}

// jobWords names each scheduled job in plain words; a job not listed shows
// its own name.
var jobWords = map[string]string{
	"after-close":         "After-close: check prices and run the rules",
	"after-close-retry-1": "After-close, second try",
	"after-close-retry-2": "After-close, last try",
	"crypto-close":        "Check coin prices and value the strategies",
	"crypto-close-retry":  "Check coin prices, second try",
	"reconcile":           "Reconcile holdings with the broker",
	"send-orders":         "Send orders",
	"backup":              "Nightly backup",
	"check-orders":        "Check open orders",
	"research-data":       "Fetch dividend records and SEC figures",
	"research-feed":       "Check that AI Ideas still arrive",
}

// jobName words a scheduled job's name.
func jobName(name string) string {
	if rest, ok := strings.CutPrefix(name, "strategy-run:"); ok {
		// A strategy's own run: "strategy-run:<strategy>@HH:MM".
		strategy, _, _ := strings.Cut(rest, "@")
		return "Run " + strategy + ": check prices, send its orders and run its rules"
	}
	if words, ok := jobWords[name]; ok {
		return words
	}
	return name
}

// jobView is one job's last run.
type jobView struct {
	Name string
	// Date is the trading date the run was for.
	Date string
	// Outcome is the run's outcome in words; Badge only reinforces it.
	Outcome string
	Badge   string
	// Started and Finished are when it ran; Finished is "" while running.
	Started  string
	Finished string
	// At is when it started, as a time only when that was on its trading date.
	At string
	// Detail is what went wrong or what the run did, as the job recorded it.
	Detail string
}

// outcomes words each job_runs outcome and picks its badge.
var outcomes = map[string]struct{ words, badge string }{
	"succeeded": {"Succeeded", "badge--passed"},
	"failed":    {"Failed", "badge--blocked"},
	"skipped":   {"Skipped", "badge--hold"},
	"running":   {"Running now", "badge--hold"},
}

// loadHome reads Home's data in one read transaction, so every part of the
// page comes from the same moment.
func loadHome(s *Server, r *http.Request) (any, error) {
	ctx := r.Context()
	tx, err := s.store.Reader().BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	d := homeData{Live: s.mode == config.ModeLive}
	if d.Live {
		if d.Gate, err = s.loadLive(ctx, tx); err != nil {
			return nil, err
		}
	}
	if res, ok := switchResults[r.URL.Query().Get("switch")]; ok {
		d.Result = &res
	}
	st, err := halt.Active(ctx, tx)
	if err != nil {
		return nil, err
	}
	resting, err := orders.InState(ctx, tx, orders.Accepted, orders.PartiallyFilled)
	if err != nil {
		return nil, err
	}
	stops := 0
	for _, o := range resting {
		if o.Type == orders.Stop {
			stops++
		}
	}
	d.Switch = newSwitchView(st, stops)
	now := s.clock.Now()
	if d.Orders, err = s.planOrders(ctx, tx, now); err != nil {
		return nil, err
	}
	if d.PricesChecked, err = latestPriceCheck(ctx, tx); err != nil {
		return nil, err
	}
	if d.Portfolio, err = s.portfolioIn(ctx, tx); err != nil {
		return nil, err
	}
	if d.Compare, err = s.compareIn(ctx, tx, compareRangeOf(r), "/", d.Portfolio.shown); err != nil {
		return nil, err
	}
	if d.LastClose, err = lastAfterClose(ctx, tx); err != nil {
		return nil, err
	}
	d.Next = s.nextRun(now)
	return d, nil
}

// nextRun asks the schedule which job runs next. A schedule that cannot say
// leaves Home saying so rather than failing the page.
func (s *Server) nextRun(now time.Time) nextView {
	if s.schedule == nil {
		return nextView{}
	}
	name, at, err := s.schedule.NextRun(now)
	if err != nil || name == "" {
		return nextView{}
	}
	return nextView{Known: true, Name: jobName(name), At: whenOn(at, clock.DateOf(now))}
}

// lastAfterClose reads the newest run of the after-close job or its retries.
func lastAfterClose(ctx context.Context, tx *sql.Tx) (*jobView, error) {
	var name, date, outcome, started, detail string
	var finished sql.NullString
	err := tx.QueryRowContext(ctx,
		`SELECT job_name, trading_date, outcome, started_at, finished_at, detail
		 FROM job_runs WHERE job_name IN ('after-close', 'after-close-retry-1', 'after-close-retry-2')
		 ORDER BY trading_date DESC, started_at DESC, id DESC LIMIT 1`).
		Scan(&name, &date, &outcome, &started, &finished, &detail)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("web: reading the last after-close run: %w", err)
	}
	v, err := jobRow(name, date, outcome, started, finished, detail)
	if err != nil {
		return nil, err
	}
	return &v, nil
}

// latestPriceCheck reads the date of the latest price check. A disagreement
// on a held stock is not read here: the after-close job throws the stop
// switch for it, and the halt shows with its evidence.
func latestPriceCheck(ctx context.Context, tx *sql.Tx) (string, error) {
	var date string
	err := tx.QueryRowContext(ctx,
		`SELECT trading_date FROM price_days ORDER BY trading_date DESC LIMIT 1`).Scan(&date)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("web: reading the latest price check: %w", err)
	}
	at, err := time.ParseInLocation(clock.DateLayout, date, clock.Eastern)
	if err != nil {
		return "", fmt.Errorf("web: reading the latest price check: %w", err)
	}
	return day(at), nil
}

func jobRow(name, date, outcome, started string, finished sql.NullString, detail string) (jobView, error) {
	o, ok := outcomes[outcome]
	if !ok {
		return jobView{}, fmt.Errorf("web: job %s has an unknown outcome", name)
	}
	on, err := time.ParseInLocation(clock.DateLayout, date, clock.Eastern)
	if err != nil {
		return jobView{}, fmt.Errorf("web: job %s trading date: %w", name, err)
	}
	st, err := store.ParseTime(started)
	if err != nil {
		return jobView{}, fmt.Errorf("web: job %s start: %w", name, err)
	}
	v := jobView{Name: jobName(name), Date: day(on), Outcome: o.words, Badge: o.badge, Started: when(st), At: whenOn(st, on), Detail: detail}
	if finished.Valid {
		ft, err := store.ParseTime(finished.String)
		if err != nil {
			return jobView{}, fmt.Errorf("web: job %s finish: %w", name, err)
		}
		v.Finished = when(ft)
	}
	return v, nil
}
