package web

import (
	"net/http"
	"net/http/httptest"
	"testing"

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
		`<span class="row-value">$50.00</span>`, "$100.00, from the top-level limits",
		"Pauses after a fall from its peak of", "15% (0.15), from the top-level limits", "10% (0.10)")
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
