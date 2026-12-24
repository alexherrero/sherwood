package web

import (
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/alexherrero/sherwood/internal/clock"
	"github.com/alexherrero/sherwood/internal/orders"
	"github.com/alexherrero/sherwood/internal/signals"
)

// Every symbol, amount and job name below is made up.

var dayHeadRE = regexp.MustCompile(`<h2 class="day-head">([^<]*)</h2>`)

// dayHeads lists the page's trading-day headings in order.
func dayHeads(body string) []string {
	var out []string
	for _, m := range dayHeadRE.FindAllStringSubmatch(body, -1) {
		out = append(out, m[1])
	}
	return out
}

// activityFixture records two trading days: the session's order and two job
// runs on 2026-11-17, and a job run on 2026-11-16.
func activityFixture(t *testing.T) *fixture {
	f := newFixture(t)
	f.propose(signals.KindBuy, "AAA", "10", "12.00")
	f.recordJob("after-close", "2026-11-16", "succeeded", "2026-11-16T21:30:00Z", "2026-11-16T21:31:00Z", "made-up summary one")
	f.recordJob("after-close", "2026-11-17", "skipped", "2026-11-17T21:30:00Z", "2026-11-17T21:30:05Z", "made-up skip reason")
	f.recordJob("backup", "2026-11-17", "failed", "2026-11-17T07:00:00Z", "2026-11-17T07:00:09Z", "made-up failure")
	return f
}

func TestActivityListsOrdersAndJobRunsByDayNewestFirst(t *testing.T) {
	f := activityFixture(t)
	body := f.page("/activity")
	if got := dayHeads(body); strings.Join(got, "|") != "Tue 17 Nov 2026|Mon 16 Nov 2026" {
		t.Fatalf("day headings %q, want the 17th then the 16th, once each", got)
	}
	// Slice by the headings: an order's history also names dates.
	tue, mon := `<h2 class="day-head">Tue 17 Nov 2026</h2>`, `<h2 class="day-head">Mon 16 Nov 2026</h2>`
	newest := body[strings.Index(body, tue):strings.Index(body, mon)]
	wantIn(t, newest, "AAA · Buy", `<span class="event-meta">$120.00 · steady</span>`,
		`<span class="row-label">Shares</span><span class="row-value">10</span>`, "Day limit $12.00", ">Waiting</span>",
		"After-close: check prices and run the rules", "made-up skip reason", "Skipped", "Nightly backup", "made-up failure", "Failed")
	// Job runs show their start time only, under their own day.
	wantIn(t, newest, "2:00 am ET · made-up failure", "4:30 pm ET · made-up skip reason")
	// The backup started before the after-close run, so it is listed first.
	if strings.Index(newest, "Nightly backup") > strings.Index(newest, "After-close") {
		t.Error("the day's job runs are not in the order they started")
	}
	wantIn(t, body[strings.Index(body, mon):], "made-up summary one", "Succeeded")
	// The order's history opens without JavaScript.
	wantIn(t, newest, "<details>", "Made by the proposal: Proposed")
	// The All filter is the current one.
	wantIn(t, body, `<a href="/activity" aria-current="true">All</a>`,
		`<a href="/activity?show=orders">Orders</a>`, `<a href="/activity?show=jobs">Jobs</a>`)
	wantNotIn(t, body, "Older")
}

func TestActivityFilters(t *testing.T) {
	f := activityFixture(t)

	orders := f.page("/activity?show=orders")
	wantIn(t, orders, "AAA · Buy", `<a href="/activity?show=orders" aria-current="true">Orders</a>`)
	wantNotIn(t, orders, "made-up skip reason", "made-up summary one")
	if got := dayHeads(orders); len(got) != 1 || got[0] != "Tue 17 Nov 2026" {
		t.Errorf("the order list's days are %q, want only the order's day", got)
	}

	jobs := f.page("/activity?show=jobs")
	wantIn(t, jobs, "made-up skip reason", "made-up summary one", `<a href="/activity?show=jobs" aria-current="true">Jobs</a>`)
	wantNotIn(t, jobs, "AAA · Buy")

	for _, odd := range []string{"/activity?show=everything", "/activity?show=", "/activity?show=ORDERS"} {
		body := f.page(odd)
		wantIn(t, body, "AAA · Buy", "made-up summary one", `<a href="/activity" aria-current="true">All</a>`)
	}
}

func TestActivityPagesBackByTradingDate(t *testing.T) {
	f := newFixture(t)
	first := time.Date(2026, 9, 1, 0, 0, 0, 0, clock.Eastern)
	for i := range activityDays + 1 {
		d := first.AddDate(0, 0, i).Format(clock.DateLayout)
		f.recordJob(fmt.Sprintf("made-up-job-%02d", i), d, "succeeded", d+"T14:00:00Z", d+"T14:01:00Z", "")
	}
	body := f.page("/activity")
	if got := len(dayHeads(body)); got != activityDays {
		t.Fatalf("the first page lists %d days, want %d", got, activityDays)
	}
	wantNotIn(t, body, "made-up-job-00")
	wantIn(t, body, `<a class="button button--secondary" href="/activity?before=2026-09-02">Older</a>`)

	older := f.page("/activity?before=2026-09-02")
	if got := dayHeads(older); len(got) != 1 || got[0] != "Tue 1 Sep 2026" {
		t.Fatalf("the next page lists %q, want only the 31st day back", got)
	}
	wantIn(t, older, "made-up-job-00")
	wantNotIn(t, older, "Older")

	// The filter carries into the Older link.
	wantIn(t, f.page("/activity?show=jobs"), `href="/activity?before=2026-09-02&amp;show=jobs"`)
	// A before that is not a date is ignored.
	if got := len(dayHeads(f.page("/activity?before=not-a-date"))); got != activityDays {
		t.Errorf("a bad before gave %d days, want the first page", got)
	}
}

func TestActivityWithNothingRecorded(t *testing.T) {
	f := newFixture(t)
	wantIn(t, f.page("/activity"), "Nothing has happened yet.")
	wantIn(t, f.page("/activity?show=orders"), "No orders yet.")
	wantIn(t, f.page("/activity?show=jobs"), "No job has run yet.")
}

func TestOrdersSendsYouToActivity(t *testing.T) {
	f := newFixture(t)
	w := f.do(req{method: http.MethodGet, path: "/orders"})
	if w.Code != http.StatusSeeOther {
		t.Fatalf("GET /orders = %d, want 303", w.Code)
	}
	if loc := w.Header().Get("Location"); loc != "/activity?show=orders" {
		t.Errorf("Location = %q, want /activity?show=orders", loc)
	}
	if cc := w.Header().Get("Cache-Control"); cc != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", cc)
	}
	if w := f.do(req{method: http.MethodGet, path: "/orders", noLogin: true}); w.Code == http.StatusSeeOther {
		t.Error("the redirect answered a request with no tailnet login")
	}
}

func TestActivityNamesTheFullDateOfARunStartedOnAnotherDay(t *testing.T) {
	f := newFixture(t)
	// A catch-up run for the 17th that started on the 19th.
	f.recordJob("after-close", "2026-11-17", "succeeded", "2026-11-19T15:00:00Z", "2026-11-19T15:01:00Z", "made-up catch-up")
	wantIn(t, f.page("/activity"), "Thu 19 Nov 2026, 10:00 am ET · made-up catch-up")
}

// An order says why the rule wanted it in plain words, and one that did not
// trade says what stopped it, with the rule's own working one tap further.
func TestActivitySaysInPlainWordsWhyAndWhatStoppedAnOrder(t *testing.T) {
	f := newFixture(t)
	o := f.propose(signals.KindBuy, "AAA", "10", "12.00")
	body := f.page("/activity?show=orders")
	inOrder(t, body, "AAA · Buy", "<p>Made-up rule: AAA crossed its made-up line.</p>", "<summary>History", "<summary>Rule and risk check", "How the rule worked it out")
	wantNotIn(t, body, "by you.</strong>")

	wantApprovals(t, f.act(declinePath, o.ID, fromAddr(phoneAddr)), "declined")
	inOrder(t, f.page("/activity?show=orders"), "<strong>Waiting to Declined, by you.</strong> You declined it on the approval device", "<summary>History")
}

// Every order state is either pending or finished, and Pending lists the first
// kind alone, wherever the order is.
func TestActivityListsPendingOrders(t *testing.T) {
	done := map[orders.State]bool{orders.Declined: true, orders.Blocked: true, orders.Filled: true, orders.Cancelled: true,
		orders.Rejected: true, orders.Expired: true}
	for _, st := range orders.States {
		if pending(st) == done[st] {
			t.Errorf("pending(%s) = %v", st, pending(st))
		}
	}
	f := activityFixture(t)
	f.propose(signals.KindBuy, "BBB", "5", "20.00", orders.Declined)
	body := f.page("/activity?show=pending")
	wantIn(t, body, "AAA · Buy", `<a href="/activity?show=pending" aria-current="true">Pending</a>`)
	wantNotIn(t, body, "BBB · Buy", "Nightly backup")

	// Orders leads to both.
	wantIn(t, f.page("/approvals"), `<a class="way" href="/activity?show=pending"><span>Pending</span><span class="way-count">1</span>`,
		`<a class="way" href="/activity?show=orders"><span>Order history</span>`)
	empty := newFixture(t)
	wantIn(t, empty.page("/activity?show=pending"), "No pending orders.")
	wantIn(t, empty.page("/approvals"), `<span class="way-count">0</span>`)
}
