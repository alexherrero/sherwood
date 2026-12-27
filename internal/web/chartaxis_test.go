package web

import (
	"slices"
	"testing"
	"time"
)

// Every amount here is made up.

func TestAShortRecordIsAShortLineOnALongRange(t *testing.T) {
	f, _ := newTradingFixture(t)
	f.bookValue("example-trend", "2026-11-02", "1000.00", "1000.00", "")
	f.bookValue("example-trend", "2026-11-09", "1010.00", "1010.00", "")
	f.bookValue("example-trend", "2026-11-16", "1020.00", "1020.00", "")

	// Fourteen days are recorded: of 31, 92, 365, and all of them.
	for _, c := range []struct {
		rng        string
		days       int
		from       string
		partRecord bool
	}{
		{"1m", 31, "Fri 16 Oct 2026", true},
		{"3m", 92, "Sun 16 Aug 2026", true},
		{"1y", 365, "Sun 16 Nov 2025", true},
		{"all", 14, "Mon 2 Nov 2026", false},
	} {
		for page, width := range map[string]int{"/": chartPlot, "/strategies/example-trend": chartWidth} {
			body := f.page(page + "?range=" + c.rng)
			want := []int{(c.days - 14) * width / c.days, (c.days - 7) * width / c.days, width}
			// The clocks went back on 1 November, so a day is an hour out.
			near := func(a, b int) bool { return a-b <= 1 && b-a <= 1 }
			if got := readOf(t, body).X; !slices.EqualFunc(got, want, near) {
				t.Errorf("%s over %s: the points are at %v, want %v", page, c.rng, got, want)
			}
			wantIn(t, body, `<p class="chart-axis"><span>`+c.from+`</span> <span class="visually-hidden">to</span> <span>Mon 16 Nov 2026</span></p>`)
			since := "Records start Mon 2 Nov 2026."
			if c.partRecord {
				wantIn(t, body, since)
			} else {
				wantNotIn(t, body, since)
			}
		}
	}
}

func TestAStocksShortHistoryIsAShortLine(t *testing.T) {
	f := stockFixture(t)
	// Closes from 20 October to 13 November reach nearly all of a month, and
	// a year holds little more.
	month, year := readOf(t, f.page("/stock/AAAA?range=1m")).X, readOf(t, f.page("/stock/AAAA?range=1y")).X
	if month[len(month)-1] != chartWidth || year[len(year)-1] != chartWidth {
		t.Errorf("a range does not end at the right-hand edge: %v, %v", month, year)
	}
	if year[0] < chartWidth/2 || month[0] > chartWidth/4 {
		t.Errorf("a month starts at %d and a year at %d across", month[0], year[0])
	}
}

func TestATimeAxisStartsAtTheFirstPointWhenNothingIsMissing(t *testing.T) {
	d := func(s string) time.Time { return date(t, s) }
	for _, c := range []struct {
		name  string
		dates []time.Time
		from  time.Time
		want  []int
		since string
		ok    bool
	}{
		{"a range that opens on a long weekend", []time.Time{d("2026-09-08"), d("2026-09-13"), d("2026-09-18")}, d("2026-09-04"), []int{0, 50, 100}, "", true},
		{"a record that starts part way", []time.Time{d("2026-09-14"), d("2026-09-24")}, d("2026-09-04"), []int{50, 100}, "Mon 14 Sep 2026", true},
		{"the whole record", []time.Time{d("2026-09-14"), d("2026-09-24")}, time.Time{}, []int{0, 100}, "", true},
		{"one date", []time.Time{d("2026-09-14")}, time.Time{}, nil, "", false},
		{"no dates", nil, d("2026-09-14"), nil, "", false},
		{"one moment twice", []time.Time{d("2026-09-14"), d("2026-09-14")}, d("2026-01-01"), nil, "", false},
	} {
		got, a, ok := timeAxis(c.dates, c.from, 100, day)
		if ok != c.ok || !slices.Equal(got, c.want) || a.Since != c.since {
			t.Errorf("%s: %v since %q, %v; want %v since %q, %v", c.name, got, a.Since, ok, c.want, c.since, c.ok)
		}
	}
}
