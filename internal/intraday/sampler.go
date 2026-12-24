package intraday

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/alexherrero/sherwood/internal/clock"
	"github.com/alexherrero/sherwood/internal/coins"
	"github.com/alexherrero/sherwood/internal/prices"
	"github.com/alexherrero/sherwood/internal/store"
)

const (
	// idleEvery is how often a held stock is asked for with nobody looking:
	// often enough that the app opens on a price from this hour.
	idleEvery = time.Hour
	// viewedEvery is the shortest time between two requests for a stock while
	// you look at it. It grows when the day's allowance would not last.
	viewedEvery = prices.DayBar
	// viewedFor is how long after a page asked for a stock it still counts as
	// looked at. An open page asks again each minute.
	viewedFor = 3 * time.Minute
	// tick is how often the sampler looks for something due.
	tick = 30 * time.Second
	// quietBefore is how long before a job the sampler stops asking.
	quietBefore = 2 * time.Minute
	// settle is how long after the close the day's last bar is asked for.
	settle = 2 * time.Minute
	// quietAfter is how long after a job falls due the sampler still counts it
	// as about to run: the scheduler may not have woken yet.
	quietAfter = 30 * time.Second
	// backOff is how long a stock waits after a request for it fails, and
	// everything after two requests in a row fail.
	backOff = 15 * time.Minute
	// sessions is how many trading sessions a first fetch reaches back.
	sessions = 6
	// coinDays is how many days a coin's first fetch reaches back.
	coinDays = 6
)

// Source gives a symbol's five-minute prices since a time.
type Source interface {
	Name() string
	DayPrices(ctx context.Context, symbol string, from time.Time) ([]prices.DayPrice, error)
}

// Config is what a Sampler needs. Every field is required.
type Config struct {
	Store    *store.Store
	Clock    clock.Clock
	Calendar *clock.Calendar
	Log      *slog.Logger
	Source   Source
	// Budget is the most requests a UTC day may take.
	Budget int
	// NextJob says when the next scheduled job falls due.
	NextJob func(now time.Time) (time.Time, error)
	// Working says whether a scheduled job may be running now.
	Working func() bool
	// CatchUp is how many requests fewer the UTC day sherwood starts in may
	// take, for runs missed while it was off.
	CatchUp int
}

// Sampler fetches the prices the app shows.
type Sampler struct {
	Config

	wake chan struct{}

	mu     sync.Mutex
	viewed map[string]time.Time

	// Only Run's goroutine uses these.
	tried   map[string]time.Time // the last request for each
	got     map[string]time.Time // the last one answered
	failed  map[string]time.Time // the last one, when it failed
	paused  time.Time            // no request before this
	spent   string               // the UTC day whose allowance was logged as used up
	started string               // the UTC day the sampler was made in
}

// New returns a Sampler for Run.
func New(c Config) *Sampler {
	return &Sampler{Config: c, wake: make(chan struct{}, 1), viewed: map[string]time.Time{}, tried: map[string]time.Time{},
		got: map[string]time.Time{}, failed: map[string]time.Time{}, started: store.FormatDate(c.Clock.Now().UTC())}
}

// Viewed says that a page showing these symbols was just opened or refreshed.
// It never waits.
func (s *Sampler) Viewed(symbols ...string) {
	now := s.Clock.Now()
	s.mu.Lock()
	for _, sym := range symbols {
		s.viewed[sym] = now
	}
	s.mu.Unlock()
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// Run fetches what falls due until ctx is done. Nothing it meets stops
// sherwood: a failure is logged and tried again later, and a panic ends only
// this.
func (s *Sampler) Run(ctx context.Context) {
	defer func() {
		if r := recover(); r != nil {
			s.Log.Error("prices during the day are off until the next start", "reason", fmt.Sprint(r))
		}
	}()
	// The scheduler, starting beside this, goes first with what it missed.
	s.paused = s.Clock.Now().Add(tick)
	for {
		if err := s.pass(ctx); err != nil && ctx.Err() == nil {
			s.Log.Warn("prices during the day not fetched", "reason", err.Error())
			s.paused = s.Clock.Now().Add(backOff)
		}
		select {
		case <-ctx.Done():
			return
		case <-s.wake:
		case <-s.Clock.After(tick):
		}
	}
}

// pass fetches everything due now, one symbol at a time, stopping when a job
// is about to run or the allowance is used up. One symbol failing leaves the
// others going; two in a row mean the source is failing, and end the pass.
func (s *Sampler) pass(ctx context.Context) error {
	done := map[string]bool{}
	failing := false
	for {
		now := s.Clock.Now()
		if now.Before(s.paused) {
			return nil
		}
		sym, from, err := s.next(ctx, now, done)
		if err != nil || sym == "" {
			return err
		}
		if quiet, err := s.quiet(now); err != nil || quiet {
			return err
		}
		if ok, err := s.spend(ctx, now); err != nil || !ok {
			return err
		}
		done[sym] = true
		s.tried[sym] = now
		got, err := s.Source.DayPrices(ctx, sym, from)
		switch {
		case errors.Is(err, prices.ErrNoData):
			// The source has nothing for this one yet. The others go on.
			s.answered(sym, now)
			failing = false
			continue
		case err != nil:
			s.failed[sym] = now
			if failing || ctx.Err() != nil {
				return err
			}
			failing = true
			s.Log.Warn("prices during the day not fetched for one symbol", "symbol", sym, "reason", err.Error())
			continue
		}
		s.answered(sym, now)
		failing = false
		if err := save(ctx, s.Store, sym, s.Source.Name(), got, s.Clock.Now()); err != nil {
			return err
		}
	}
}

func (s *Sampler) answered(sym string, now time.Time) {
	s.got[sym] = now
	delete(s.failed, sym)
}

// next is the symbol to fetch first, and the time to fetch from; "" when
// nothing is due. What you are looking at comes before what is only held, and
// the one waiting longest comes first. One that failed comes last, so it
// never keeps the others waiting.
func (s *Sampler) next(ctx context.Context, now time.Time, done map[string]bool) (string, time.Time, error) {
	held, err := s.held(ctx)
	if err != nil {
		return "", time.Time{}, err
	}
	seen := s.watching(now)
	every, err := s.viewedInterval(ctx, now, seen)
	if err != nil {
		return "", time.Time{}, err
	}
	all := slices.Clone(seen)
	for _, sym := range held {
		if !slices.Contains(all, sym) {
			all = append(all, sym)
		}
	}
	slices.SortStableFunc(all, func(a, b string) int {
		_, x := s.failed[a]
		if _, y := s.failed[b]; x != y {
			if y {
				return -1
			}
			return 1
		}
		if x, y := slices.Contains(seen, a), slices.Contains(seen, b); x != y {
			if x {
				return -1
			}
			return 1
		}
		return s.tried[a].Compare(s.tried[b])
	})
	for _, sym := range all {
		if at, ok := s.failed[sym]; done[sym] || ok && now.Sub(at) < backOff {
			continue
		}
		wait := idleEvery
		if slices.Contains(seen, sym) {
			wait = every
		}
		from, due, err := s.due(ctx, sym, now, wait)
		if err != nil {
			return "", time.Time{}, err
		}
		if due {
			return sym, from, nil
		}
	}
	return "", time.Time{}, nil
}

// due reports whether sym has prices to fetch, and from when. While its
// market is open that is every wait; after the close, once, until the day's
// last bar is in.
func (s *Sampler) due(ctx context.Context, sym string, now time.Time, wait time.Duration) (from time.Time, due bool, err error) {
	last, have, err := Before(ctx, s.Store.Reader(), sym, now)
	if err != nil {
		return time.Time{}, false, err
	}
	first, end, err := s.span(sym, now)
	if err != nil {
		return time.Time{}, false, err
	}
	from = first
	if have && last.At.Add(-prices.DayBar).After(first) {
		from = last.At.Add(-prices.DayBar) // the newest bar again: it may have been forming
	}
	if have && !last.At.Before(end) {
		return from, false, nil
	}
	if end.Before(now) { // the market is closed
		return from, s.got[sym].Before(end.Add(settle)) && !now.Before(end.Add(settle)), nil
	}
	return from, now.Sub(s.tried[sym]) >= wait, nil
}

// span is how far back sym's prices are wanted, and the time they should
// reach: now while its market is open, else its last close.
func (s *Sampler) span(sym string, now time.Time) (first, end time.Time, err error) {
	if coins.IsSymbol(sym) {
		return now.AddDate(0, 0, -coinDays), now, nil
	}
	ses, err := LatestSession(s.Calendar, now)
	if err != nil {
		return time.Time{}, time.Time{}, err
	}
	end = ses.Close
	if now.Before(end) {
		end = now
	}
	for range sessions - 1 {
		if ses, err = SessionBefore(s.Calendar, ses); err != nil {
			return time.Time{}, time.Time{}, err
		}
	}
	return ses.Open, end, nil
}

// LatestSession is the newest regular session that has opened by now.
func LatestSession(cal *clock.Calendar, now time.Time) (clock.Session, error) {
	open, err := cal.IsTradingDay(now)
	if err != nil {
		return clock.Session{}, fmt.Errorf("intraday: %w", err)
	}
	if open {
		ses, err := cal.Session(now)
		if err != nil {
			return clock.Session{}, fmt.Errorf("intraday: %w", err)
		}
		if !now.Before(ses.Open) {
			return ses, nil
		}
	}
	return SessionBefore(cal, clock.Session{Date: now})
}

// SessionBefore is the session of the trading day before ses's date.
func SessionBefore(cal *clock.Calendar, ses clock.Session) (clock.Session, error) {
	d, err := cal.PreviousTradingDay(ses.Date)
	if err != nil {
		return clock.Session{}, fmt.Errorf("intraday: %w", err)
	}
	out, err := cal.Session(d)
	if err != nil {
		return clock.Session{}, fmt.Errorf("intraday: %w", err)
	}
	return out, nil
}

// watching is what open pages show, in a fixed order, forgetting the rest.
func (s *Sampler) watching(now time.Time) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []string
	for sym, at := range s.viewed {
		if now.Sub(at) > viewedFor {
			delete(s.viewed, sym)
			continue
		}
		out = append(out, sym)
	}
	slices.Sort(out)
	return out
}

// viewedInterval is how often to ask for what you are looking at, so that
// what is left of the allowance lasts until the close, or until the allowance
// starts again when a coin is among them.
func (s *Sampler) viewedInterval(ctx context.Context, now time.Time, seen []string) (time.Duration, error) {
	if len(seen) == 0 {
		return idleEvery, nil
	}
	used, err := s.used(ctx, now)
	if err != nil {
		return 0, err
	}
	passes := (s.budget(now) - used) / len(seen)
	if passes <= 0 {
		return idleEvery, nil
	}
	until := now.UTC().Truncate(24 * time.Hour).Add(24 * time.Hour)
	if !slices.ContainsFunc(seen, coins.IsSymbol) {
		ses, err := LatestSession(s.Calendar, now)
		if err != nil {
			return 0, err
		}
		if ses.Close.Before(until) {
			until = ses.Close
		}
	}
	return min(max(until.Sub(now)/time.Duration(passes), viewedEvery), idleEvery), nil
}

func (s *Sampler) held(ctx context.Context) ([]string, error) {
	rows, err := s.Store.Reader().QueryContext(ctx, `SELECT DISTINCT symbol FROM current_holdings ORDER BY symbol`)
	if err != nil {
		return nil, fmt.Errorf("intraday: reading what is held: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var sym string
		if err := rows.Scan(&sym); err != nil {
			return nil, fmt.Errorf("intraday: reading what is held: %w", err)
		}
		out = append(out, sym)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("intraday: reading what is held: %w", err)
	}
	return out, nil
}

// quiet reports whether a job is running or about to: it may need the source.
func (s *Sampler) quiet(now time.Time) (bool, error) {
	if s.Working() {
		return true, nil
	}
	at, err := s.NextJob(now.Add(-quietAfter))
	if err != nil {
		return true, err
	}
	return !at.IsZero() && at.Sub(now) <= quietBefore, nil
}

// budget is the most requests now's UTC day may take.
func (s *Sampler) budget(now time.Time) int {
	if store.FormatDate(now.UTC()) == s.started {
		return s.Budget - s.CatchUp
	}
	return s.Budget
}

func (s *Sampler) used(ctx context.Context, now time.Time) (int, error) {
	var n int
	if err := s.Store.Reader().QueryRowContext(ctx,
		`SELECT coalesce(sum(requests), 0) FROM intraday_requests WHERE utc_date = ?`, store.FormatDate(now.UTC())).Scan(&n); err != nil {
		return 0, fmt.Errorf("intraday: reading the requests made: %w", err)
	}
	return n, nil
}

// spend counts one request against the UTC day's allowance, before it is
// made; false when none is left.
func (s *Sampler) spend(ctx context.Context, now time.Time) (bool, error) {
	day := store.FormatDate(now.UTC())
	used, err := s.used(ctx, now)
	if err != nil {
		return false, err
	}
	budget := s.budget(now)
	if used >= budget {
		if s.spent != day {
			s.spent = day
			s.Log.Info("prices during the day pause until the source's allowance starts again",
				"reason", fmt.Sprintf("the charts' %d requests for the day are used; the rest is kept for the scheduled jobs", budget))
		}
		return false, nil
	}
	if _, err := s.Store.Writer().ExecContext(ctx,
		`INSERT INTO intraday_requests (utc_date, requests) VALUES (?, 1)
		 ON CONFLICT (utc_date) DO UPDATE SET requests = requests + 1`, day); err != nil {
		return false, fmt.Errorf("intraday: counting a request: %w", err)
	}
	return true, nil
}
