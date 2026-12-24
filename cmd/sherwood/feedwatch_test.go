package main

import (
	"context"
	"io"
	"log/slog"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/alexherrero/sherwood/internal/clock"
	"github.com/alexherrero/sherwood/internal/feed"
	"github.com/alexherrero/sherwood/internal/notify/notifytest"
	"github.com/alexherrero/sherwood/internal/scheduler"
	"github.com/alexherrero/sherwood/internal/store"
)

// feedWatchRig runs the research-feed job at chosen times against one
// database. Each at is a fresh scheduler, as after a restart.
type feedWatchRig struct {
	t      *testing.T
	st     *store.Store
	clk    *clock.Fake
	alerts *notifytest.Fake
}

func newFeedWatchRig(t *testing.T) *feedWatchRig {
	t.Helper()
	start := time.Date(2026, 11, 16, 12, 0, 0, 0, clock.Eastern) // a Monday
	st, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "sherwood.db"), start)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return &feedWatchRig{t: t, st: st, clk: clock.NewFake(start), alerts: &notifytest.Fake{}}
}

func nov(day, hour, minute int) time.Time {
	return time.Date(2026, 11, day, hour, minute, 0, 0, clock.Eastern)
}

func (f *feedWatchRig) upload(at time.Time) {
	f.t.Helper()
	if _, err := feed.Save(context.Background(), f.st.Writer(), at, feed.Feed{}); err != nil {
		f.t.Fatal(err)
	}
}

// at starts a scheduler at now, runs what is due, and wants the date's run to have ended as
// outcome with alerts sent in all.
func (f *feedWatchRig) at(now time.Time, outcome string, alerts int) {
	f.t.Helper()
	f.clk.Set(now)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	sched, err := scheduler.New(scheduler.Config{Store: f.st, Clock: f.clk, Calendar: clock.NYSE(), Logger: log, Alerts: f.alerts})
	if err != nil {
		f.t.Fatal(err)
	}
	if err := registerFeedWatch(sched, f.clk, f.st, log); err != nil {
		f.t.Fatal(err)
	}
	if err := sched.RunDue(context.Background()); err != nil {
		f.t.Fatal(err)
	}
	var got, detail string
	if err := f.st.Reader().QueryRow(`SELECT outcome, detail FROM job_runs WHERE job_name = ? AND trading_date = ?`,
		feedWatchJob, store.FormatDate(now)).Scan(&got, &detail); err != nil {
		f.t.Fatalf("%s: %v", now, err)
	}
	if got != outcome {
		f.t.Errorf("%s: the run %s (%s), want %s", now, got, detail, outcome)
	}
	var names []string
	for _, a := range f.alerts.Sent() {
		names = append(names, a.Name())
	}
	if len(names) != alerts || slices.ContainsFunc(names, func(n string) bool { return n != "ideas_stopped" }) {
		f.t.Errorf("%s: alerts so far %v, want %d of ideas_stopped", now, names, alerts)
	}
}

func TestFeedWatchAlertsOnceEachTimeTheFeedStops(t *testing.T) {
	f := newFeedWatchRig(t)
	// Nothing has ever arrived: nothing has stopped.
	f.at(nov(16, 14, 0), "skipped", 0)

	// Tuesday 00:33 ET is a west-coast Mac's 21:30 run.
	f.upload(nov(17, 0, 33))
	f.at(nov(17, 14, 0), "succeeded", 0)

	// The next night is missed, and noticed that day. A restart tries the
	// failed run again without a second alert, and so do the days after.
	f.at(nov(18, 14, 0), "failed", 1)
	f.at(nov(18, 15, 0), "failed", 1)
	f.at(nov(19, 14, 0), "skipped", 1)
	f.at(nov(20, 14, 0), "skipped", 1)

	// A feed arrives, on a weekend, and then they stop again.
	f.upload(nov(21, 0, 33))
	f.at(nov(21, 14, 0), "succeeded", 1)
	f.at(nov(22, 14, 0), "failed", 2)
	f.at(nov(23, 14, 0), "skipped", 2)
}

// A Mac that slept through the night and caught up in the morning is not a
// stopped feed.
func TestFeedWatchAllowsALateNight(t *testing.T) {
	f := newFeedWatchRig(t)
	f.upload(nov(17, 0, 33))
	f.upload(nov(18, 11, 0))
	f.at(nov(18, 14, 0), "succeeded", 0)
	f.upload(nov(19, 0, 33))
	f.at(nov(19, 14, 0), "succeeded", 0)
}
