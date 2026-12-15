package clock

import (
	"fmt"
	"time"
)

// TimeOfDay is a time of day in US Eastern time, as minutes after midnight:
// 0 is 00:00 and 1439 is 23:59.
type TimeOfDay int

// At builds a time of day from an hour and a minute.
func At(hour, minute int) TimeOfDay { return TimeOfDay(hour*60 + minute) }

// ParseTimeOfDay reads "HH:MM", 00:00 to 23:59, with two digits each.
func ParseTimeOfDay(s string) (TimeOfDay, error) {
	if len(s) != 5 || s[2] != ':' {
		return 0, fmt.Errorf("clock: %q is not a time of day written HH:MM", s)
	}
	t, err := time.Parse("15:04", s)
	if err != nil {
		return 0, fmt.Errorf("clock: %q is not a time of day written HH:MM", s)
	}
	return At(t.Hour(), t.Minute()), nil
}

// Hour is the time of day's hour, 0 to 23.
func (t TimeOfDay) Hour() int { return int(t) / 60 }

// Minute is the time of day's minute within its hour, 0 to 59.
func (t TimeOfDay) Minute() int { return int(t) % 60 }

// String writes the time of day as HH:MM.
func (t TimeOfDay) String() string { return fmt.Sprintf("%02d:%02d", t.Hour(), t.Minute()) }

// On returns the time of day on date's Eastern calendar date.
func (t TimeOfDay) On(date time.Time) time.Time {
	y, m, d := date.In(Eastern).Date()
	return time.Date(y, m, d, t.Hour(), t.Minute(), 0, 0, Eastern)
}

func timeOfDayOf(t time.Time) TimeOfDay {
	e := t.In(Eastern)
	return At(e.Hour(), e.Minute())
}

// Market names a market whose trading hours the hours table holds.
type Market string

// The markets. Stocks covers stocks, ETFs and bond ETFs, which all trade in
// the one US equity session. Crypto is the coins on the allowed list
// (package coins), which trade every minute of every day.
const (
	Stocks Market = "stocks"
	Crypto Market = "crypto"
)

// Hours are one market's trading hours, every time of day in US Eastern time.
// A market that is AlwaysOpen trades every minute of every day and needs
// nothing else; the rest describe a weekday market on the exchange calendar.
type Hours struct {
	Market Market
	// AlwaysOpen marks a market with no closed hours, weekends included.
	AlwaysOpen bool

	// The regular session: the opening and closing auctions, when market
	// orders are taken. A half day closes it early.
	RegularOpen, RegularClose, HalfDayRegularClose TimeOfDay

	// The day session runs from DayOpen to DayClose on each trading day
	// (HalfDayClose on a half day): pre-market, the regular session and
	// after-hours together.
	DayOpen, DayClose, HalfDayClose TimeOfDay

	// The night session runs from NightOpen on one calendar day to
	// NightClose the next, and only when that next day is a trading day:
	// it belongs to that next day's trading date. So the week opens with
	// Sunday night's session, Friday's day session closes it, and the
	// night before a holiday has no session. Between DayClose and NightOpen
	// the market pauses every day.
	NightOpen, NightClose TimeOfDay

	// Source says where the hours come from.
	Source string
}

// hoursTable is the one table of market hours.
//
// The stock market's 23/5 session. Sources, read 14 December 2026:
//
//   - The exchanges' schedule, which sets the daily pause: Nasdaq's rule
//     change for its 23/5 market (Federal Register vol. 91 no. 72, 15 April
//     2026, https://www.govinfo.gov/content/pkg/FR-2026-04-15/html/2026-07259.htm):
//     a day session from 4:00 a.m. to 8:00 p.m. ET on business days, a night
//     session from 9:00 p.m. to 4:00 a.m. ET the next calendar day when that
//     day is a business day, trading paused from 8:00 to 9:00 p.m., the
//     week opening Sunday at 9:00 p.m. and closing Friday at 8:00 p.m. A
//     closure starts at 8:00 p.m. the evening before the holiday; trading
//     resumes at 9:00 p.m. on the holiday (Sunday when it is a Friday). The
//     U.S. exchanges started this schedule on Sunday 6 December 2026
//     (https://www.nasdaq.com/23-5-trading).
//   - The broker's own hours: Robinhood, "Robinhood 24 Hour Market"
//     (https://robinhood.com/us/en/support/articles/24hour-market): open from
//     Sunday 8 PM ET through Friday 8 PM ET, limit orders only, with
//     extended hours 7 AM to 8 PM and the regular session 9:30 AM to 4 PM;
//     on a half day orders execute until 5 PM. The broker's page names no
//     daily pause, so the table takes the exchanges' 8:00 to 9:00 p.m.
//     pause and their 9:00 p.m. Sunday open: the narrower of the two, so
//     sherwood never sends into an hour either one is shut.
//
// The regular session and the half-day early close are the NYSE's, as in
// the holiday table.
var hoursTable = map[Market]Hours{
	Stocks: {
		Market:              Stocks,
		RegularOpen:         At(9, 30),
		RegularClose:        At(16, 0),
		HalfDayRegularClose: At(13, 0),
		DayOpen:             At(4, 0),
		DayClose:            At(20, 0),
		HalfDayClose:        At(17, 0),
		NightOpen:           At(21, 0),
		NightClose:          At(4, 0),
		Source:              "Nasdaq 23/5 rule (Federal Register 2026-07259) and Robinhood 24 Hour Market",
	},
	// Crypto trades around the clock, weekends and holidays included, at the
	// broker (Robinhood Crypto: "24 hours a day, 7 days a week") and at both
	// price sources. It has no regular session, no pause and no calendar.
	Crypto: {
		Market:     Crypto,
		AlwaysOpen: true,
		Source:     "Robinhood Crypto trades 24 hours a day, 7 days a week",
	},
}

// HoursOf returns a market's hours from the table.
func HoursOf(m Market) (Hours, bool) {
	h, ok := hoursTable[m]
	return h, ok
}

// MustHours returns a market's hours, panicking on a market the table does
// not have: a programming error.
func MustHours(m Market) Hours {
	h, ok := HoursOf(m)
	if !ok {
		panic("clock: no hours for market " + string(m))
	}
	return h
}

// NeverOpenAt says why the market is shut at this time of day on every
// trading date, or "" when it is open then on a full trading day. A run set
// at such a time could never trade, so the strategy file refuses it.
func (h Hours) NeverOpenAt(t TimeOfDay) string {
	if h.AlwaysOpen {
		return ""
	}
	if t >= h.DayClose && t < h.NightOpen {
		return fmt.Sprintf("the %s market pauses every day from %s to %s ET", h.Market, h.DayClose, h.NightOpen)
	}
	return ""
}

// OpenEveryDay reports whether the market trades on weekends and holidays.
func (h Hours) OpenEveryDay() bool { return h.AlwaysOpen }

// InNight reports whether the time of day starts a night session run: it is
// held on the evening before the trading date it belongs to.
func (h Hours) InNight(t TimeOfDay) bool {
	return !h.AlwaysOpen && t >= h.NightOpen
}

// RunTime is when a run set at time of day t for a trading date is held: on
// the date itself, or on the evening before it for a time in the night
// session's evening part, which belongs to the next day's trading date.
func (h Hours) RunTime(date time.Time, t TimeOfDay) time.Time {
	if h.InNight(t) {
		y, m, d := date.In(Eastern).Date()
		return t.On(time.Date(y, m, d-1, 12, 0, 0, 0, Eastern))
	}
	return t.On(date)
}

// TradingDateOf is the trading date a run at instant at belongs to: its own
// Eastern date, or the next calendar date for a time in the night session's
// evening part. It is the inverse of RunTime.
func (h Hours) TradingDateOf(at time.Time) time.Time {
	if h.InNight(timeOfDayOf(at)) {
		y, m, d := at.In(Eastern).Date()
		return time.Date(y, m, d+1, 0, 0, 0, 0, Eastern)
	}
	return DateOf(at)
}

// IsOpen reports whether the market trades at t. On a closed instant it
// says why: the daily pause, a weekend, a holiday or a half day's early
// close.
func (c *Calendar) IsOpen(m Market, t time.Time) (open bool, why string, err error) {
	h, ok := HoursOf(m)
	if !ok {
		return false, "", fmt.Errorf("clock: no hours for market %q", m)
	}
	if h.AlwaysOpen {
		return true, "", nil
	}
	tod := timeOfDayOf(t)
	today := civilOf(t)
	trading := func(k civil) (bool, string, error) {
		_, _, reason, err := c.day(k)
		return err == nil && reason == "", reason, err
	}
	switch {
	case tod >= h.NightOpen:
		next := civilOf(time.Date(today.y, today.m, today.d+1, 12, 0, 0, 0, Eastern))
		ok, reason, err := trading(next)
		if err != nil || ok {
			return ok, "", err
		}
		return false, fmt.Sprintf("there is no night session before %s (%s)", next, reason), nil
	case tod < h.NightClose:
		ok, reason, err := trading(today)
		if err != nil || ok {
			return ok, "", err
		}
		return false, fmt.Sprintf("there is no night session into %s (%s)", today, reason), nil
	}
	e, listed, reason, err := c.day(today)
	if err != nil {
		return false, "", err
	}
	if reason != "" {
		return false, fmt.Sprintf("the market is closed on %s (%s)", today, reason), nil
	}
	closes := h.DayClose
	if listed && e.HalfDay {
		closes = h.HalfDayClose
	}
	switch {
	case tod < h.DayOpen:
		return false, fmt.Sprintf("the day session opens at %s ET", h.DayOpen), nil
	case tod >= closes && tod < h.NightOpen:
		if closes != h.DayClose {
			return false, fmt.Sprintf("%s is a half day (%s): trading stops at %s ET until the night session at %s ET",
				today, e.Name, closes, h.NightOpen), nil
		}
		return false, fmt.Sprintf("trading pauses every day from %s to %s ET", h.DayClose, h.NightOpen), nil
	}
	return true, "", nil
}

// InRegularSession reports whether t falls in the stock market's regular
// session: from its open to its close (the early close on a half day) on a
// trading day. An order sent outside it is an extended-hours order.
func (c *Calendar) InRegularSession(t time.Time) (bool, error) {
	open, err := c.IsTradingDay(t)
	if err != nil || !open {
		return false, err
	}
	s, err := c.Session(t)
	if err != nil {
		return false, err
	}
	return !t.Before(s.Open) && t.Before(s.Close), nil
}
