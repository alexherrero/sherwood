package web

import (
	"context"
	"net/http"
	"net/http/httptest"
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

func TestSettingsListsEachStrategysLimits(t *testing.T) {
	f, _ := newTradingFixture(t)
	body := f.page("/settings")
	wantIn(t, body, `<h2 class="card-title" id="strategies">Strategies</h2>`,
		"example-trend", "example-pullback",
		"Most holdings", `<span class="row-value">10</span>`, `<span class="row-value">5</span>`,
		`<span class="row-value">$50.00</span>`, `<span class="row-value">$100.00</span>`,
		`<span class="row-meta">From the top-level limits</span>`,
		"Pauses after a fall from its peak of", `<span class="row-value">15% (0.15)</span>`, `<span class="row-value">10% (0.10)</span>`)
	wantNotIn(t, body, "Resume example-")
}

func TestAPausedStrategyIsShownAndResumedOnlyFromAnApprovalDeviceWithAReason(t *testing.T) {
	f, _ := newTradingFixture(t)
	if _, err := f.store.Writer().Exec(`INSERT INTO strategy_pauses (strategy, action, at, source, reason) VALUES ('example-pullback', 'pause', ?, 'nas', ?)`,
		store.FormatTime(f.clock.Now()), "The book fell 12.0% from its peak."); err != nil {
		t.Fatal(err)
	}
	wantIn(t, f.page("/settings"), `<span class="badge badge--blocked">Paused</span>`,
		"The book fell 12.0% from its peak.", "Resume example-pullback")

	wantResult := func(w *httptest.ResponseRecorder, result string) {
		t.Helper()
		if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/settings?strategy="+result+"#strategies" {
			t.Fatalf("answer = %d to %q, want 303 to the %s result", w.Code, w.Header().Get("Location"), result)
		}
	}
	if w := f.resume("example-pullback", "Looked at it.", laptopAddr); w.Code != http.StatusForbidden {
		t.Errorf("from another device = %d, want 403", w.Code)
	}
	wantResult(f.resume("example-pullback", "   ", phoneAddr), "noreason")
	wantResult(f.resume("example-trend", "Looked at it.", phoneAddr), "notpaused")
	wantIn(t, f.page("/settings?strategy=noreason"), "A resume needs a reason")

	wantResult(f.resume("example-pullback", "Looked at it; the fall was one stock.", phoneAddr), "resumed")
	body := f.page("/settings?strategy=resumed")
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
func TestOneStrategysLimitIsTightenedFromSettings(t *testing.T) {
	f, _ := newTradingFixture(t)
	wantResult := func(w *httptest.ResponseRecorder, result string) {
		t.Helper()
		if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/settings?strategy="+result+"#strategies" {
			t.Fatalf("answer = %d to %q, want 303 to the %s result", w.Code, w.Header().Get("Location"), result)
		}
	}
	wantResult(f.tightenStrategy("example-pullback", "max_order_value", "60.00", phoneAddr), "looser")
	wantIn(t, f.page("/settings?strategy=looser"), "editing the strategy&#39;s limits in the strategy file on the NAS")
	wantResult(f.tightenStrategy("example-pullback", "max_order_value", "50.00", phoneAddr), "same")
	wantResult(f.tightenStrategy("example-pullback", "max_order_value", "lots", phoneAddr), "invalid")
	wantResult(f.tightenStrategy("example-pullback", "max_order_book", "0.10", phoneAddr), "unknown")
	wantResult(f.tightenStrategy("no-such-strategy", "max_order_value", "10.00", phoneAddr), "unknown")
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
	body := f.page("/settings?strategy=tightened")
	wantIn(t, body, "The strategy&#39;s limit is tightened.", `<span class="row-value">$40.00</span>`, "Tightened ",
		"example-pullback: largest order: $50.00 to $40.00")
	// The top-level limit, and so example-trend's, is unchanged.
	wantIn(t, body, "In force: $100.00")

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
	wantResult(f.tightenStrategy("example-trend", "daily_loss_limit", "30.00", phoneAddr), "tightened")
	wantResult(f.tightenStrategy("example-trend", "max_sector_share", "0.20", phoneAddr), "tightened")
	wantResult(f.tightenStrategy("example-trend", "max_sector_share", "0.25", phoneAddr), "looser")
	wantIn(t, f.page("/settings?strategy=tightened"), "example-trend: stops for a day after losing: $50.00 to $30.00",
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

// TestSettingsShowsEachStrategysCapital is task 013's Settings check: each
// strategy's capital, a strategy still waiting for it with the unassigned
// cash, and one given less than its capital now.
func TestSettingsShowsEachStrategysCapital(t *testing.T) {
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
	body := f.page("/settings")
	wantIn(t, body, "Capital $1,000.00; given $900.00 so far, and sherwood fund-books on the NAS moves the difference.",
		"Capital $500.00. The unassigned book has $700.00 of cash, short of it",
		`<span class="badge badge--blocked">Waiting for its capital</span>`)
}
