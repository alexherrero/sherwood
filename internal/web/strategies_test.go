package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/alexherrero/sherwood/internal/limits"
	"github.com/alexherrero/sherwood/internal/signals"
	"github.com/alexherrero/sherwood/internal/store"
)

// Every strategy and amount here is made up.

func (f *fixture) resume(strategy, reason, from string) *httptest.ResponseRecorder {
	f.t.Helper()
	c, token := f.session()
	return f.postSwitch(resumePath, token, c, fromAddr(from), strategyField, strategy, reasonField, reason)
}

func TestStrategiesListsEachStrategyAndItsPageItsLimits(t *testing.T) {
	f, _ := newTradingFixture(t)
	wantIn(t, f.page("/strategies"), `<a href="/strategies" aria-current="true">Strategies</a>`, `<a href="/portfolio" aria-current="page">`,
		`<a class="stock-row strategy-row" href="/strategies/example-trend">`, `<a class="stock-row strategy-row" href="/strategies/example-pullback">`)
	// Settings keeps the limits, and says where the strategies are.
	settings := f.page("/settings")
	wantIn(t, settings, `<a class="row row-link" href="/strategies">`)
	wantNotIn(t, settings, `href="/strategies/example-trend"`)
	body := f.page("/strategies/example-pullback")
	wantIn(t, body, `<form class="card-body stack" method="post" action="/settings/strategies/limits">`,
		`<input type="hidden" name="strategy" value="example-pullback">`,
		"Most holdings", `<span class="row-value">5</span>`,
		`<span class="row-value">$50.00</span>`,
		"Pauses after a fall from its peak of", `<span class="row-value">10% (0.10)</span>`)
	wantNotIn(t, body, "Resume example-")
	wantIn(t, f.page("/strategies/example-trend"), `<span class="row-value">10</span>`, `<span class="row-value">$100.00</span>`,
		`<span class="row-value">15% (0.15)</span>`)
}

func TestAPausedStrategyIsShownAndResumedOnlyFromAnApprovalDeviceWithAReason(t *testing.T) {
	f, _ := newTradingFixture(t)
	if _, err := f.store.Writer().Exec(`INSERT INTO strategy_pauses (strategy, action, at, source, reason) VALUES ('example-pullback', 'pause', ?, 'nas', ?)`,
		store.FormatTime(f.clock.Now()), "The book fell 12.0% from its peak."); err != nil {
		t.Fatal(err)
	}
	wantIn(t, f.page("/strategies"), `<span class="badge badge--blocked">Paused</span>`, "The book fell 12.0% from its peak.")
	wantIn(t, f.page("/strategies/example-pullback"), "Paused Mon 16 Nov 2026", "The book fell 12.0% from its peak.",
		`<form class="stack" method="post" action="/settings/strategies/resume">`, "Resume example-pullback")

	wantResult := func(w *httptest.ResponseRecorder, result string) {
		t.Helper()
		if w.Code != http.StatusSeeOther || !strings.HasSuffix(w.Header().Get("Location"), "?strategy="+result+"#result") {
			t.Fatalf("answer = %d to %q, want 303 to the %s result", w.Code, w.Header().Get("Location"), result)
		}
	}
	if w := f.resume("example-pullback", "Looked at it.", laptopAddr); w.Code != http.StatusForbidden {
		t.Errorf("from another device = %d, want 403", w.Code)
	}
	wantResult(f.resume("example-pullback", "   ", phoneAddr), "noreason")
	wantResult(f.resume("example-trend", "Looked at it.", phoneAddr), "notpaused")
	wantIn(t, f.page("/strategies/example-pullback?strategy=noreason"), `id="result"`, "A resume needs a reason")

	w := f.resume("example-pullback", "Looked at it; the fall was one stock.", phoneAddr)
	wantResult(w, "resumed")
	if l := w.Header().Get("Location"); l != "/strategies/example-pullback?strategy=resumed#result" {
		t.Errorf("a resume goes back to %q, want the strategy's page", l)
	}
	body := f.page("/strategies/example-pullback?strategy=resumed")
	wantIn(t, body, "The strategy is resumed.")
	wantNotIn(t, body, "Resume example-pullback", "badge--blocked\">Paused")
	var last string
	if err := f.store.Reader().QueryRow(`SELECT action || ' ' || source || ' ' || reason FROM strategy_pauses ORDER BY id DESC LIMIT 1`).Scan(&last); err != nil {
		t.Fatal(err)
	}
	if last != "resume phone Looked at it; the fall was one stock." {
		t.Errorf("last pause record %q", last)
	}
}

func (f *fixture) tightenStrategy(strategy, limit, value, from string) *httptest.ResponseRecorder {
	f.t.Helper()
	c, token := f.session()
	return f.postSwitch(tightenStrategyPath, token, c, fromAddr(from), strategyField, strategy, limitField, limit, valueField, value)
}

// One strategy's max_order_value is tightened from an approval device: it is
// recorded in the settings history, shown on Settings, and reaches that
// strategy alone at the approval re-check. A looser value is refused with
// words naming the strategy file.
func TestOneStrategysLimitIsTightenedFromItsPage(t *testing.T) {
	f, _ := newTradingFixture(t)
	wantResult := func(w *httptest.ResponseRecorder, result string) {
		t.Helper()
		want := "/strategies/example-pullback?strategy=" + result + "#result"
		if w.Code != http.StatusSeeOther || w.Header().Get("Location") != want {
			t.Fatalf("answer = %d to %q, want 303 to %q", w.Code, w.Header().Get("Location"), want)
		}
	}
	wantResult(f.tightenStrategy("example-pullback", "max_order_value", "60.00", phoneAddr), "looser")
	wantIn(t, f.page("/strategies/example-pullback?strategy=looser"), "editing the strategy&#39;s limits in the strategy file on the NAS")
	wantResult(f.tightenStrategy("example-pullback", "max_order_value", "50.00", phoneAddr), "same")
	wantResult(f.tightenStrategy("example-pullback", "max_order_value", "lots", phoneAddr), "invalid")
	wantResult(f.tightenStrategy("example-pullback", "max_order_book", "0.10", phoneAddr), "unknown")
	// A name the strategy file lacks has no page: Settings says so.
	if w := f.tightenStrategy("no-such-strategy", "max_order_value", "10.00", phoneAddr); w.Header().Get("Location") != "/strategies?strategy=unknown" {
		t.Errorf("an unknown strategy goes back to %q", w.Header().Get("Location"))
	}
	if w := f.tightenStrategy("example-pullback", "max_order_value", "40.00", laptopAddr); w.Code != http.StatusForbidden {
		t.Errorf("from another device = %d, want 403", w.Code)
	}
	if n := f.phoneChanges(); n != 0 {
		t.Fatalf("%d tightenings recorded, want none", n)
	}

	wantResult(f.tightenStrategy("example-pullback", "max_order_value", "40.00", phoneAddr), "tightened")
	if n := f.phoneChanges(); n != 1 {
		t.Fatalf("%d tightenings recorded, want 1", n)
	}
	var setting string
	if err := f.store.Reader().QueryRow(`SELECT setting || ' ' || old_value || ' ' || new_value FROM settings_changes WHERE source = 'phone'`).Scan(&setting); err != nil {
		t.Fatal(err)
	}
	if setting != "strategies.example-pullback.max_order_value 50.00 40.00" {
		t.Errorf("recorded %q", setting)
	}
	wantIn(t, f.page("/strategies/example-pullback?strategy=tightened"), "The strategy&#39;s limit is stricter now.",
		`<span class="row-value">$40.00</span>`, "Made stricter ")
	body := f.page("/settings")
	wantIn(t, body, "example-pullback: largest order: $50.00 to $40.00")
	// The top-level limit, and so example-trend's, is unchanged.
	wantIn(t, body, `<span class="row-value">$100.00</span>`)

	// The approval's re-check reads the tightened limit at once, for that
	// strategy alone.
	o := f.propose(signals.KindBuy, "AAA", "1", "12.00")
	wantApprovals(t, f.act(approvePath, o.ID, fromAddr(phoneAddr)), "approved")
	_, snap := f.checker.last(t)
	if got := snap.Books["example-pullback"].Limits.MaxOrderValue.String(); got != "40.00" {
		t.Errorf("the approval checked example-pullback against %s, want 40.00", got)
	}
	if got := snap.Books["example-trend"].Limits.MaxOrderValue.String(); got != "100.00" {
		t.Errorf("the approval checked example-trend against %s, want 100.00", got)
	}

	// Task 013: a strategy's daily loss limit and sector share are tightened
	// alone too, and reach the re-check.
	for _, c := range []struct{ limit, value, result string }{
		{"daily_loss_limit", "30.00", "tightened"}, {"max_sector_share", "0.20", "tightened"}, {"max_sector_share", "0.25", "looser"},
	} {
		if w := f.tightenStrategy("example-trend", c.limit, c.value, phoneAddr); w.Header().Get("Location") != "/strategies/example-trend?strategy="+c.result+"#result" {
			t.Errorf("%s %s went back to %q, want the %s result", c.limit, c.value, w.Header().Get("Location"), c.result)
		}
	}
	wantIn(t, f.page("/settings"), "example-trend: stops for a day after losing: $50.00 to $30.00",
		"example-trend: largest share of its book in one sector: 30% (0.30) to 20% (0.20)")
	o = f.propose(signals.KindBuy, "BBB", "1", "12.00")
	wantApprovals(t, f.act(approvePath, o.ID, fromAddr(phoneAddr)), "approved")
	_, snap = f.checker.last(t)
	if l := snap.Books["example-trend"].Limits; l.DailyLossLimit.String() != "30.00" || l.MaxSectorShare.String() != "0.20" {
		t.Errorf("the approval checked example-trend against %s and %v, want 30.00 and 0.20", l.DailyLossLimit, l.MaxSectorShare)
	}
	if l := snap.Books["example-pullback"].Limits; l.DailyLossLimit.String() != "20.00" || l.MaxSectorShare.String() != "0.30" {
		t.Errorf("the approval checked example-pullback against %s and %v, want its own 20.00 and the top level's 0.30", l.DailyLossLimit, l.MaxSectorShare)
	}
}

// TestStrategiesShowsEachStrategysCapital is task 013's check: each
// strategy's capital, a strategy still waiting for it with the unassigned
// cash, and one given less than its capital now.
func TestStrategiesShowsEachStrategysCapital(t *testing.T) {
	f, _ := newTradingFixture(t)
	f.recordHoldings("2026-11-16T14:00:00Z", "700.00")
	tx, err := f.store.Writer().Begin()
	if err != nil {
		t.Fatal(err)
	}
	if err := limits.RecordChange(context.Background(), tx, f.clock.Now(), "books.example-trend.capital", "", "900.00", limits.NAS); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	body := f.page("/strategies")
	wantIn(t, body, "Capital $1,000.00; given $900.00 so far",
		"Capital $500.00", "Unassigned cash is $700.00, less than the capital a waiting strategy needs",
		`<span class="badge badge--blocked">Waiting for its capital</span>`)
}
