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
	"github.com/alexherrero/sherwood/internal/holdings"
	"github.com/alexherrero/sherwood/internal/money"
	"github.com/alexherrero/sherwood/internal/orders"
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
		`<a class="stop-link" href="#stop">Stop</a>`,
		`<section class="card portfolio-summary" id="account" data-live aria-label="Account value">`,
		`id="home-strategies">Strategies</h2>`,
		`<p class="home-status" id="status" data-live>`,
		`id="stop-switch">Stop switch</h2>`)
	wantIn(t, body, "Holdings not imported yet.", "Prices not checked yet",
		`<section class="card stop-card" id="stop" aria-labelledby="stop-switch">`)
	// Nothing wrong and nothing waiting: no alert, no status card.
	wantNotIn(t, body, "home-waiting", "notice--halt", "status-strip", "Needs approval", "Up next",
		"mode-banner--paper")
}

func TestHomeListsWaitingOrdersWithTheirDeadline(t *testing.T) {
	f := newFixture(t)
	f.recordHoldings("2026-11-16T14:00:00Z", "5000.00", holding(t, "BBB", "5", "18.00"))
	f.assignTo("steady", "BBB", "5")
	f.propose(signals.KindBuy, "AAA", "10", "12.00")
	f.propose(signals.KindTrim, "BBB", "4", "")
	body := f.page("/")
	wantIn(t, body,
		`<a class="card home-waiting" id="orders-bar" data-live href="/approvals">`,
		"<strong>2 orders go out</strong>",
		"9:35 am ET on Tue 17 Nov, unless you decline")
	// The money opens the page, and the orders follow its chart.
	inOrder(t, body, `<header class="page-head home-head home-head--money"`, `aria-label="Account value"`,
		`class="card home-waiting"`, `id="home-strategies">Strategies</h2>`)

	f = newFixture(t)
	f.propose(signals.KindBuy, "AAA", "10", "12.00")
	wantIn(t, f.page("/"), "<strong>1 order goes out</strong>")
}

func TestHomeNamesTheNextJobAndWhen(t *testing.T) {
	f := homeWith(t, fixedNext{name: "after-close", at: time.Date(2026, 11, 16, 16, 30, 0, 0, clock.Eastern)})
	wantIn(t, f.page("/"), "Next: After-close: check prices and run the rules, 4:30 pm ET")

	// A run on another day carries its date.
	f = homeWith(t, fixedNext{name: "made-up-job", at: time.Date(2026, 11, 17, 9, 0, 0, 0, clock.Eastern)})
	wantIn(t, f.page("/"), "Next: made-up-job, Tue 17 Nov 2026, 9:00 am ET")

	// A schedule that cannot say leaves the page whole.
	f = homeWith(t, fixedNext{err: errors.New("made-up calendar gap")})
	body := f.page("/")
	wantIn(t, body, "The schedule is not known")
	wantNotIn(t, body, "made-up calendar gap")
	wantIn(t, newFixture(t).page("/"), "The schedule is not known")
}

func TestHomeShowsTheAccountValue(t *testing.T) {
	f := newFixture(t)
	f.recordHoldings("2026-11-16T14:00:00Z", "2500.00", holding(t, "AAAA", "10", "12.50"))
	f.recordPrices("2026-11-13", priceCheck{symbol: "AAAA", held: true, outcome: "agreed", close: "15.00"})
	body := f.page("/")
	wantIn(t, body,
		`<p class="summary-total">$2,650.00<span class="row-meta">Account value, with cash</span></p>`,
		`&#43;$25.00, up 20.0%</span>`,
		`<dt>Holdings</dt><dd>$150.00<span class="summary-cost"><span class="delta delta--up">&#43;$25.00, up 20.0%</span> vs cost</span></dd>`,
		`<dt>Cash</dt><dd>$2,500.00</dd>`,
		"Prices checked for Fri 13 Nov 2026")
}

// Whatever needs you comes before the money: orders that wait for your
// approval, orders on hold, a failed run, live mode and a halt.
func TestHomePutsWhatNeedsYouBeforeTheMoney(t *testing.T) {
	money := `aria-label="Account value"`
	asks := newFixture(t)
	asks.setAuto("off")
	asks.propose(signals.KindBuy, "AAA", "10", "12.00")
	inOrder(t, asks.page("/"), "<strong>1 order needs your approval</strong>", `<div class="panel">`, money)

	failed := newFixture(t)
	failed.recordJob("after-close", "2026-11-13", "failed", "2026-11-13T21:30:00Z", "2026-11-13T21:31:00Z", "made-up fault")
	inOrder(t, failed.page("/"), "The last after-close run, for Fri 13 Nov 2026, failed.", `<div class="panel">`, money)

	inOrder(t, newFixtureMode(t, config.ModeLive).page("/"), `aria-label="Trading mode"`, `<div class="panel">`, money)
	wantNotIn(t, newFixture(t).page("/"), `<div class="panel">`)
}

// The badge never says the stops are in place beside words saying none is.
func TestHomeSaysWhenNoProtectiveStopRests(t *testing.T) {
	f := newFixture(t)
	if _, _, err := f.stop.Throw(context.Background(), halt.PriceDisagreement, "made-up evidence"); err != nil {
		t.Fatal(err)
	}
	body := f.page("/")
	wantIn(t, body, `<span class="badge badge--waiting">None right now</span>`,
		"No protective stop is resting at the broker. The next send still places them while the switch is on.")
	wantNotIn(t, body, "In place", "They stay in place")

	f.propose(signals.KindStopSell, "CCC", "5", "9.00", orders.Submitted, orders.Accepted)
	wantIn(t, f.page("/"), `<span class="badge badge--passed">In place</span>`, "1 protective stop is resting at the broker. They stay in place")
}

func TestHomeShowsCashBeforeAnImport(t *testing.T) {
	f := newFixture(t)
	if _, err := holdings.RecordCash(context.Background(), f.store.Writer(), holdings.SourceImport,
		at(t, "2026-11-16T14:00:00Z"), money.MustParseMoney("2500.00")); err != nil {
		t.Fatal(err)
	}
	wantIn(t, f.page("/"), `<p class="summary-total">$2,500.00<span class="row-meta">Cash, as of`)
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
		`aria-label="Account value"`,
		`id="home-strategies">Strategies</h2>`)
	if n := strings.Count(body, `id="stop"`); n != 1 {
		t.Errorf("the stop card appears %d times, want once", n)
	}
}
