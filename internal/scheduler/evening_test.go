package scheduler

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/alexherrero/sherwood/internal/clock"
)

func eveningBefore(j Job) Job {
	j.EveningBefore = true
	return j
}

// A night run belongs to the next trading date and is held the calendar
// evening before it: Monday's on Sunday, none on the Friday and Saturday
// evenings, and none the evening before a holiday. It sits in order among
// the day's other runs, with a fake clock.
func TestAnEveningBeforeJobRunsTheNightBeforeEachTradingDate(t *testing.T) {
	st := openStore(t)
	// Friday 20 November 2026, before the run; Thursday 26 November is
	// Thanksgiving.
	clk := clock.NewFake(et(2026, 11, 20, 12, 0))
	rec := &recorder{}
	r := newRig(t, st, clk, Config{CatchUpDays: 1},
		eveningBefore(rec.job("night", 21, 30)), rec.job("day", 16, 0))
	if err := r.s.RunDue(context.Background()); err != nil {
		t.Fatal(err)
	}
	// Friday's night run was held on Thursday evening; it is caught up.
	wantRuns(t, rec, "night 2026-11-20")
	if !rec.last().Scheduled.Equal(et(2026, 11, 19, 21, 30)) {
		t.Errorf("Friday's night run was due %v", rec.last().Scheduled)
	}
	waits, stop := loop(t, r.s)
	next := <-waits
	steps := []struct {
		wake time.Time
		run  string
	}{
		{et(2026, 11, 20, 16, 0), "day 2026-11-20"},
		{et(2026, 11, 22, 21, 30), "night 2026-11-23"}, // Sunday evening, for Monday
		{et(2026, 11, 23, 16, 0), "day 2026-11-23"},
		{et(2026, 11, 23, 21, 30), "night 2026-11-24"},
		{et(2026, 11, 24, 16, 0), "day 2026-11-24"},
		{et(2026, 11, 24, 21, 30), "night 2026-11-25"},
		{et(2026, 11, 25, 16, 0), "day 2026-11-25"},
		{et(2026, 11, 26, 21, 30), "night 2026-11-27"}, // Thanksgiving evening, for Friday
	}
	for _, step := range steps {
		if !next.Equal(step.wake) {
			t.Fatalf("scheduler waits for %v, want %v", next, step.wake)
		}
		clk.Set(next)
		next = <-waits
		got := rec.got()
		if got[len(got)-1] != step.run {
			t.Fatalf("last run is %q, want %q", got[len(got)-1], step.run)
		}
		if last := rec.last(); last.CatchUp {
			t.Errorf("%s is marked a catch-up", step.run)
		}
	}
	if err := stop(); !errors.Is(err, context.Canceled) {
		t.Fatalf("Run returned %v", err)
	}
	name, at, err := r.s.NextRun(et(2026, 11, 22, 12, 0))
	if err != nil || name != "night" || !at.Equal(et(2026, 11, 22, 21, 30)) {
		t.Errorf("NextRun on Sunday = %s %v, %v", name, at, err)
	}
}

func TestAnEveningBeforeJobIsNotAnIntervalOrEveryDayJob(t *testing.T) {
	s, err := New(Config{Store: openStore(t), Clock: clock.NewFake(et(2026, 11, 20, 12, 0)), Calendar: clock.NYSE(),
		Logger: newRig(t, openStore(t), clock.NewFake(et(2026, 11, 20, 12, 0)), Config{}).s.log})
	if err != nil {
		t.Fatal(err)
	}
	rec := &recorder{}
	if err := s.Register(everyDay(eveningBefore(rec.job("x", 21, 0)))); err == nil {
		t.Error("an every-day evening-before job was registered")
	}
}
