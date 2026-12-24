package web

import (
	"net/http"
	"regexp"
	"strings"
	"testing"

	"github.com/alexherrero/sherwood/internal/config"
	"github.com/alexherrero/sherwood/internal/signals"
)

// Every symbol and amount below is made up.

var (
	navRE     = regexp.MustCompile(`(?s)<nav class="views" aria-label="Views">.*?</nav>`)
	navLinkRE = regexp.MustCompile(`(?s)<a href="([^"]*)"[^>]*>(.*?)</a>`)
	labelRE   = regexp.MustCompile(`<span class="views-label">([^<]*)</span>`)
)

// navOf returns the page's navigation bar.
func navOf(t *testing.T, path, body string) string {
	t.Helper()
	nav := navRE.FindString(body)
	if nav == "" {
		t.Fatalf("%s has no navigation bar", path)
	}
	return nav
}

func TestEveryPageHasTheFiveTabsInOrder(t *testing.T) {
	f := newFixture(t)
	want := []struct{ path, label string }{
		{"/", "Home"}, {"/approvals", "Orders"}, {"/portfolio", "Holdings"},
		{"/activity", "Activity"}, {"/settings", "Settings"},
	}
	for _, v := range views {
		nav := navOf(t, v.path, f.page(v.path))
		links := navLinkRE.FindAllStringSubmatch(nav, -1)
		if len(links) != len(want) {
			t.Fatalf("%s's navigation has %d links, want %d", v.path, len(links), len(want))
		}
		for i, l := range links {
			label := labelRE.FindStringSubmatch(l[2])
			if l[1] != want[i].path || label == nil || label[1] != want[i].label {
				t.Errorf("%s: tab %d is %s %q, want %s %q", v.path, i+1, l[1], label, want[i].path, want[i].label)
			}
			// The icon is decoration: the label names the tab.
			if !strings.Contains(l[2], `<svg class="views-svg" aria-hidden="true" focusable="false"`) {
				t.Errorf("%s: tab %s has no hidden icon", v.path, l[1])
			}
		}
		// The old Feed and Orders addresses are not tabs.
		wantNotIn(t, nav, `href="/feed"`, `href="/orders"`)
	}
}

// The feed moved into Portfolio as AI Ideas with task 006: its old address
// forwards there, and Portfolio stays the current tab.
func TestTheFeedForwardsToAIIdeasUnderPortfolio(t *testing.T) {
	f := newFixture(t)
	for _, c := range []struct{ from, to string }{
		{"/feed", ideasPath}, {"/feed?watch=added", ideasPath + "&watch=added"},
	} {
		w := f.do(req{method: http.MethodGet, path: c.from})
		if w.Code != http.StatusSeeOther || w.Header().Get("Location") != c.to {
			t.Errorf("GET %s = %d to %q, want 303 to %q", c.from, w.Code, w.Header().Get("Location"), c.to)
		}
	}
	if w := f.do(req{method: http.MethodGet, path: "/feed", noLogin: true}); w.Code == http.StatusSeeOther {
		t.Error("the redirect answered a request with no tailnet login")
	}
	nav := navOf(t, ideasPath, f.page(ideasPath))
	wantIn(t, nav, `<a href="/portfolio" aria-current="page">`)
}

func TestTheOrdersTabCountsWaitingOrders(t *testing.T) {
	f := newFixture(t)
	for _, v := range views {
		nav := navOf(t, v.path, f.page(v.path))
		wantIn(t, nav, `<a href="/approvals"`)
		wantNotIn(t, nav, "views-badge", "waiting")
	}

	f.propose(signals.KindBuy, "AAA", "10", "12.00")
	f.propose(signals.KindBuy, "BBB", "5", "20.00")
	for _, v := range views {
		nav := navOf(t, v.path, f.page(v.path))
		wantIn(t, nav, `aria-label="Orders, 2 waiting"`, `<span class="views-badge" aria-hidden="true">2</span>`)
	}
	// On the Orders tab itself the badge stays, beside the current mark.
	wantIn(t, navOf(t, "/approvals", f.page("/approvals")),
		`<a href="/approvals" aria-current="page" aria-label="Orders, 2 waiting">`)
}

func TestEveryPageNamesTheModeInTheHeader(t *testing.T) {
	for _, tc := range []struct {
		mode      config.Mode
		word, not string
	}{
		{config.ModePaper, `<span class="mode-pill mode-pill--paper">PAPER</span>`, ">LIVE<"},
		{config.ModeLive, `<span class="mode-pill mode-pill--live">LIVE</span>`, ">PAPER<"},
	} {
		f := newFixtureMode(t, tc.mode)
		for _, v := range views {
			w := f.do(req{method: http.MethodGet, path: v.path})
			if w.Code != http.StatusOK {
				t.Fatalf("%s mode: GET %s = %d", tc.mode, v.path, w.Code)
			}
			body := w.Body.String()
			header := body[strings.Index(body, `<header class="bar">`):strings.Index(body, "</header>")]
			wantIn(t, header, tc.word)
			wantNotIn(t, header, tc.not, "Personal investing")
		}
	}
}

// Replaces the Research feed link with task 006's segmented control.
func TestPortfolioSwitchesBetweenMyStocksAndAIIdeas(t *testing.T) {
	f := newFixture(t)
	mine := f.page("/portfolio")
	wantIn(t, mine, `<a href="/portfolio" aria-current="true">My Stocks</a>`, `<a href="/portfolio?show=ideas">AI Ideas</a>`)
	for _, p := range []string{"/portfolio?show=everything", "/portfolio?show="} {
		wantIn(t, f.page(p), `<a href="/portfolio" aria-current="true">My Stocks</a>`)
	}
	f.saveFeed(f.clock.Now(),
		candidate("CANDA", "A made-up case.", src("https://news.example.com/a", "A")...),
		candidate("CANDB", "Another made-up case.", src("https://news.example.com/b", "B")...))
	ideas := f.page(ideasPath)
	wantIn(t, ideas, `<a href="/portfolio">My Stocks</a>`, `<a href="/portfolio?show=ideas" aria-current="true">AI Ideas (2)</a>`,
		"A made-up case.", "Another made-up case.")
	wantNotIn(t, ideas, "Holdings not imported yet.", "Watchlist ·")
	wantNotIn(t, f.page("/portfolio"), "A made-up case.")
}

// A page under a tab has a back link in the bar without any script, to the
// page it sits under; a tab's own page has the link hidden, for the script to
// show when you came from another page.
func TestAPageUnderATabHasABackLink(t *testing.T) {
	f, _ := newTradingFixture(t)
	f.holdRouteSymbol()
	for path, to := range map[string]backLink{
		"/stock/" + routeSymbol:          {Path: "/portfolio", Name: "Holdings"},
		strategiesPath + "/" + routeBook: {Path: strategiesPath, Name: "Strategies"},
	} {
		wantIn(t, f.page(path), `<a class="back-link" id="back" href="`+to.Path+`">`, `<span class="back-name">`+to.Name+`</span>`)
	}
	for _, v := range append([]view{strategiesView}, views...) {
		wantIn(t, f.page(v.path), `<a class="back-link" id="back" hidden>`)
	}
}

func TestHoldingsHasStrategiesAsItsMiddleSegment(t *testing.T) {
	f, _ := newTradingFixture(t)
	for path, current := range map[string]string{"/portfolio": "/portfolio", strategiesPath: strategiesPath, ideasPath: ideasPath} {
		body := f.page(path)
		inOrder(t, body, ">My Stocks</a>", ">Strategies</a>", ">AI Ideas</a>")
		wantIn(t, body, `<a href="`+current+`" aria-current="true">`)
	}
}
