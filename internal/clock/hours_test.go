package clock

import (
	"strings"
	"testing"
	"time"
)

// et returns the instant at "2006-01-02 15:04" US Eastern time.
func et(t *testing.T, s string) time.Time {
	t.Helper()
	d, err := time.ParseInLocation("2006-01-02 15:04", s, Eastern)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// testCalendar is a made-up 2031 calendar: Friday 3 January 2031 is a
// holiday and Thursday 26 June 2031 a half day.
func testCalendar(t *testing.T) *Calendar {
	t.Helper()
	c, err := NewCalendar(2031, 2031, []Day{
		{Date: "2031-01-03", Name: "Made-up Holiday"},
		{Date: "2031-06-26", Name: "Made-up Half Day", HalfDay: true},
	})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// The 23/5 stock session: the week opens Sunday at 21:00 ET, pauses 20:00 to
// 21:00 every day, and closes Friday at 20:00; the night before a holiday
// has no session.
func TestStockHours(t *testing.T) {
	cal := testCalendar(t)
	cases := []struct {
		at   string
		open bool
		why  string // a word the reason must hold when shut
	}{
		// Sunday 5 January 2031: the weekly open.
		{"2031-01-05 20:59", false, "Sunday"},
		{"2031-01-05 21:00", true, ""},
		{"2031-01-05 23:30", true, ""},
		{"2031-01-06 03:59", true, ""},
		// Monday: the night session hands over to the day session at 04:00.
		{"2031-01-06 04:00", true, ""},
		{"2031-01-06 09:30", true, ""},
		{"2031-01-06 16:00", true, ""},
		{"2031-01-06 19:59", true, ""},
		// The daily pause.
		{"2031-01-06 20:00", false, "pauses"},
		{"2031-01-06 20:59", false, "pauses"},
		{"2031-01-06 21:00", true, ""},
		// Friday 10 January: the weekly close at 20:00.
		{"2031-01-10 19:59", true, ""},
		{"2031-01-10 20:00", false, "pauses"},
		{"2031-01-10 21:00", false, "no night session"},
		{"2031-01-11 12:00", false, "Saturday"},
		{"2031-01-12 03:00", false, "no night session"},
		// The made-up holiday, Friday 3 January: no session the night
		// before it (Thursday from 20:00), none on it.
		{"2031-01-02 19:59", true, ""},
		{"2031-01-02 21:30", false, "Made-up Holiday"},
		{"2031-01-03 02:00", false, "Made-up Holiday"},
		{"2031-01-03 10:00", false, "Made-up Holiday"},
		{"2031-01-03 21:30", false, "no night session"}, // Friday night: the weekend follows
		// The made-up half day: trading stops at 17:00 until 21:00.
		{"2031-06-26 16:59", true, ""},
		{"2031-06-26 17:00", false, "half day"},
		{"2031-06-26 21:00", true, ""},
	}
	for _, c := range cases {
		open, why, err := cal.IsOpen(Stocks, et(t, c.at))
		if err != nil {
			t.Fatalf("%s: %v", c.at, err)
		}
		if open != c.open || (!open && !strings.Contains(why, c.why)) {
			t.Errorf("%s: IsOpen = %v, %q; want %v naming %q", c.at, open, why, c.open, c.why)
		}
	}
}

func TestRegularSession(t *testing.T) {
	cal := testCalendar(t)
	for at, want := range map[string]bool{
		"2031-01-06 09:29": false,
		"2031-01-06 09:30": true,
		"2031-01-06 15:59": true,
		"2031-01-06 16:00": false,
		"2031-01-06 21:30": false,
		"2031-06-26 12:59": true,
		"2031-06-26 13:00": false,
		"2031-01-03 10:00": false,
	} {
		got, err := cal.InRegularSession(et(t, at))
		if err != nil || got != want {
			t.Errorf("%s: InRegularSession = %v, %v; want %v", at, got, err, want)
		}
	}
}

func TestOutsideTheCalendar(t *testing.T) {
	if _, _, err := testCalendar(t).IsOpen(Stocks, et(t, "2032-01-05 10:00")); err == nil {
		t.Error("a year outside the table is not refused")
	}
	if _, _, err := testCalendar(t).IsOpen("unknown", et(t, "2031-01-06 10:00")); err == nil {
		t.Error("a market outside the table is not refused")
	}
}

func TestNeverOpenAt(t *testing.T) {
	h := MustHours(Stocks)
	for _, s := range []string{"20:00", "20:30", "20:59"} {
		tod, _ := ParseTimeOfDay(s)
		if why := h.NeverOpenAt(tod); !strings.Contains(why, "20:00 to 21:00") {
			t.Errorf("%s: NeverOpenAt = %q", s, why)
		}
	}
	for _, s := range []string{"00:00", "03:59", "04:00", "09:30", "16:00", "19:59", "21:00", "23:59"} {
		tod, _ := ParseTimeOfDay(s)
		if why := h.NeverOpenAt(tod); why != "" {
			t.Errorf("%s: NeverOpenAt = %q, want open", s, why)
		}
	}
	if h.OpenEveryDay() {
		t.Error("stocks open every day")
	}
	if why := (Hours{AlwaysOpen: true}).NeverOpenAt(At(20, 30)); why != "" {
		t.Errorf("an always-open market is shut: %q", why)
	}
}

// A night-session run belongs to the next trading date and is held the
// evening before it; every other run is held on its date.
func TestRunTime(t *testing.T) {
	h := MustHours(Stocks)
	monday := et(t, "2031-01-06 00:00")
	if got, want := h.RunTime(monday, At(21, 30)), et(t, "2031-01-05 21:30"); !got.Equal(want) {
		t.Errorf("night run = %v, want %v", got, want)
	}
	if got, want := h.RunTime(monday, At(9, 30)), et(t, "2031-01-06 09:30"); !got.Equal(want) {
		t.Errorf("day run = %v, want %v", got, want)
	}
	if got := h.TradingDateOf(et(t, "2031-01-05 21:30")); !got.Equal(monday) {
		t.Errorf("TradingDateOf(night) = %v", got)
	}
	if got := h.TradingDateOf(et(t, "2031-01-06 16:00")); !got.Equal(monday) {
		t.Errorf("TradingDateOf(day) = %v", got)
	}
}

func TestParseTimeOfDay(t *testing.T) {
	for _, bad := range []string{"", "9:30", "24:00", "09:60", "0930", "09:30:00", "ab:cd"} {
		if _, err := ParseTimeOfDay(bad); err == nil {
			t.Errorf("%q parsed", bad)
		}
	}
	got, err := ParseTimeOfDay("16:05")
	if err != nil || got != At(16, 5) || got.String() != "16:05" {
		t.Errorf("16:05 = %v, %v", got, err)
	}
}

// Crypto is always open: weekends, holidays, the stock market's daily pause
// and a half day's evening, with no night session to belong to the next day.
func TestCryptoHours(t *testing.T) {
	cal := testCalendar(t)
	h := MustHours(Crypto)
	if !h.OpenEveryDay() || h.InNight(At(23, 0)) {
		t.Fatalf("crypto hours = %+v", h)
	}
	for _, at := range []string{
		"2031-01-03 10:00", // the made-up holiday
		"2031-01-04 12:00", // Saturday
		"2031-01-05 03:00", // Sunday night
		"2031-01-06 20:30", // the stock market's daily pause
		"2031-06-26 18:00", // a half day's evening
		"2031-01-06 23:59",
	} {
		open, why, err := cal.IsOpen(Crypto, et(t, at))
		if err != nil || !open {
			t.Errorf("%s: crypto IsOpen = %v, %q, %v", at, open, why, err)
		}
	}
	// Outside the exchange calendar's years too: crypto needs no calendar.
	if open, _, err := cal.IsOpen(Crypto, et(t, "2040-01-01 00:00")); err != nil || !open {
		t.Errorf("crypto outside the calendar: %v, %v", open, err)
	}
	for _, s := range []string{"00:00", "20:30", "23:59"} {
		tod, _ := ParseTimeOfDay(s)
		if why := h.NeverOpenAt(tod); why != "" {
			t.Errorf("%s: NeverOpenAt = %q", s, why)
		}
	}
	saturday := et(t, "2031-01-04 00:00")
	if got := h.RunTime(saturday, At(23, 30)); !got.Equal(et(t, "2031-01-04 23:30")) {
		t.Errorf("crypto run at 23:30 is held at %v, not on its own date", got)
	}
	if got := h.TradingDateOf(et(t, "2031-01-04 23:30")); !got.Equal(saturday) {
		t.Errorf("TradingDateOf = %v", got)
	}
}
