package web

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/alexherrero/sherwood/internal/clock"
	"github.com/alexherrero/sherwood/internal/config"
	"github.com/alexherrero/sherwood/internal/halt"
	"github.com/alexherrero/sherwood/internal/signals"
)

// Every symbol, amount and job name below is made up.

// fixedNext is a schedule that always names the same next run.
type fixedNext struct {
	name string
	at   time.Time
	err  error
}

func (n fixedNext) NextRun(time.Time) (string, time.Time, error) { return n.name, n.at, n.err }

func homeWith(t *testing.T, next NextRunner) *fixture {
	return newFixtureWith(t, config.ModePaper, func(_ *fixture, cfg *Config) { cfg.Schedule = next })
}

// order returns where each of the given strings first appears in body, and
// fails if one is missing or they are out of order.
func inOrder(t *testing.T, body string, parts ...string) {
	t.Helper()
	last := -1
	for _, p := range parts {
		i := strings.Index(body, p)
		if i < 0 {
			t.Fatalf("the page is missing %q", p)
		}
		if i < last {
			t.Errorf("%q is out of order", p)
		}
		last = i
	}
}

func TestHomeShowsItsSectionsInOrder(t *testing.T) {
	body := newFixture(t).page("/")
	inOrder(t, body,
		`<section class="status-strip" aria-label="Status">`,
		`id="needs-approval">Needs approval</h2>`,
		`id="home-portfolio">Portfolio</h2>`,
		`id="up-next">Up next</h2>`,
		`id="stop-switch">Stop switch</h2>`)
	wantIn(t, body, "<strong>Active.</strong> Nothing is halted.", "Nothing waits for you.",
		"Holdings not imported yet.", `<a class="stop-link" href="#stop">Stop</a>`,
		`<section class="card stop-card" id="stop" aria-labelledby="stop-switch">`)
}

func TestHomeListsWaitingOrdersWithTheirDeadline(t *testing.T) {
	f := newFixture(t)
	f.propose(signals.KindBuy, "AAA", "10", "12.00")
	f.propose(signals.KindTrim, "BBB", "4", "")
	body := f.page("/")
	wantIn(t, body,
		`<span class="badge badge--waiting">2 waiting</span>`,
		"2 orders are waiting for your approval.",
		"Approve by Tue 17 Nov 2026, 9:35 am ET.",
		"<strong>AAA</strong>", "10 shares · Day limit $12.00", "$120.00</span>",
		"<strong>BBB</strong>", "4 shares · At the open")
	if n := strings.Count(body, `<li class="row home-order">`); n != 2 {
		t.Errorf("Home lists %d waiting orders, want 2", n)
	}
	wantNotIn(t, body, "Nothing waits for you.")
}

func TestHomeNamesTheNextJobAndWhen(t *testing.T) {
	f := homeWith(t, fixedNext{name: "after-close", at: time.Date(2026, 11, 16, 16, 30, 0, 0, clock.Eastern)})
	wantIn(t, f.page("/"), "<strong>After-close: check prices and run the rules</strong>", "4:30 pm ET")

	// A run on another day carries its date.
	f = homeWith(t, fixedNext{name: "made-up-job", at: time.Date(2026, 11, 17, 9, 0, 0, 0, clock.Eastern)})
	wantIn(t, f.page("/"), "<strong>made-up-job</strong>", "Tue 17 Nov 2026, 9:00 am ET")

	// A schedule that cannot say leaves the page whole.
	f = homeWith(t, fixedNext{err: errors.New("made-up calendar gap")})
	body := f.page("/")
	wantIn(t, body, "The schedule is not known.")
	wantNotIn(t, body, "made-up calendar gap")
	wantIn(t, newFixture(t).page("/"), "The schedule is not known.")
}

func TestHomeShowsThePortfolioSummary(t *testing.T) {
	f := newFixture(t)
	f.recordHoldings("2026-11-16T14:00:00Z", "2500.00", holding(t, "AAAA", "10", "12.50"))
	f.recordPrices("2026-11-13", priceCheck{symbol: "AAAA", held: true, outcome: "agreed", close: "15.00"})
	wantIn(t, f.page("/"),
		`<p class="home-value">$150.00<span class="row-meta">Value at the latest close</span></p>`,
		`<span class="gain-pill delta delta--up">&#43;$25.00, up 20.0%</span>`,
		"Cash $2,500.00")
}

func TestHomePutsTheStopSwitchFirstWhenItIsOn(t *testing.T) {
	f := newFixture(t)
	if _, _, err := f.stop.Throw(context.Background(), halt.PriceDisagreement, "made-up evidence"); err != nil {
		t.Fatal(err)
	}
	body := f.page("/")
	inOrder(t, body,
		`<section class="notice notice--halt" aria-label="Halt">`,
		`id="stop-switch">Stop switch</h2>`,
		`id="needs-approval">Needs approval</h2>`)
	wantNotIn(t, body, "status-strip", "<strong>Active.</strong>")
	if n := strings.Count(body, `id="stop"`); n != 1 {
		t.Errorf("the stop card appears %d times, want once", n)
	}
}
