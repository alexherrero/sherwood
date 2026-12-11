package clock

// The NYSE holiday table. It lists every weekday the exchange is closed all
// day, and every early-close half day, for each year from nyseFirstYear to
// nyseLastYear. Any weekday in those years that is not listed is a regular
// session.
//
// Sources:
//   - 2025: NYSE Group, "NYSE Group Announces 2025, 2026 and 2027 Holiday and
//     Early Closings Calendar", 8 November 2024
//     (https://ir.theice.com/press/news-details/2024/NYSE-Group-Announces-2025-2026-and-2027-Holiday-and-Early-Closings-Calendar/default.aspx),
//     and for 9 January 2025, NYSE Group, "The New York Stock Exchange Will
//     Close Markets on January 9 to Honor the Passing of Former President
//     Jimmy Carter on National Day of Mourning", 30 December 2024
//     (https://ir.theice.com/press/news-details/2024/The-New-York-Stock-Exchange-Will-Close-Markets-on-January-9-to-Honor-the-Passing-of-Former-President-Jimmy-Carter-on-National-Day-of-Mourning/default.aspx).
//   - 2026 and 2027: NYSE Group, "NYSE Group Announces 2026, 2027 and 2028
//     Holiday and Early Closings Calendar", 23 December 2025 (also published
//     at https://www.nyse.com/markets/hours-calendars).
//
// Notes on 2025:
//   - 9 January was a one-off closure, the National Day of Mourning for
//     former President Carter. No standing rule gives it; the table's rule
//     test lists it as an unscheduled closure.
//   - Friday 26 December was a regular session. The federal government closed
//     that day by executive order, but the exchange said on 18 December 2025
//     that its hours were unchanged on 24 and 26 December.
//
// Notes from the 2026–2028 release:
//   - New Year's Day 2028 falls on a Saturday and is not observed, so Friday
//     31 December 2027 is a regular session.
//   - Juneteenth 2027 (a Saturday) is observed on Friday 18 June; Independence
//     Day 2027 (a Sunday) on Monday 5 July; Christmas 2027 (a Saturday) on
//     Friday 24 December.
//
// Updating it each year: the exchange publishes the next years' calendar each
// December. Add the new year's closures and half days below, move
// nyseLastYear on, and check every date against the exchange's own page.
// Calendar.CheckCoverage refuses from 1 December when next year is missing,
// so the update cannot be forgotten.
const (
	nyseFirstYear = 2025
	nyseLastYear  = 2027
)

var nyseDays = []Day{
	// 2025
	{Date: "2025-01-01", Name: "New Year's Day"},
	{Date: "2025-01-09", Name: "National Day of Mourning for President Carter"},
	{Date: "2025-01-20", Name: "Martin Luther King, Jr. Day"},
	{Date: "2025-02-17", Name: "Washington's Birthday"},
	{Date: "2025-04-18", Name: "Good Friday"},
	{Date: "2025-05-26", Name: "Memorial Day"},
	{Date: "2025-06-19", Name: "Juneteenth National Independence Day"},
	{Date: "2025-07-03", Name: "Day before Independence Day", HalfDay: true},
	{Date: "2025-07-04", Name: "Independence Day"},
	{Date: "2025-09-01", Name: "Labor Day"},
	{Date: "2025-11-27", Name: "Thanksgiving Day"},
	{Date: "2025-11-28", Name: "Day after Thanksgiving", HalfDay: true},
	{Date: "2025-12-24", Name: "Christmas Eve", HalfDay: true},
	{Date: "2025-12-25", Name: "Christmas Day"},

	// 2026
	{Date: "2026-01-01", Name: "New Year's Day"},
	{Date: "2026-01-19", Name: "Martin Luther King, Jr. Day"},
	{Date: "2026-02-16", Name: "Washington's Birthday"},
	{Date: "2026-04-03", Name: "Good Friday"},
	{Date: "2026-05-25", Name: "Memorial Day"},
	{Date: "2026-06-19", Name: "Juneteenth National Independence Day"},
	{Date: "2026-07-03", Name: "Independence Day (observed)"},
	{Date: "2026-09-07", Name: "Labor Day"},
	{Date: "2026-11-26", Name: "Thanksgiving Day"},
	{Date: "2026-11-27", Name: "Day after Thanksgiving", HalfDay: true},
	{Date: "2026-12-24", Name: "Christmas Eve", HalfDay: true},
	{Date: "2026-12-25", Name: "Christmas Day"},

	// 2027
	{Date: "2027-01-01", Name: "New Year's Day"},
	{Date: "2027-01-18", Name: "Martin Luther King, Jr. Day"},
	{Date: "2027-02-15", Name: "Washington's Birthday"},
	{Date: "2027-03-26", Name: "Good Friday"},
	{Date: "2027-05-31", Name: "Memorial Day"},
	{Date: "2027-06-18", Name: "Juneteenth National Independence Day (observed)"},
	{Date: "2027-07-05", Name: "Independence Day (observed)"},
	{Date: "2027-09-06", Name: "Labor Day"},
	{Date: "2027-11-25", Name: "Thanksgiving Day"},
	{Date: "2027-11-26", Name: "Day after Thanksgiving", HalfDay: true},
	{Date: "2027-12-24", Name: "Christmas Day (observed)"},
}

var nyse = mustCalendar(NewCalendar(nyseFirstYear, nyseLastYear, nyseDays))

// NYSE returns the New York Stock Exchange calendar built from the table
// above. The calendar is shared and never changes.
func NYSE() *Calendar { return nyse }

func mustCalendar(c *Calendar, err error) *Calendar {
	if err != nil {
		panic(err)
	}
	return c
}
