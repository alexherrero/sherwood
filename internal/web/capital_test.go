package web

import (
	"context"
	"database/sql"
	"strings"
	"testing"

	"github.com/alexherrero/sherwood/internal/books"
	"github.com/alexherrero/sherwood/internal/holdings"
	"github.com/alexherrero/sherwood/internal/limits"
	"github.com/alexherrero/sherwood/internal/money"
)

// Every strategy and amount here is made up.

// capital moves what brings strategy's capital from before to after, as
// fund-books does; before "" is its first funding.
func (f *fixture) capital(strategy, before, after string) {
	f.t.Helper()
	f.changeBook(func(ctx context.Context, tx *sql.Tx, bk *holdings.Book) error {
		moved := money.MustParseMoney(after)
		if before != "" {
			moved = moved.Sub(money.MustParseMoney(before))
		}
		from, to := holdings.Unassigned, strategy
		if moved.IsNegative() {
			from, to, moved = to, from, money.Money{}.Sub(moved)
		}
		if err := bk.MoveCash(from, to, moved); err != nil {
			return err
		}
		if err := bk.WriteMoves(ctx, tx); err != nil {
			return err
		}
		return limits.RecordChange(ctx, tx, f.clock.Now(), books.Setting{Strategy: strategy, Kind: books.KindCapital}.Name(),
			before, after, limits.NAS)
	})
}

// recorded records every value of a day, strategy by strategy, that evening.
func (f *fixture) recorded(date string, values map[string]string) {
	f.t.Helper()
	f.setNow(f.t, date+" 16:35")
	for name, v := range values {
		f.bookValue(name, date, v, v, "")
	}
}

const notCounted = "Money moved in or out is not counted as a gain or a loss."

// between is the text of body from from up to to.
func between(t *testing.T, body, from, to string) string {
	t.Helper()
	i := strings.Index(body, from)
	if i < 0 {
		t.Fatalf("the page has no %q", from)
	}
	j := strings.Index(body[i:], to)
	if j < 0 {
		t.Fatalf("the page has no %q after %q", to, from)
	}
	return body[i : i+j]
}

// Money put into a strategy or taken out of it is neither a gain nor a loss
// on any page, and what the strategy did make or lose still shows.
func TestACapitalChangeIsNotAReturn(t *testing.T) {
	for _, c := range []struct {
		name, to         string // example-trend's capital, 1000.00 before
		first, last      string // its values on 13 November and 16 November; 1000.00 on 12 November
		worth            string // the last one on the page
		returned, worst  string
		unassigned, left string // the unassigned money on those days, 9000.00 on 12 November
		said             string
	}{
		{name: "raised, nothing made", to: "2000.00", first: "1000.00", last: "2000.00", worth: "$2,000.00", returned: "0.0%",
			worst: "0.0%", unassigned: "9000.00", left: "8000.00", said: "0.0% without the $1,000.00 moved in."},
		{name: "lowered, nothing lost", to: "400.00", first: "1000.00", last: "400.00", worth: "$400.00", returned: "0.0%",
			worst: "0.0%", unassigned: "9000.00", left: "9600.00", said: "0.0% without the $600.00 moved out."},
		// Up 10%, then half of the 1100.00 out, then the 550.00 left up 10%.
		{name: "lowered between two gains", to: "450.00", first: "1100.00", last: "605.00", worth: "$605.00", returned: "+21.0%",
			worst: "0.0%", unassigned: "9000.00", left: "9550.00", said: "&#43;21.0% without the $550.00 moved out."},
		// Down 20%, then doubled, then down 10% more: 28% in all.
		{name: "raised between two losses", to: "1800.00", first: "800.00", last: "1440.00", worth: "$1,440.00", returned: "−28.0%",
			worst: "−28.0%", unassigned: "9000.00", left: "8200.00", said: "−28.0% without the $800.00 moved in."},
	} {
		t.Run(c.name, func(t *testing.T) {
			f, _ := newTradingFixture(t)
			f.setNow(t, "2026-11-12 09:00")
			f.recordHoldings("2026-11-12T13:00:00Z", "10000.00")
			f.capital("example-trend", "", "1000.00")
			f.recorded("2026-11-12", map[string]string{"example-trend": "1000.00", "unassigned": "9000.00"})
			f.recorded("2026-11-13", map[string]string{"example-trend": c.first, "unassigned": c.unassigned})
			f.setNow(t, "2026-11-16 12:00")
			f.capital("example-trend", "1000.00", c.to)
			f.recorded("2026-11-16", map[string]string{"example-trend": c.last, "unassigned": c.left})

			returned := ">" + strings.ReplaceAll(c.returned, "+", "&#43;")
			page := f.page(strategiesPath + "/example-trend")
			wantIn(t, page, "<dt>Worst drop from peak</dt><dd>"+c.worst+"</dd>", c.said, notCounted)
			wantIn(t, between(t, page, "<dt>Return since start</dt>", "</dd>"), returned+"</span>")
			wantIn(t, between(t, page, `id="figures"`, `id="chart"`), c.worth, returned+`<span class="pill-when">`)
			line := readOf(t, page).Lines[0]
			if line.Move[2] != c.returned || line.Value[2] != c.worth {
				t.Errorf("the chart's last point reads %s, %s; want %s, %s", line.Value[2], line.Move[2], c.worth, c.returned)
			}
			// The line itself steps only when the strategy gained or lost.
			if (line.Y[1] == line.Y[2]) != (c.returned == "0.0%") {
				t.Errorf("the line runs from %d to %d with a return of %s", line.Y[1], line.Y[2], c.returned)
			}
			wantIn(t, f.page("/"), "example-trend "+returned[1:]+" to Mon 16 Nov 2026", "the whole account ")
			wantIn(t, between(t, f.page(strategiesPath), `href="/strategies/example-trend"`, "</li>"), c.worth, returned)
			// The unassigned money only changed hands.
			un := f.page(strategiesPath + "/unassigned")
			wantIn(t, un, "<dt>Worst drop from peak</dt><dd>0.0%</dd>", `>0.0%<span class="pill-when">`, notCounted)
		})
	}
}

// A strategy whose capital never changed says nothing about it, its first
// funding included, even when an earlier strategy's days stand in for its own
// from before it had any money.
func TestAFirstFundingIsWhereTheRecordStarts(t *testing.T) {
	f, _ := newTradingFixture(t)
	f.setNow(t, "2026-11-12 09:00")
	f.recordHoldings("2026-11-12T13:00:00Z", "10000.00")
	f.recorded("2026-11-12", map[string]string{"example-trend": "1000.00", "example-pullback": "0.00"})
	f.setNow(t, "2026-11-13 09:00")
	f.capital("example-trend", "", "1000.00")
	f.capital("example-pullback", "", "500.00")
	f.recorded("2026-11-13", map[string]string{"example-trend": "1050.00", "example-pullback": "500.00"})
	f.recorded("2026-11-16", map[string]string{"example-trend": "1100.00", "example-pullback": "450.00"})
	for name, want := range map[string]string{"example-trend": "&#43;10.0%", "example-pullback": "−10.0%"} {
		page := f.page(strategiesPath + "/" + name)
		wantIn(t, between(t, page, "<dt>Return since start</dt>", "</dd>"), ">"+want)
		wantNotIn(t, page, notCounted, "without the")
	}
}

// Between a change of capital and the evening run, the page shows the new
// value, measured from the last recorded one with the change made to it; and
// a date valued again after another change keeps the return.
func TestACapitalChangeDuringTheDay(t *testing.T) {
	f, _ := dayFixture(t) // 10 AAAA in the unassigned book, $310.00 on Friday and $320.00 now
	f.srv.strategy = exampleStrategy(t)
	f.setNow(t, "2026-11-16 12:00")
	f.capital("example-trend", "", "20.00")
	f.capital("example-trend", "20.00", "80.00")
	const page = strategiesPath + "/unassigned"
	since := func(want string) {
		t.Helper()
		wantIn(t, between(t, f.page(page), "<dt>Return since start</dt>", "</dd>"), ">"+want)
	}
	// 310.00 less the 80.00 moved out is 230.00, and it is worth 240.00.
	wantIn(t, f.page(page), `<span id="book-value">$240.00</span>`)
	since("&#43;4.3%")

	// The day's own line has the 80.00 out from the start, because the move
	// rewrote the books of a reading from before it.
	one := readOf(t, f.page(page+"?range=1d")).Lines[0]
	if got := strings.Join(one.Value, "|") + " " + strings.Join(one.Move, "|"); got != "$230.00|$235.00|$240.00 $0.00|+$5.00|+$10.00" {
		t.Errorf("the day's line reads %s", got)
	}

	f.recordPrices("2026-11-16", priceCheck{symbol: "AAAA", held: true, outcome: "agreed", close: "22.00"})
	f.setNow(t, "2026-11-16 16:35")
	f.bookValue("unassigned", "2026-11-16", "240.00", "310.00", "")
	since("&#43;4.3%")
	f.setNow(t, "2026-11-16 17:00")
	f.capital("example-trend", "80.00", "30.00")
	f.setNow(t, "2026-11-16 18:05")
	f.bookValueRun("after-close-retry-1", "unassigned", "2026-11-16", "290.00", "310.00", "")
	since("&#43;4.3%")
	wantIn(t, f.page(page), "<dt>Worst drop from peak</dt><dd>0.0%</dd>")
}

// A move that rewrote a reading from during the day is a step in the line's
// value there, and no gain or loss.
func TestAShortRangeLeavesOutACapitalChange(t *testing.T) {
	f, _ := dayFixture(t)
	f.srv.strategy = exampleStrategy(t)
	f.recordHoldings("2026-11-16T14:37:00Z", "100.00", holding(t, "AAAA", "10", "18.00"))
	f.setNow(t, "2026-11-16 09:38")
	f.capital("example-trend", "", "80.00")
	body := f.page(strategiesPath + "/unassigned?range=1d")
	line := readOf(t, body).Lines[0]
	if got := strings.Join(line.Value, "|") + " " + strings.Join(line.Move, "|"); got != "$310.00|$315.00|$240.00 $0.00|+$5.00|+$10.00" {
		t.Errorf("the day's line reads %s", got)
	}
	if line.Y[2] > line.Y[1] {
		t.Errorf("the line falls from %d to %d, and nothing was lost", line.Y[1], line.Y[2])
	}
	// 315.00 against 310.00, then 240.00 against the 235.00 left of 315.00.
	wantIn(t, body, `>&#43;3.8%<span class="pill-when">`)
}

// The evening run and the crypto-close job both value a date. Capital moved
// between them is measured from the first of the two, not from the day before.
func TestACapitalChangeBetweenTwoRunsOfADate(t *testing.T) {
	for _, c := range []struct{ first, to, second, returned, worst string }{
		{"900.00", "500.00", "400.00", "−10.0%", "−10.0%"},
		{"1100.00", "450.00", "550.00", "&#43;10.0%", "0.0%"},
		{"1200.00", "0.00", "200.00", "&#43;20.0%", "0.0%"},
	} {
		t.Run(c.first+" to "+c.second, func(t *testing.T) {
			f, _ := newTradingFixture(t)
			f.setNow(t, "2026-11-12 09:00")
			f.recordHoldings("2026-11-12T13:00:00Z", "10000.00")
			f.capital("example-trend", "", "1000.00")
			f.recorded("2026-11-13", map[string]string{"example-trend": "1000.00"})
			f.recorded("2026-11-16", map[string]string{"example-trend": c.first})
			f.setNow(t, "2026-11-16 18:00")
			f.capital("example-trend", "1000.00", c.to)
			f.setNow(t, "2026-11-16 20:15")
			f.bookValueRun(books.CryptoCloseJob, "example-trend", "2026-11-16", c.second, c.first, "")
			check := func() {
				t.Helper()
				page := f.page(strategiesPath + "/example-trend")
				wantIn(t, between(t, page, "<dt>Return since start</dt>", "</dd>"), ">"+c.returned)
				wantIn(t, page, "<dt>Worst drop from peak</dt><dd>"+c.worst+"</dd>")
				wantIn(t, f.page("/"), "example-trend "+c.returned+" to ")
			}
			check()
			f.recorded("2026-11-17", map[string]string{"example-trend": c.second})
			check()
			// A range that starts at the second run's value starts from there.
			f.recorded("2026-12-16", map[string]string{"example-trend": c.second})
			wantIn(t, between(t, f.page(strategiesPath+"/example-trend?range=1m"), `id="figures"`, `id="chart"`), ">0.0%")
		})
	}
}

// Home's short ranges leave a change out as the longer ones do. The change was
// made at noon, but it rewrote the books of a reading from 9:37, so the 9:40
// point counts it already.
func TestHomesShortRangeLeavesOutACapitalChange(t *testing.T) {
	f, _ := dayFixture(t)
	f.srv.strategy = exampleStrategy(t)
	f.capital("example-trend", "", "20.00")
	f.recordHoldings("2026-11-16T15:07:00Z", "100.00", holding(t, "AAAA", "10", "18.00"))
	f.dayPrice("AAAA", "2026-11-16T15:05:00Z", "22.00") // to 10:10
	f.setNow(t, "2026-11-16 12:00")
	f.capital("example-trend", "20.00", "60.00")
	c := readOf(t, f.page("/?range=1d"))
	line := c.Lines[1] // example-trend, after the account
	last := len(c.When) - 1
	if line.Name != "example-trend" || line.Move[last] != "$0.00" {
		t.Errorf("%s's line reads %s", line.Name, line.Move[last])
	}
	if line.Y[0] != line.Y[last] {
		t.Errorf("example-trend's line runs from %d to %d, and nothing was made", line.Y[0], line.Y[last])
	}
	wantIn(t, f.page("/?range=1d"), "example-trend 0.0% to ")
}

// The evening run values the unassigned money but not a book holding a coin,
// so for a few hours only one side of a change has been valued. The account's
// line does not dip.
func TestTheAccountLineCountsBothSidesOfACapitalChange(t *testing.T) {
	for _, c := range []struct{ name, to, left, valued string }{
		{"the unassigned money valued first", "3000.00", "7000.00", "unassigned"},
		{"the strategy valued first", "3000.00", "3000.00", "example-trend"},
		{"taken out", "400.00", "9600.00", "unassigned"},
	} {
		t.Run(c.name, func(t *testing.T) {
			f, _ := newTradingFixture(t)
			f.setNow(t, "2026-11-12 09:00")
			f.recordHoldings("2026-11-12T13:00:00Z", "10000.00")
			f.capital("example-trend", "", "1000.00")
			f.recorded("2026-11-13", map[string]string{"example-trend": "1000.00", "unassigned": "9000.00"})
			f.setNow(t, "2026-11-16 12:00")
			f.capital("example-trend", "1000.00", c.to)
			f.recorded("2026-11-16", map[string]string{c.valued: c.left})
			line := readOf(t, f.page("/")).Lines[0]
			if got := strings.Join(line.Value, "|"); got != "$10,000.00|$10,000.00" {
				t.Errorf("the account's line reads %s", got)
			}
		})
	}
}

// When one strategy takes over another's record, the old one's days are set to
// nothing and the new one's stand in for them. The account keeps its total.
func TestTheAccountLineKeepsItsTotalWhenARecordIsHandedOn(t *testing.T) {
	f, _ := newTradingFixture(t)
	f.setNow(t, "2026-11-12 09:00")
	f.recordHoldings("2026-11-12T13:00:00Z", "10000.00")
	f.capital("replaced", "", "1000.00")
	f.recorded("2026-11-12", map[string]string{"replaced": "1000.00", "unassigned": "9000.00"})
	f.recorded("2026-11-13", map[string]string{"replaced": "1000.00", "unassigned": "9000.00"})
	f.setNow(t, "2026-11-16 10:00")
	f.capital("replaced", "1000.00", "0.00")
	f.capital("example-trend", "", "1000.00")
	f.setNow(t, "2026-11-16 10:05")
	for _, on := range []string{"2026-11-12", "2026-11-13"} {
		f.bookValueRun("handed-on", "replaced", on, "0.00", "1000.00", "")
		f.bookValueRun("handed-on", "example-trend", on, "1000.00", "1000.00", "")
	}
	f.recorded("2026-11-16", map[string]string{"example-trend": "1000.00", "unassigned": "9000.00"})
	body := f.page("/")
	if got := strings.Join(readOf(t, body).Lines[0].Value, "|"); got != "$10,000.00|$10,000.00|$10,000.00" {
		t.Errorf("the account's line reads %s", got)
	}
	wantIn(t, body, "example-trend 0.0% to ")
	wantNotIn(t, body, "replaced")
}
