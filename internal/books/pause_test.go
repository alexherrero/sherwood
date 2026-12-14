package books

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/alexherrero/sherwood/internal/clock"
	"github.com/alexherrero/sherwood/internal/config"
	"github.com/alexherrero/sherwood/internal/limits"
	"github.com/alexherrero/sherwood/internal/money"
)

// Every symbol, strategy and amount here is made up.

// pauseFile has steady, which pauses after a 20% fall, and swing, which
// inherits the top level's 50%.
func pauseFile() *config.Strategy {
	f := file("500.00", "500.00")
	f.Hash = "made-up-hash"
	f.Strategies[0].Limits = config.StrategyLimits{MaxLossFromPeak: config.MustDecimal("0.20"), Own: []string{"max_loss_from_peak"}}
	f.Strategies[1].Limits = config.StrategyLimits{MaxLossFromPeak: config.MustDecimal("0.50")}
	return f
}

func TestABookPausesPastItsLossFromPeakAndOnlyYouResumeIt(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	f := pauseFile()
	record(t, s, "0.00")
	if _, err := Assign(ctx, s, f, "AAAA", "steady", nil, t0); err != nil {
		t.Fatal(err)
	}
	day := func(n int) time.Time { return time.Date(2026, 11, 16+n, 0, 0, 0, 0, clock.Eastern) }
	run := func(n int, close string) []Pause {
		t.Helper()
		made, err := CheckPeaks(ctx, s, f, map[string]money.Price{"AAAA": money.MustParsePrice(close)}, day(n), t0.Add(time.Duration(n)*24*time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		return made
	}
	peak := func() string {
		t.Helper()
		var v, d string
		if err := s.Reader().QueryRow(`SELECT value, trading_date FROM book_peaks WHERE strategy = 'steady'`).Scan(&v, &d); err != nil {
			return "none"
		}
		return v + " " + d
	}

	if made := run(0, "10.00"); len(made) != 0 || peak() != "100.00 2026-11-16" {
		t.Fatalf("first close: pauses %v, peak %s; want none and 100", made, peak())
	}
	if made := run(1, "9.00"); len(made) != 0 || peak() != "100.00 2026-11-16" {
		t.Fatalf("a 10%% fall: pauses %v, peak %s; want none and the peak kept", made, peak())
	}
	if made := run(2, "12.00"); len(made) != 0 || peak() != "120.00 2026-11-18" {
		t.Fatalf("a new high: pauses %v, peak %s; want the peak raised to 120", made, peak())
	}
	made := run(3, "9.50")
	if len(made) != 1 || made[0].Strategy != "steady" ||
		!strings.Contains(made[0].Reason, "steady's book was worth $95.00 at the 2026-11-19 close, 20.8% below its highest value of $120.00 at the 2026-11-18 close") ||
		!strings.Contains(made[0].Reason, "max_loss_from_peak of 20%") {
		t.Fatalf("a 20.8%% fall: pauses %+v, want steady paused with the figures", made)
	}
	paused, err := Paused(ctx, s.Reader())
	if err != nil || len(paused) != 1 || paused["steady"].Reason != made[0].Reason {
		t.Fatalf("Paused = %+v, %v; want steady", paused, err)
	}
	if again := run(4, "15.00"); len(again) != 0 || peak() != "120.00 2026-11-18" {
		t.Fatalf("while paused: pauses %v, peak %s; want no new pause and the peak untouched", again, peak())
	}

	if err := Resume(ctx, s, "steady", "  ", t0); !errors.Is(err, ErrNoReason) {
		t.Fatalf("resume without a reason: %v", err)
	}
	if err := Resume(ctx, s, "steady", strings.Repeat("x", 501), t0); !errors.Is(err, ErrNoReason) {
		t.Fatalf("resume with a 501-character reason: %v", err)
	}
	if err := Resume(ctx, s, "swing", "never paused", t0); !errors.Is(err, ErrNotPaused) {
		t.Fatalf("resume of a strategy not paused: %v", err)
	}
	if err := Resume(ctx, s, "steady", "Checked the rules; the fall was one stock's news.", t0.Add(5*24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if paused, _ := Paused(ctx, s.Reader()); len(paused) != 0 || peak() != "none" {
		t.Fatalf("after the resume: paused %v, peak %s; want neither", paused, peak())
	}
	if made := run(5, "9.00"); len(made) != 0 || peak() != "90.00 2026-11-21" {
		t.Fatalf("after the resume: pauses %v, peak %s; want the peak started again at 90", made, peak())
	}
	var log []string
	rows, err := s.Reader().Query(`SELECT strategy || ' ' || action || ' ' || source FROM strategy_pauses ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var l string
		_ = rows.Scan(&l)
		log = append(log, l)
	}
	_ = rows.Close()
	if strings.Join(log, ", ") != "steady pause nas, steady resume phone" {
		t.Errorf("pause record %v", log)
	}
	if _, err := s.Writer().Exec(`DELETE FROM strategy_pauses`); err == nil || !strings.Contains(err.Error(), "append-only") {
		t.Errorf("deleting the pause record: %v", err)
	}
}

// A book that cannot be valued, or is worth nothing, records no peak and
// never pauses; a max_loss_from_peak tightened from the phone app applies.
func TestPeaksSkipBooksWithoutAValueAndFollowTheTopLevel(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	f := pauseFile()
	record(t, s, "0.00")
	if _, err := Assign(ctx, s, f, "AAAA", "swing", nil, t0); err != nil {
		t.Fatal(err)
	}
	d := time.Date(2026, 11, 16, 0, 0, 0, 0, clock.Eastern)
	if made, err := CheckPeaks(ctx, s, f, map[string]money.Price{}, d, t0); err != nil || len(made) != 0 {
		t.Fatalf("no close: %v, %v", made, err)
	}
	var n int
	_ = s.Reader().QueryRow(`SELECT count(*) FROM book_peaks`).Scan(&n)
	if n != 0 {
		t.Fatalf("%d peaks recorded without a close or with an empty book", n)
	}
	closes := func(c string) map[string]money.Price { return map[string]money.Price{"AAAA": money.MustParsePrice(c)} }
	if _, err := CheckPeaks(ctx, s, f, closes("10.00"), d, t0); err != nil {
		t.Fatal(err)
	}
	// A 30% fall is inside swing's 50% from the file, but past the 25% it is
	// now tightened to.
	if _, err := limits.TightenStrategy(ctx, s, f, t0, "swing", "max_loss_from_peak", "0.25"); err != nil {
		t.Fatal(err)
	}
	made, err := CheckPeaks(ctx, s, f, closes("7.00"), d.AddDate(0, 0, 1), t0.Add(time.Hour))
	if err != nil || len(made) != 1 || made[0].Strategy != "swing" {
		t.Fatalf("swing under a tightened top level: %+v, %v", made, err)
	}
}
