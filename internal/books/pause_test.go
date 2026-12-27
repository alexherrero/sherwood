package books

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/alexherrero/sherwood/internal/clock"
	"github.com/alexherrero/sherwood/internal/config"
	"github.com/alexherrero/sherwood/internal/holdings"
	"github.com/alexherrero/sherwood/internal/limits"
	"github.com/alexherrero/sherwood/internal/money"
	"github.com/alexherrero/sherwood/internal/store"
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

// checkedClose stores symbol's agreed close on date, as the after-close run does.
func checkedClose(t *testing.T, s *store.Store, symbol, date, close string) {
	t.Helper()
	at := store.FormatTime(t0)
	for _, q := range []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO price_days (trading_date, primary_source, check_source, tolerance, usable, detail, checked_at)
			VALUES (?, 'primary', 'check', '0.01', 1, '', ?)`, []any{date, at}},
		{`INSERT INTO price_bars (symbol, trading_date, source, open, high, low, close, volume, fetched_at)
			VALUES (?, ?, 'primary', ?, ?, ?, ?, 1000, ?)`, []any{symbol, date, close, close, close, close, at}},
		{`INSERT INTO price_checks (trading_date, symbol, held, outcome, halt, detail) VALUES (?, ?, 1, 'agreed', 0, '')`, []any{date, symbol}},
	} {
		if _, err := s.Writer().Exec(q.sql, q.args...); err != nil {
			t.Fatal(err)
		}
	}
}

// setPeak records name's highest value, reached at the 13 November close.
func setPeak(t *testing.T, s *store.Store, name, value string) {
	t.Helper()
	if _, err := s.Writer().Exec(`INSERT INTO book_peaks (strategy, value, trading_date) VALUES (?, ?, '2026-11-13')`, name, value); err != nil {
		t.Fatal(err)
	}
}

func peakIn(t *testing.T, s *store.Store, name string) string {
	t.Helper()
	var v string
	if err := s.Reader().QueryRow(`SELECT value FROM book_peaks WHERE strategy = ?`, name).Scan(&v); errors.Is(err, sql.ErrNoRows) {
		return "none"
	} else if err != nil {
		t.Fatal(err)
	}
	return v
}

// lose takes amount out of strategy's cash, as fees or a losing trade do.
func lose(t *testing.T, s *store.Store, strategy, amount string) {
	t.Helper()
	if err := inTx(context.Background(), s, func(tx *sql.Tx) error {
		bk, err := holdings.ReadBook(context.Background(), tx)
		if err != nil {
			return err
		}
		bk.Charge(strategy, usd(amount))
		_, _, err = bk.Write(context.Background(), tx, holdings.SourceFills, t0.Add(time.Minute))
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

// fund runs fund-books for the capitals in f.
func fund(t *testing.T, s *store.Store, f *config.Strategy, at time.Time) {
	t.Helper()
	given, err := ReadGiven(context.Background(), s.Reader(), f)
	if err != nil {
		t.Fatal(err)
	}
	moves, err := Plan(current(t, s), f, given)
	if err != nil {
		t.Fatal(err)
	}
	if err := Fund(context.Background(), s, f, moves, at); err != nil {
		t.Fatal(err)
	}
}

// Changing a strategy's capital leaves its book as far below its highest
// value as it was: taking money out is no loss, and putting money in hides
// none.
func TestACapitalChangeIsNeitherALossNorAGain(t *testing.T) {
	for _, tt := range []struct {
		name, capital, peak string // steady's new capital, and its peak after
		spent, close        string // BBBB bought at 10.00, and its newest close
		highest             string // before the change
		worth               string // BBBB's close at the next check
		pauses              bool
	}{
		{name: "half taken out, nothing lost", capital: "250.00", highest: "500.00", peak: "250.00"},
		{name: "half taken out, 10% down", capital: "275.00", highest: "555.55555556", peak: "305.55555556"},
		{name: "doubled, 10% down", capital: "1000.00", highest: "555.55555556", peak: "1111.11111112"},
		// 200.00 of cash and 30 shares at 8.00 are 440.00, 12% below 500.00.
		{name: "taken out beside shares that fell", capital: "400.00", spent: "300.00", close: "8.00", highest: "500.00",
			peak: "386.36363636", worth: "8.00"},
		{name: "a real loss after money came out", capital: "400.00", spent: "300.00", close: "8.00", highest: "500.00",
			peak: "386.36363636", worth: "6.50", pauses: true},
		// Without the change the book would be 24% down, so money put in must
		// not hide it.
		{name: "a real loss after money went in", capital: "1000.00", spent: "300.00", close: "8.00", highest: "500.00",
			peak: "1068.18181818", worth: "4.00", pauses: true},
		{name: "a holding with no close counts at its cost", capital: "400.00", spent: "300.00", highest: "500.00",
			peak: "400.00", worth: "10.00"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()
			s := open(t)
			f := pauseFile()
			record(t, s, "2000.00")
			if _, err := FundNew(ctx, s, f, t0); err != nil {
				t.Fatal(err)
			}
			if tt.spent != "" {
				spend(t, s, "steady", tt.spent)
			}
			if tt.close != "" {
				checkedClose(t, s, "BBBB", "2026-11-16", tt.close)
			}
			setPeak(t, s, "steady", tt.highest)
			setPeak(t, s, "swing", "510.00")
			f.Strategies[0].Capital = usd(tt.capital)
			fund(t, s, f, t0.Add(time.Hour))
			if got := peakIn(t, s, "steady"); got != tt.peak {
				t.Errorf("steady's highest value is %s, want %s", got, tt.peak)
			}
			if got := peakIn(t, s, "swing"); got != "510.00" {
				t.Errorf("swing's highest value is %s; its capital did not change", got)
			}
			closes := map[string]money.Price{}
			if tt.worth != "" {
				closes["BBBB"] = money.MustParsePrice(tt.worth)
			}
			made, err := CheckPeaks(ctx, s, f, closes, time.Date(2026, 11, 17, 0, 0, 0, 0, clock.Eastern), t0.Add(24*time.Hour))
			if err != nil {
				t.Fatal(err)
			}
			if (len(made) == 1) != tt.pauses {
				t.Fatalf("pauses %+v, want a pause: %v", made, tt.pauses)
			}
			if tt.pauses && !strings.Contains(made[0].Reason, "at the 2026-11-13 close (counting the capital moved in or out from that day on), which reaches") {
				t.Errorf("the reason does not say the highest value counts the move: %s", made[0].Reason)
			}
		})
	}
}

// A book emptied of its last dollar has no fall to keep, so its highest value
// starts again; and money put back later is not measured against the old one.
// It empties when its losses are at least the capital it is lowered to.
func TestAnEmptiedBookStartsItsHighestValueAgain(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	f := pauseFile()
	record(t, s, "2000.00")
	if _, err := FundNew(ctx, s, f, t0); err != nil {
		t.Fatal(err)
	}
	setPeak(t, s, "steady", "500.00")
	lose(t, s, "steady", "90.00")
	f.Strategies[0].Capital = usd("50.00")
	fund(t, s, f, t0.Add(time.Hour))
	if got := peakIn(t, s, "steady"); got != "none" {
		t.Errorf("an empty book's highest value is %s, want none", got)
	}
	f.Strategies[0].Capital = usd("150.00")
	fund(t, s, f, t0.Add(2*time.Hour))
	if made, err := CheckPeaks(ctx, s, f, nil, time.Date(2026, 11, 17, 0, 0, 0, 0, clock.Eastern), t0.Add(24*time.Hour)); err != nil || len(made) != 0 {
		t.Fatalf("pauses %+v, %v; want none", made, err)
	}
	if got := peakIn(t, s, "steady"); got != "60.00" {
		t.Errorf("the highest value starts again at %s, want 60.00", got)
	}
}

// A run that starts late reads the books as they stood at its own time. When
// the capital moved after that, the highest value already counts the move and
// the book may not, so the check waits for the next run.
func TestALateRunLeavesAStrategyWhoseCapitalMovedSince(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	f := pauseFile()
	record(t, s, "2000.00")
	if _, err := FundNew(ctx, s, f, t0); err != nil {
		t.Fatal(err)
	}
	setPeak(t, s, "steady", "500.00")
	due := t0.Add(30 * time.Second)
	spend(t, s, "swing", "10.00") // a later snapshot, which the move below revises
	f.Strategies[0].Capital = usd("1500.00")
	fund(t, s, f, t0.Add(2*time.Minute))
	day := time.Date(2026, 11, 16, 0, 0, 0, 0, clock.Eastern)
	late := Scope{AsOf: due}
	if made, err := late.CheckPeaks(ctx, s, f, nil, day, t0.Add(time.Hour)); err != nil || len(made) != 0 {
		t.Fatalf("the late run's pauses %+v, %v; want none", made, err)
	}
	if got := peakIn(t, s, "steady"); got != "1500.00" {
		t.Errorf("the highest value is %s, want 1500.00", got)
	}

	// Taken out instead, the old, larger book must not raise it back.
	f.Strategies[0].Capital = usd("200.00")
	fund(t, s, f, t0.Add(3*time.Minute))
	if made, err := late.CheckPeaks(ctx, s, f, nil, day, t0.Add(time.Hour)); err != nil || len(made) != 0 {
		t.Fatalf("the late run's pauses %+v, %v; want none", made, err)
	}
	if got := peakIn(t, s, "steady"); got != "200.00" {
		t.Errorf("the highest value is %s, want 200.00", got)
	}
}
