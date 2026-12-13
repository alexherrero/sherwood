package books

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/alexherrero/sherwood/internal/clock"
	"github.com/alexherrero/sherwood/internal/money"
)

// Every symbol, strategy and amount here is made up.

func TestEachBookIsValuedAfterARunWithItsPeak(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	f := file("0.40", "0.30")
	day := func(n int) time.Time { return time.Date(2026, 11, 16+n, 0, 0, 0, 0, clock.Eastern) }
	closes := func(c string) map[string]money.Price { return map[string]money.Price{"AAAA": money.MustParsePrice(c)} }
	run := func(n int, c map[string]money.Price, job string) []Value {
		t.Helper()
		made, err := RecordValues(ctx, s, f, c, day(n), job, t0.Add(time.Duration(n)*24*time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		return made
	}
	rows := func() []string {
		t.Helper()
		r, err := s.Reader().Query(`SELECT trading_date, run, strategy, coalesce(cash, ''), coalesce(holdings_value, ''),
			coalesce(value, ''), coalesce(peak, ''), skipped FROM book_values ORDER BY id`)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = r.Close() }()
		var out []string
		for r.Next() {
			var d, job, name, cash, held, value, peak, skipped string
			if err := r.Scan(&d, &job, &name, &cash, &held, &value, &peak, &skipped); err != nil {
				t.Fatal(err)
			}
			if skipped != "" {
				out = append(out, d+" "+job+" "+name+" skipped: "+skipped)
				continue
			}
			out = append(out, d+" "+job+" "+name+" "+cash+"+"+held+"="+value+" peak "+peak)
		}
		return out
	}

	// Before anything is imported there are no books to value.
	if made := run(0, closes("10.00"), "after-close"); len(made) != 0 || len(rows()) != 0 {
		t.Fatalf("before an import: %v, rows %v; want nothing", made, rows())
	}

	// 10 AAAA and 1000.00 of cash are imported; steady gets 800.00 and swing
	// 200.00 of it, and steady 4 of the shares.
	record(t, s, "1000.00")
	if _, err := StartingCash(ctx, s, f, usd("2000.00"), t0); err != nil {
		t.Fatal(err)
	}
	four := money.MustParseQuantity("4")
	if _, err := Assign(ctx, s, f, "AAAA", "steady", &four, t0); err != nil {
		t.Fatal(err)
	}

	made := run(0, closes("10.00"), "after-close")
	if len(made) != 3 || made[0].Strategy != "steady" || made[0].Value.String() != "840.00" {
		t.Fatalf("first run made %+v", made)
	}
	run(1, closes("12.00"), "after-close")
	run(2, closes("8.00"), "after-close")
	// No checked close: the books holding AAAA are skipped, swing is valued.
	run(3, map[string]money.Price{}, "after-close")
	// The same date and job again adds nothing; another job the same date
	// gets its own rows.
	if made := run(3, closes("9.00"), "after-close"); len(made) != 0 {
		t.Errorf("a second after-close for the date made %+v, want nothing", made)
	}
	run(3, closes("9.00"), "made-up-scheduled-run")

	want := []string{
		"2026-11-16 after-close steady 800.00+40.00=840.00 peak 840.00",
		"2026-11-16 after-close swing 200.00+0.00=200.00 peak 200.00",
		"2026-11-16 after-close unassigned 0.00+60.00=60.00 peak 60.00",
		"2026-11-17 after-close steady 800.00+48.00=848.00 peak 848.00",
		"2026-11-17 after-close swing 200.00+0.00=200.00 peak 200.00",
		"2026-11-17 after-close unassigned 0.00+72.00=72.00 peak 72.00",
		"2026-11-18 after-close steady 800.00+32.00=832.00 peak 848.00",
		"2026-11-18 after-close swing 200.00+0.00=200.00 peak 200.00",
		"2026-11-18 after-close unassigned 0.00+48.00=48.00 peak 72.00",
		"2026-11-19 after-close steady skipped: no checked close for AAAA",
		"2026-11-19 after-close swing 200.00+0.00=200.00 peak 200.00",
		"2026-11-19 after-close unassigned skipped: no checked close for AAAA",
		"2026-11-19 made-up-scheduled-run steady 800.00+36.00=836.00 peak 848.00",
		"2026-11-19 made-up-scheduled-run swing 200.00+0.00=200.00 peak 200.00",
		"2026-11-19 made-up-scheduled-run unassigned 0.00+54.00=54.00 peak 72.00",
	}
	if got := rows(); !reflect.DeepEqual(got, want) {
		t.Errorf("rows:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	// ReadValues gives the same rows back.
	read, err := ReadValues(ctx, s.Reader())
	if err != nil {
		t.Fatal(err)
	}
	var again []string
	for _, v := range read {
		line := v.Date.Format(clock.DateLayout) + " " + v.Run + " " + v.Strategy
		if v.Skipped != "" {
			line += " skipped: " + v.Skipped
		} else {
			line += " " + v.Cash.String() + "+" + v.Holdings.String() + "=" + v.Value.String() + " peak " + v.Peak.String()
		}
		again = append(again, line)
	}
	if !reflect.DeepEqual(again, want) {
		t.Errorf("ReadValues:\n%s\nwant:\n%s", strings.Join(again, "\n"), strings.Join(want, "\n"))
	}

	// A book the file no longer names is still valued, after the file's
	// strategies and before the unassigned book.
	f = file("0.40")
	made = run(4, closes("10.00"), "after-close")
	var names []string
	for _, v := range made {
		names = append(names, v.Strategy)
	}
	if strings.Join(names, " ") != "steady swing unassigned" {
		t.Errorf("with swing gone from the file, valued %v", names)
	}
}
