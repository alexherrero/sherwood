package scheduler

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/alexherrero/sherwood/internal/clock"
	"github.com/alexherrero/sherwood/internal/notify"
	"github.com/alexherrero/sherwood/internal/store"
)

// DefaultCatchUpDays is how many trading dates, counting today, the scheduler
// looks back over for runs it missed, unless Config says otherwise. Five is a
// trading week: enough to cover a long weekend or a few days of the NAS being
// off, and short enough that a fresh database does not replay history.
const DefaultCatchUpDays = 5

// maxWait caps how long the loop sleeps before it looks at the clock again,
// so a stepped or suspended system clock costs at most this much lateness.
const maxWait = time.Hour

// lateAfter is how long after its time a run may start before it counts as
// missed: the container was down or busy when it fell due, and you are told.
const lateAfter = 15 * time.Minute

// maxDetail caps the text kept in job_runs.detail.
const maxDetail = 500

// InputsUnavailable is the input hash recorded when a job's Inputs function
// fails, so the run can still be recorded as failed.
const InputsUnavailable = "inputs-unavailable"

// ErrJobPanicked means a job panicked. The run is recorded as failed and the
// scheduler stops, because a panic is a bug and sherwood fails closed.
var ErrJobPanicked = errors.New("scheduler: job panicked")

// Job is a daily job or an interval job. A daily job runs once per trading
// date, at Hour:Minute US Eastern time on that date, or once per calendar date
// when EveryDay is set. An interval job (Every set) runs every Every inside
// market hours on trading days instead.
type Job struct {
	// Name keys the job's runs in job_runs. It must be unique and must not
	// change once the job has run, or its history is lost.
	Name string
	// Hour and Minute are the time of day in US Eastern time.
	Hour, Minute int
	// EveryDay makes the job run on every calendar date, weekends and
	// holidays included, instead of on trading days only. Its runs carry the
	// calendar date as their TradingDate. An every-day job only ever makes up
	// its most recent missed run, never the dates before it: the nightly
	// backup is the example, and a backup taken late is as good as the one
	// that was missed.
	EveryDay bool
	// EveningBefore makes a trading-day job run at Hour:Minute on the
	// calendar evening before each trading date, for that date: a run in the
	// stock market's overnight session, which belongs to the next trading
	// date (clock.Hours.RunTime). Monday's run is held on Sunday evening.
	// Its runs carry the trading date they are for.
	EveningBefore bool
	// Every, when set, makes this an interval job: it runs at the session's
	// open and then every Every until the close, on trading days only (the
	// last slot starts before the close, and a half day has fewer slots).
	// Hour, Minute and EveryDay must be left zero. Every must be a whole
	// number of minutes, at least one. A slot the scheduler could not run
	// while it was current (the container was down, or another run took its
	// time) is never made up: the next slot is the next run. Each date has
	// one job_runs row per interval job, rewritten by every slot, so it shows
	// the latest slot. A failed slot is not tried again.
	Every time.Duration
	// Alert is what is sent to your phone when a run fails. The zero Alert
	// means notify.JobFailed().
	Alert notify.Alert
	// AlertGroup joins jobs that try the same work at different times, such
	// as the after-close job and its retries: once one run in the group has
	// failed for a date, later failures in the group on that date send no
	// alert. Empty means the job's own name, so a run retried after a restart
	// still alerts only once. An interval job alerts on its first failed
	// slot of a date and not again that date while this process runs; after
	// a restart, only when the date's last recorded slot did not fail.
	AlertGroup string
	// Inputs, when set, returns everything the run will read, in a stable
	// encoding. The scheduler hashes it together with the trading date and
	// records the hash; nil means the run reads nothing but its date.
	Inputs func(ctx context.Context, r Run) ([]byte, error)
	// Run does the work. A nil error records the run as succeeded, an error
	// made with Skip records it as skipped, and any other error records it as
	// failed. Succeeded and skipped runs are final; a failed run is tried
	// again the next time the scheduler starts.
	Run func(ctx context.Context, r Run) error
}

// Run is one run of a job, for one trading date (or, for an every-day job,
// one calendar date). A catch-up run carries the
// date it was due on, not today's, so a job can refuse to act on a session
// other than the one its work was approved for.
type Run struct {
	Job         string
	TradingDate time.Time     // midnight US Eastern at the start of the date
	Session     clock.Session // that date's session; only Date is set when the exchange is closed
	Scheduled   time.Time     // when the run was due
	// CatchUp is true when the run's trading date is before today's date in
	// US Eastern time, so its own day has already gone.
	CatchUp   bool
	InputHash string // set before Run is called
}

// Date returns the run's trading date as YYYY-MM-DD.
func (r Run) Date() string { return store.FormatDate(r.TradingDate) }

// SkipError is the error a job returns, through Skip, to be recorded as
// skipped rather than failed.
type SkipError struct{ Reason string }

func (e *SkipError) Error() string { return "skipped: " + e.Reason }

// Skip returns an error that records the run as skipped with reason, for
// example when a catch-up run's session has closed. A skipped run is final.
func Skip(reason string) error { return &SkipError{Reason: reason} }

// Config is what a Scheduler needs. Every field but CatchUpDays and Alerts is
// required.
type Config struct {
	Store    *store.Store
	Clock    clock.Clock
	Calendar *clock.Calendar
	Logger   *slog.Logger
	// Alerts is told once when a run fails (see Job.AlertGroup) and once
	// when a pass of the scheduler finds runs that are late because the
	// container was down. Nil means notify.Nowhere.
	Alerts notify.Notifier
	// CatchUpDays is how many trading dates, counting today when it is one,
	// the scheduler looks back over. Runs due on older dates are never made
	// up. Zero means DefaultCatchUpDays.
	CatchUpDays int
}

// Scheduler runs registered jobs on trading days and records every run in
// job_runs. It runs jobs one at a time, in the order they fell due.
type Scheduler struct {
	db      *sql.DB
	clk     clock.Clock
	cal     *clock.Calendar
	log     *slog.Logger
	alerts  notify.Notifier
	catchUp int

	// working is true while RunDue looks for and runs what is due.
	working atomic.Bool

	mu      sync.Mutex
	jobs    []Job
	started bool

	// tried holds failed runs already tried by this process, so a failure is
	// not retried in a tight loop; the next start tries it again.
	tried map[runKey]bool
	// alerted holds the alert groups (in runKey.job) and dates whose
	// failure an interval job has already sent, because an interval job's
	// failed row is rewritten by its next slot.
	alerted map[runKey]bool

	// onWait, when set by a test, is called once the loop has asked the
	// clock to wake it, with the time it will wake at.
	onWait func(next time.Time)
}

type runKey struct {
	job  string
	date string
}

// New returns a scheduler with no jobs.
func New(cfg Config) (*Scheduler, error) {
	switch {
	case cfg.Store == nil:
		return nil, errors.New("scheduler: no store")
	case cfg.Clock == nil:
		return nil, errors.New("scheduler: no clock")
	case cfg.Calendar == nil:
		return nil, errors.New("scheduler: no calendar")
	case cfg.Logger == nil:
		return nil, errors.New("scheduler: no logger")
	case cfg.CatchUpDays < 0:
		return nil, fmt.Errorf("scheduler: catch-up days %d is negative", cfg.CatchUpDays)
	}
	days := cfg.CatchUpDays
	if days == 0 {
		days = DefaultCatchUpDays
	}
	alerts := cfg.Alerts
	if alerts == nil {
		alerts = notify.Nowhere
	}
	return &Scheduler{
		db:      cfg.Store.Writer(),
		clk:     cfg.Clock,
		cal:     cfg.Calendar,
		log:     cfg.Logger,
		alerts:  alerts,
		catchUp: days,
		tried:   map[runKey]bool{},
		alerted: map[runKey]bool{},
	}, nil
}

// Register adds a job. It must be called before Run or RunDue.
func (s *Scheduler) Register(j Job) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case s.started:
		return fmt.Errorf("scheduler: register %q after start", j.Name)
	case j.Name == "":
		return errors.New("scheduler: job has no name")
	case j.Run == nil:
		return fmt.Errorf("scheduler: job %q has no run function", j.Name)
	case j.Hour < 0 || j.Hour > 23 || j.Minute < 0 || j.Minute > 59:
		return fmt.Errorf("scheduler: job %q time %d:%02d is not a time of day", j.Name, j.Hour, j.Minute)
	case j.Alert != (notify.Alert{}) && !j.Alert.Valid():
		return fmt.Errorf("scheduler: job %q has an alert not made by package notify", j.Name)
	case j.Every < 0:
		return fmt.Errorf("scheduler: job %q interval %v is negative", j.Name, j.Every)
	case j.Every > 0 && (j.Every < time.Minute || j.Every%time.Minute != 0):
		return fmt.Errorf("scheduler: job %q interval %v is not a whole number of minutes", j.Name, j.Every)
	case j.Every > 0 && (j.Hour != 0 || j.Minute != 0 || j.EveryDay):
		return fmt.Errorf("scheduler: job %q runs at an interval, so it takes no time of day and is not every-day", j.Name)
	case j.EveningBefore && (j.Every > 0 || j.EveryDay):
		return fmt.Errorf("scheduler: job %q runs the evening before a trading date, so it is neither an interval nor an every-day job", j.Name)
	}
	for _, have := range s.jobs {
		if have.Name == j.Name {
			return fmt.Errorf("scheduler: job %q registered twice", j.Name)
		}
	}
	s.jobs = append(s.jobs, j)
	return nil
}

func (s *Scheduler) start() []Job {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.started = true
	return s.jobs
}

// Run catches up every missed run in the catch-up window, then runs each job
// as it falls due, until ctx is done. It returns ctx's error when ctx ends,
// and otherwise only on an error that must stop trading: the calendar not
// covering a date (clock.ErrNotCovered), the database refusing a record, or
// a job panicking. A job's own failure is recorded and logged, and does not
// stop the scheduler.
func (s *Scheduler) Run(ctx context.Context) error {
	jobs := s.start()
	for {
		if err := s.RunDue(ctx); err != nil {
			return err
		}
		var wake <-chan time.Time
		if len(jobs) > 0 {
			now := s.clk.Now()
			next, err := s.next(jobs, now)
			if err != nil {
				return err
			}
			wake = s.clk.After(min(next.Sub(now), maxWait))
			if s.onWait != nil {
				s.onWait(next)
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-wake:
		}
	}
}

// RunDue runs, once each and in the order they fell due, every run in the
// catch-up window whose time has come and that has not yet succeeded or been
// skipped. It returns the same errors as Run.
func (s *Scheduler) RunDue(ctx context.Context) error {
	s.working.Store(true)
	defer s.working.Store(false)
	jobs := s.start()
	if len(jobs) == 0 {
		return nil
	}
	now := s.clk.Now()
	sessions, err := s.window(now)
	if err != nil {
		return err
	}
	today := store.FormatDate(clock.DateOf(now))
	daily, err := s.everyDaySession(jobs, now)
	if err != nil {
		return err
	}
	ranBefore, err := s.ranBefore(ctx, jobs)
	if err != nil {
		return err
	}

	type due struct {
		job     int
		session clock.Session
		at      time.Time
	}
	current, err := s.todaysSession(now)
	if err != nil {
		return err
	}
	var queue []due
	missed := make([]int, len(jobs))
	late := 0
	inWindow := map[runKey]bool{}
	consider := func(i int, ses clock.Session) error {
		j := jobs[i]
		date := store.FormatDate(ses.Date)
		key := runKey{j.Name, date}
		inWindow[key] = true
		at := atTime(ses.Date, j)
		if at.After(now) || s.tried[key] {
			return nil
		}
		done, recorded, err := s.finished(ctx, key)
		if err != nil || done {
			return err
		}
		queue = append(queue, due{i, ses, at})
		if date < today {
			missed[i]++
		}
		// A run that never started near its time was missed. A failed or
		// interrupted run being tried again was not: it has a row already.
		// Nor was a run of a job that has never run: a job new to this
		// database, such as a strategy's run just added to the strategy
		// file, did not exist when its earlier runs fell due.
		if !recorded && ranBefore[j.Name] && now.Sub(at) > lateAfter {
			late++
		}
		return nil
	}
	for i, j := range jobs {
		if !j.EveryDay {
			continue
		}
		if err := consider(i, daily[i]); err != nil {
			return err
		}
	}
	for i, j := range jobs {
		if j.Every == 0 || current == nil {
			continue
		}
		slot, ok := currentSlot(*current, j.Every, now)
		if !ok {
			continue
		}
		ran, err := s.slotRan(ctx, runKey{j.Name, today}, slot)
		if err != nil {
			return err
		}
		if !ran {
			queue = append(queue, due{i, *current, slot})
		}
	}
	// An evening-before job's run for the next trading date may have come
	// already: tonight's, or the weekend's for Monday.
	if ahead, err := s.nextSession(now, jobs); err != nil {
		return err
	} else if ahead != nil {
		sessions = append(sessions, *ahead)
	}
	for _, ses := range sessions {
		for i, j := range jobs {
			if j.EveryDay || j.Every > 0 {
				continue
			}
			if !j.EveningBefore && store.FormatDate(ses.Date) > today {
				continue
			}
			if err := consider(i, ses); err != nil {
				return err
			}
		}
	}
	for key := range s.tried {
		if !inWindow[key] {
			delete(s.tried, key)
		}
	}
	for key := range s.alerted {
		if key.date != today {
			delete(s.alerted, key)
		}
	}
	sort.SliceStable(queue, func(a, b int) bool {
		if !queue[a].at.Equal(queue[b].at) {
			return queue[a].at.Before(queue[b].at)
		}
		return queue[a].job < queue[b].job
	})
	for i, n := range missed {
		if n > 0 {
			s.log.Info("catching up missed runs", "job", jobs[i].Name, "missed_dates", n)
		}
	}
	// One alert for the whole pass, however many runs it makes up. A job
	// that has never run, as on the first start of a new database, has
	// nothing it could have missed.
	if late > 0 {
		s.log.Warn("scheduled runs were missed and are running late", "missed_runs", late)
		s.send(ctx, notify.JobMissed())
	}
	for _, d := range queue {
		if err := ctx.Err(); err != nil {
			return err
		}
		date := store.FormatDate(d.session.Date)
		r := Run{
			Job:         jobs[d.job].Name,
			TradingDate: d.session.Date,
			Session:     d.session,
			Scheduled:   d.at,
			CatchUp:     date < today,
		}
		if err := s.runOne(ctx, jobs, jobs[d.job], r); err != nil {
			return err
		}
	}
	return nil
}

// nextSession returns the session of the next trading date after now's
// date when a job runs the evening before its date, and nil otherwise.
func (s *Scheduler) nextSession(now time.Time, jobs []Job) (*clock.Session, error) {
	for _, j := range jobs {
		if !j.EveningBefore {
			continue
		}
		next, err := s.cal.NextTradingDay(clock.DateOf(now))
		if err != nil {
			return nil, fmt.Errorf("scheduler: next trading day: %w", err)
		}
		ses, err := s.cal.Session(next)
		if err != nil {
			return nil, fmt.Errorf("scheduler: %w", err)
		}
		return &ses, nil
	}
	return nil, nil
}

// window returns the sessions of the last catchUp trading dates up to and
// including now's date, oldest first.
func (s *Scheduler) window(now time.Time) ([]clock.Session, error) {
	today := clock.DateOf(now)
	var dates []time.Time
	open, err := s.cal.IsTradingDay(today)
	if err != nil {
		return nil, fmt.Errorf("scheduler: %w", err)
	}
	if open {
		dates = append(dates, today)
	}
	for d := today; len(dates) < s.catchUp; {
		if d, err = s.cal.PreviousTradingDay(d); err != nil {
			return nil, fmt.Errorf("scheduler: catch-up window: %w", err)
		}
		dates = append(dates, d)
	}
	sessions := make([]clock.Session, len(dates))
	for i, d := range dates {
		ses, err := s.cal.Session(d)
		if err != nil {
			return nil, fmt.Errorf("scheduler: %w", err)
		}
		sessions[len(dates)-1-i] = ses
	}
	return sessions, nil
}

// everyDaySession returns, for each every-day job (indexed as jobs), the
// session of the most recent date whose run time has come: today once the
// time has passed, otherwise yesterday. Other jobs' entries are left zero.
func (s *Scheduler) everyDaySession(jobs []Job, now time.Time) ([]clock.Session, error) {
	out := make([]clock.Session, len(jobs))
	today := clock.DateOf(now)
	for i, j := range jobs {
		if !j.EveryDay {
			continue
		}
		date := today
		if atTime(today, j).After(now) {
			date = clock.DateOf(today.AddDate(0, 0, -1))
		}
		ses, err := s.sessionOn(date)
		if err != nil {
			return nil, err
		}
		out[i] = ses
	}
	return out, nil
}

// sessionOn returns date's session, or a Session holding only the date when
// the exchange is closed then.
func (s *Scheduler) sessionOn(date time.Time) (clock.Session, error) {
	open, err := s.cal.IsTradingDay(date)
	if err != nil {
		return clock.Session{}, fmt.Errorf("scheduler: %w", err)
	}
	if !open {
		return clock.Session{Date: date}, nil
	}
	ses, err := s.cal.Session(date)
	if err != nil {
		return clock.Session{}, fmt.Errorf("scheduler: %w", err)
	}
	return ses, nil
}

// next returns the earliest time after now that a job falls due.
func (s *Scheduler) next(jobs []Job, now time.Time) (time.Time, error) {
	_, at, err := s.nextJob(jobs, now)
	return at, err
}

// NextRun returns the name of the job that falls due first after now, and
// when. Two jobs due at the same moment give the one registered first. With
// no jobs registered, name is "" and at is zero. It reads only the calendar,
// never the clock, so a caller passes its own clock's now.
func (s *Scheduler) NextRun(now time.Time) (name string, at time.Time, err error) {
	s.mu.Lock()
	jobs := s.jobs
	s.mu.Unlock()
	j, at, err := s.nextJob(jobs, now)
	return j.Name, at, err
}

// Working reports whether a job may be running now. It is true from before a
// job reads its inputs, which may ask the price sources, until every job due
// has ended.
func (s *Scheduler) Working() bool { return s.working.Load() }

// nextJob returns the job that falls due first after now, and when.
func (s *Scheduler) nextJob(jobs []Job, now time.Time) (Job, time.Time, error) {
	today := clock.DateOf(now)
	open, err := s.cal.IsTradingDay(today)
	if err != nil {
		return Job{}, time.Time{}, fmt.Errorf("scheduler: %w", err)
	}
	following, err := s.cal.NextTradingDay(today)
	if err != nil {
		return Job{}, time.Time{}, fmt.Errorf("scheduler: next trading day: %w", err)
	}
	tomorrow := clock.DateOf(today.AddDate(0, 0, 1))
	var best time.Time
	var first Job
	for _, j := range jobs {
		at := atTime(following, j)
		if t := atTime(today, j); open && t.After(now) {
			at = t
		}
		if j.Every > 0 {
			if at, err = s.nextSlot(j.Every, today, open, following, now); err != nil {
				return Job{}, time.Time{}, err
			}
		}
		if j.EveryDay {
			at = atTime(today, j)
			if !at.After(now) {
				at = atTime(tomorrow, j)
			}
		}
		if j.EveningBefore {
			// The first trading date whose evening-before run is still
			// ahead: at most the two after today.
			at = time.Time{}
			for d, n := following, 0; n < 3; n++ {
				if t := atTime(d, j); t.After(now) {
					at = t
					break
				}
				if d, err = s.cal.NextTradingDay(d); err != nil {
					return Job{}, time.Time{}, fmt.Errorf("scheduler: next trading day: %w", err)
				}
			}
			if at.IsZero() {
				continue
			}
		}
		if best.IsZero() || at.Before(best) {
			best, first = at, j
		}
	}
	return first, best, nil
}

// todaysSession returns now's session when now's date is a trading day, and
// nil otherwise.
func (s *Scheduler) todaysSession(now time.Time) (*clock.Session, error) {
	today := clock.DateOf(now)
	open, err := s.cal.IsTradingDay(today)
	if err != nil || !open {
		return nil, wrap(err)
	}
	ses, err := s.cal.Session(today)
	if err != nil {
		return nil, wrap(err)
	}
	return &ses, nil
}

func wrap(err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("scheduler: %w", err)
}

// currentSlot returns the interval slot now falls in: the latest of open,
// open+every, open+2*every, ... that is not after now. ok is false outside
// market hours. Earlier slots are never returned, so a missed one is not made
// up.
func currentSlot(ses clock.Session, every time.Duration, now time.Time) (slot time.Time, ok bool) {
	if now.Before(ses.Open) || !now.Before(ses.Close) {
		return time.Time{}, false
	}
	return ses.Open.Add(now.Sub(ses.Open) / every * every), true
}

// nextSlot returns the first interval slot after now: a later one today, or
// the next trading day's open.
func (s *Scheduler) nextSlot(every time.Duration, today time.Time, open bool, following, now time.Time) (time.Time, error) {
	if open {
		ses, err := s.cal.Session(today)
		if err != nil {
			return time.Time{}, wrap(err)
		}
		if now.Before(ses.Open) {
			return ses.Open, nil
		}
		if slot, ok := currentSlot(ses, every, now); ok && slot.Add(every).Before(ses.Close) {
			return slot.Add(every), nil
		}
	}
	ses, err := s.cal.Session(following)
	if err != nil {
		return time.Time{}, wrap(err)
	}
	return ses.Open, nil
}

// slotRan reports whether key's interval job has already started a run at or
// after slot, so the slot has had its run.
func (s *Scheduler) slotRan(ctx context.Context, key runKey, slot time.Time) (bool, error) {
	var started string
	err := s.db.QueryRowContext(ctx,
		`SELECT started_at FROM job_runs WHERE job_name = ? AND trading_date = ?`,
		key.job, key.date).Scan(&started)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("scheduler: read job_runs: %w", err)
	}
	at, err := store.ParseTime(started)
	if err != nil {
		return false, fmt.Errorf("scheduler: read job_runs: %w", err)
	}
	return !at.Before(slot), nil
}

func atTime(date time.Time, j Job) time.Time {
	y, m, d := date.Date()
	if j.EveningBefore {
		d--
	}
	return time.Date(y, m, d, j.Hour, j.Minute, 0, 0, clock.Eastern)
}

// finished reports whether key's run has succeeded or been skipped, and
// whether it has a row at all (a failed or interrupted run has one too).
func (s *Scheduler) finished(ctx context.Context, key runKey) (done, recorded bool, err error) {
	var outcome string
	err = s.db.QueryRowContext(ctx,
		`SELECT outcome FROM job_runs WHERE job_name = ? AND trading_date = ?`,
		key.job, key.date).Scan(&outcome)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return false, false, nil
	case err != nil:
		return false, false, fmt.Errorf("scheduler: read job_runs: %w", err)
	}
	return outcome == "succeeded" || outcome == "skipped", true, nil
}

// ranBefore reports, for each of jobs, whether it has any run recorded
// against this database.
func (s *Scheduler) ranBefore(ctx context.Context, jobs []Job) (map[string]bool, error) {
	ran := make(map[string]bool, len(jobs))
	for _, j := range jobs {
		var r bool
		if err := s.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM job_runs WHERE job_name = ?)`, j.Name).Scan(&r); err != nil {
			return nil, fmt.Errorf("scheduler: read job_runs: %w", err)
		}
		ran[j.Name] = r
	}
	return ran, nil
}

// alreadyFailed reports whether a run of j's alert group has already failed
// on date, so its failure was already sent.
func (s *Scheduler) alreadyFailed(ctx context.Context, jobs []Job, j Job, date string) (bool, error) {
	group := alertGroup(j)
	var names []any
	for _, other := range jobs {
		if alertGroup(other) == group {
			names = append(names, other.Name)
		}
	}
	marks := strings.TrimSuffix(strings.Repeat("?, ", len(names)), ", ")
	var failed bool
	err := s.db.QueryRowContext(ctx,
		`SELECT EXISTS (SELECT 1 FROM job_runs WHERE trading_date = ? AND outcome = 'failed' AND job_name IN (`+marks+`))`,
		append([]any{date}, names...)...).Scan(&failed)
	if err != nil {
		return false, fmt.Errorf("scheduler: read job_runs: %w", err)
	}
	return failed, nil
}

func alertGroup(j Job) string {
	if j.AlertGroup != "" {
		return j.AlertGroup
	}
	return j.Name
}

// send sends a; a failure is logged and never stops a job or the scheduler.
func (s *Scheduler) send(ctx context.Context, a notify.Alert) {
	err := s.alerts.Notify(context.WithoutCancel(ctx), a)
	switch {
	case errors.Is(err, notify.ErrNoRecipients):
	case err != nil:
		s.log.Warn("alert not sent", "push_alert", a.Name(), "error", err)
	}
}

// runOne records the start of r, runs it, and records how it ended.
func (s *Scheduler) runOne(ctx context.Context, jobs []Job, j Job, r Run) (err error) {
	key := runKey{r.Job, r.Date()}
	s.tried[key] = true

	var inputs []byte
	var inputsErr error
	if j.Inputs != nil {
		inputs, inputsErr = j.Inputs(ctx, r)
	}
	r.InputHash = InputsUnavailable
	if inputsErr == nil {
		r.InputHash = HashInputs(r.Date(), inputs)
	}

	// Read before the claim, which clears this run's own failed row.
	alerted, err := s.alreadyFailed(ctx, jobs, j, r.Date())
	if err != nil {
		return err
	}
	group := runKey{alertGroup(j), r.Date()}
	alerted = alerted || s.alerted[group]
	started := s.clk.Now()
	claim := s.claim
	if j.Every > 0 {
		claim = s.claimSlot
	}
	claimed, err := claim(ctx, r, started)
	if err != nil || !claimed {
		return err
	}
	log := s.log.With("job", r.Job, "trading_date", r.Date(), "input_hash", r.InputHash)
	if j.Every > 0 {
		log = log.With("slot", r.Scheduled.In(clock.Eastern).Format("15:04"))
	}
	end := func(runErr error) error {
		failed, err := s.finish(ctx, log, r, started, runErr)
		if failed && !alerted {
			s.send(ctx, failureAlert(j))
			if j.Every > 0 {
				s.alerted[group] = true
			}
		}
		return err
	}
	if inputsErr != nil {
		return end(fmt.Errorf("inputs: %w", inputsErr))
	}
	log.Info("job run started")

	defer func() {
		if p := recover(); p != nil {
			if ferr := end(errors.New("the job panicked")); ferr != nil {
				err = errors.Join(ErrJobPanicked, ferr)
				return
			}
			err = fmt.Errorf("%w: %s on %s", ErrJobPanicked, r.Job, r.Date())
		}
	}()
	return end(j.Run(ctx, r))
}

// failureAlert is the alert a failed run of j sends.
func failureAlert(j Job) notify.Alert {
	if j.Alert != (notify.Alert{}) {
		return j.Alert
	}
	return notify.JobFailed()
}

// claim writes the run's row as running: a new row, or the existing row of a
// failed or interrupted run. It reports false, without error, when the run
// has already succeeded or been skipped, so a run is never repeated.
func (s *Scheduler) claim(ctx context.Context, r Run, started time.Time) (bool, error) {
	res, err := s.db.ExecContext(ctx, `
INSERT INTO job_runs (job_name, trading_date, input_hash, started_at)
VALUES (?, ?, ?, ?)
ON CONFLICT (job_name, trading_date) DO UPDATE SET
    input_hash = excluded.input_hash,
    started_at = excluded.started_at,
    finished_at = NULL,
    outcome = 'running',
    detail = ''
WHERE job_runs.outcome IN ('running', 'failed')`,
		r.Job, r.Date(), r.InputHash, store.FormatTime(started))
	if err != nil {
		return false, fmt.Errorf("scheduler: record start of %s on %s: %w", r.Job, r.Date(), err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("scheduler: record start of %s on %s: %w", r.Job, r.Date(), err)
	}
	return n == 1, nil
}

// claimSlot writes an interval job's run as running, in the date's one row
// for the job, whatever the row held: each slot is a new run.
func (s *Scheduler) claimSlot(ctx context.Context, r Run, started time.Time) (bool, error) {
	_, err := s.db.ExecContext(ctx, `
INSERT INTO job_runs (job_name, trading_date, input_hash, started_at)
VALUES (?, ?, ?, ?)
ON CONFLICT (job_name, trading_date) DO UPDATE SET
    input_hash = excluded.input_hash,
    started_at = excluded.started_at,
    finished_at = NULL,
    outcome = 'running',
    detail = ''`,
		r.Job, r.Date(), r.InputHash, store.FormatTime(started))
	if err != nil {
		return false, fmt.Errorf("scheduler: record start of %s on %s: %w", r.Job, r.Date(), err)
	}
	return true, nil
}

// finish records how a run ended, from the error its job returned. It
// reports whether the run failed.
func (s *Scheduler) finish(ctx context.Context, log *slog.Logger, r Run, started time.Time, runErr error) (bool, error) {
	outcome, detail := "succeeded", ""
	var skip *SkipError
	switch {
	case errors.As(runErr, &skip):
		outcome, detail = "skipped", skip.Reason
	case runErr != nil:
		outcome, detail = "failed", runErr.Error()
	}
	if len(detail) > maxDetail {
		detail = detail[:maxDetail]
	}
	// A clock stepped backwards must not make the row finish before it
	// started.
	finished := s.clk.Now()
	if finished.Before(started) {
		finished = started
	}

	// The record is written even when ctx has ended, so a run cut short is
	// left failed rather than running.
	res, err := s.db.ExecContext(context.WithoutCancel(ctx),
		`UPDATE job_runs SET outcome = ?, finished_at = ?, detail = ?
WHERE job_name = ? AND trading_date = ? AND outcome = 'running'`,
		outcome, store.FormatTime(finished), detail, r.Job, r.Date())
	if err == nil {
		var n int64
		if n, err = res.RowsAffected(); err == nil && n != 1 {
			err = fmt.Errorf("%d rows updated, want 1", n)
		}
	}
	if err != nil {
		return outcome == "failed", fmt.Errorf("scheduler: record end of %s on %s: %w", r.Job, r.Date(), err)
	}

	args := []any{"outcome", outcome, "duration", finished.Sub(started)}
	switch outcome {
	case "failed":
		log.Error("job run failed", append(args, "error", runErr)...)
	case "skipped":
		log.Info("job run skipped", append(args, "reason", detail)...)
	default:
		log.Info("job run finished", args...)
	}
	return outcome == "failed", nil
}

// HashInputs is the input hash recorded for a run on date (YYYY-MM-DD) that
// read inputs: hex SHA-256 over the date, a newline, and the inputs.
func HashInputs(date string, inputs []byte) string {
	h := sha256.New()
	h.Write([]byte(date))
	h.Write([]byte{'\n'})
	h.Write(inputs)
	return hex.EncodeToString(h.Sum(nil))
}
