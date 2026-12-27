package web

import (
	"encoding/json"
	"html"
	"net/http"
	"regexp"
	"strings"
	"testing"
)

// Every amount here is made up.

var readRE = regexp.MustCompile(`data-read="([^"]*)"`)

// readOf is the points the page's first chart carries for the script.
func readOf(t *testing.T, body string) chartRead {
	t.Helper()
	m := readRE.FindStringSubmatch(body)
	if m == nil {
		t.Fatal("the page's chart carries no points")
	}
	var c chartRead
	if err := json.Unmarshal([]byte(html.UnescapeString(m[1])), &c); err != nil {
		t.Fatal(err)
	}
	for _, l := range c.Lines {
		if len(l.Y) != len(c.X) || len(l.Move) != len(c.X) || len(c.When) != len(c.X) {
			t.Fatalf("the chart's points do not line up: %d across, %d times, %d heights, %d moves", len(c.X), len(c.When), len(l.Y), len(l.Move))
		}
	}
	return c
}

func TestAChartCarriesWhatToSayForEachPoint(t *testing.T) {
	f, _ := newTradingFixture(t)
	f.bookValue("example-trend", "2026-11-12", "1000.00", "1000.00", "")
	f.bookValue("example-trend", "2026-11-13", "1012.50", "1012.50", "")
	f.bookValue("example-pullback", "2026-11-13", "500.00", "500.00", "")
	f.bookValue("example-trend", "2026-11-16", "990.00", "1012.50", "")
	f.bookValue("example-pullback", "2026-11-16", "505.00", "505.00", "")

	one := readOf(t, f.page("/strategies/example-trend"))
	if got := strings.Join(one.When, "|"); got != "Thu 12 Nov 2026|Fri 13 Nov 2026|Mon 16 Nov 2026" {
		t.Errorf("the points are at %q", got)
	}
	l := one.Lines[0]
	if got := strings.Join(l.Value, "|"); got != "$1,000.00|$1,012.50|$990.00" {
		t.Errorf("the points say %q", got)
	}
	if got := strings.Join(l.Move, "|"); got != "0.0%|+1.3%|"+minus+"1.0%" {
		t.Errorf("the points' moves are %q", got)
	}
	// Four days of a three-month range, 16 August to 16 November, sit at its
	// right-hand end; All starts at the first of them.
	if one.X[0] != 88*chartWidth/92 || one.X[2] != chartWidth {
		t.Errorf("the points run from %d to %d across", one.X[0], one.X[2])
	}
	if all := readOf(t, f.page("/strategies/example-trend?range=all")); all.X[0] != 0 || all.X[1] != chartWidth/4 || all.X[2] != chartWidth {
		t.Errorf("over the whole record the points are at %v", all.X)
	}

	// Home: the account leads and says its value; a strategy says its change
	// alone, and nothing on a date it has no value for.
	home := readOf(t, f.page("/"))
	if home.Lines[0].Name != accountLine || home.Lines[0].Value[2] != "$1,495.00" {
		t.Errorf("the first line is %q worth %q", home.Lines[0].Name, home.Lines[0].Value)
	}
	for _, l := range home.Lines[1:] {
		if l.Name == "example-pullback" && (l.Y[0] != noPoint || l.Move[0] != "" || l.Move[2] != "+1.0%" || l.Value != nil) {
			t.Errorf("example-pullback's points are %+v", l)
		}
	}
}

func TestBasisPointsInWords(t *testing.T) {
	for bp, want := range map[int64]string{0: "0.0%", 4: "0.0%", -4: "0.0%", 5: "+0.1%", -5: minus + "0.1%", 123: "+1.2%", -1000: minus + "10.0%"} {
		if got := bpWords(bp); got != want {
			t.Errorf("bpWords(%d) = %q, want %q", bp, got, want)
		}
	}
}

// The range picked on one chart is the one every chart opens on, until an
// address asks for another. A cookie that names no range is ignored.
func TestAChartOpensOnTheRangeLastPicked(t *testing.T) {
	f, _ := newTradingFixture(t)
	f.holdRouteSymbol()
	for _, date := range []string{"2026-11-12", "2026-11-13"} {
		f.recordPrices(date, priceCheck{symbol: routeSymbol, held: true, outcome: "agreed", close: "21.00"})
	}
	f.bookValue("example-trend", "2026-11-13", "1000.00", "1000.00", "")
	f.bookValue("example-trend", "2026-11-16", "990.00", "1000.00", "")
	current := func(path, cookie string) string {
		t.Helper()
		w := f.do(req{method: http.MethodGet, path: path, headers: map[string][]string{"Cookie": {cookie}}})
		m := regexp.MustCompile(`(?s)aria-label="Chart range">.*?aria-current="true">([^<]*)<`).FindStringSubmatch(w.Body.String())
		if m == nil {
			t.Fatalf("GET %s marks no range", path)
		}
		return m[1]
	}
	for _, c := range []struct{ path, cookie, want string }{
		{"/", "range=1m", "1M"}, {"/strategies/example-trend", "range=1y", "1Y"}, {"/stock/" + routeSymbol, "range=1y", "1Y"},
		{"/?range=all", "range=1m", "All"}, {"/", "range=<made-up>", "3M"}, {"/stock/" + routeSymbol, "range=all", "1M"}, {"/", "", "3M"},
	} {
		if got := current(c.path, c.cookie); got != c.want {
			t.Errorf("%s with cookie %q opens on %s, want %s", c.path, c.cookie, got, c.want)
		}
	}
}

// The parts an open page swaps for fresh ones each have an id of their own.
func TestTheLivePartsHaveTheirOwnIDs(t *testing.T) {
	f, _ := newTradingFixture(t)
	f.holdRouteSymbol()
	f.bookValue("example-trend", "2026-11-16", "990.00", "1000.00", "")
	for _, path := range []string{"/", "/portfolio", "/stock/" + routeSymbol, "/strategies/example-trend"} {
		seen := map[string]bool{}
		body := f.page(path)
		n := 0
		for _, tag := range regexp.MustCompile(`<[^>]* data-live[^>]*>`).FindAllString(body, -1) {
			n++
			m := regexp.MustCompile(` id="([^"]+)"`).FindStringSubmatch(tag)
			if m == nil || seen[m[1]] || strings.Count(body, `id="`+m[1]+`"`) != 1 {
				t.Errorf("%s: %s has no id of its own", path, tag)
				continue
			}
			seen[m[1]] = true
		}
		if n == 0 {
			t.Errorf("%s has nothing that refreshes", path)
		}
	}
}
