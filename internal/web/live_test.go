package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/alexherrero/sherwood/internal/config"
	"github.com/alexherrero/sherwood/internal/limits"
	"github.com/alexherrero/sherwood/internal/store"
)

// Every value here is made up. The example strategy file asks for 4 weeks of
// paper trading.

// newLiveFixture is a live-mode fixture with the example strategy file, live
// mode recorded as at start-up, and a paper record that began paperWeeks
// before live mode was.
func newLiveFixture(t *testing.T, mode config.Mode, paperWeeks int, edit func(*Config)) *fixture {
	t.Helper()
	f := newFixtureWith(t, mode, func(_ *fixture, cfg *Config) {
		cfg.Strategy = exampleStrategy(t)
		if edit != nil {
			edit(cfg)
		}
	})
	now := f.clock.Now()
	f.recordHoldings(now.Add(-time.Duration(paperWeeks)*7*24*time.Hour).Format(time.RFC3339), "1000.00")
	if _, err := limits.RecordMode(context.Background(), f.store, mode, now); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *fixture) confirm(token string, from string) *httptest.ResponseRecorder {
	f.t.Helper()
	c, tok := f.session()
	if token == "session" {
		token = tok
	}
	return f.postSwitch(confirmLivePath, token, c, fromAddr(from))
}

func wantLive(t *testing.T, w *httptest.ResponseRecorder, result string) {
	t.Helper()
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/settings?live="+result+"#live" {
		t.Fatalf("answer = %d to %q, want 303 to the %s result\n%s", w.Code, w.Header().Get("Location"), result, w.Body)
	}
}

func (f *fixture) gate() limits.Gate {
	f.t.Helper()
	g, err := limits.ReadGate(context.Background(), f.store.Reader(), f.srv.strategy, f.srv.mode, f.clock.Now())
	if err != nil {
		f.t.Fatal(err)
	}
	return g
}

func TestTheConfirmationNeedsTheTokenAndAnApprovalDevice(t *testing.T) {
	f := newLiveFixture(t, config.ModeLive, 5, nil)
	if w := f.confirm("", phoneAddr); w.Code != http.StatusForbidden {
		t.Errorf("without the anti-forgery token = %d, want 403", w.Code)
	}
	if w := f.confirm("not-the-token", phoneAddr); w.Code != http.StatusForbidden {
		t.Errorf("with a wrong token = %d, want 403", w.Code)
	}
	if w := f.confirm("session", laptopAddr); w.Code != http.StatusForbidden {
		t.Errorf("from a device that is not an approval device = %d, want 403", w.Code)
	}
	if n := f.phoneChanges(); n != 0 || f.gate().Confirmed {
		t.Fatalf("%d changes recorded, want none", n)
	}

	wantLive(t, f.confirm("session", phoneAddr), "confirmed")
	var setting, value, source string
	if err := f.store.Reader().QueryRow(`SELECT setting, new_value, source FROM settings_changes
		WHERE source = 'phone'`).Scan(&setting, &value, &source); err != nil {
		t.Fatal(err)
	}
	if setting != limits.LiveSetting || value != f.srv.strategy.Hash || source != "phone" {
		t.Errorf("recorded %s = %s from %s", setting, value, source)
	}
	if g := f.gate(); !g.Open() {
		t.Errorf("gate after the confirmation = %+v", g)
	}
	// The running sherwood built no adapter, so a restart is needed.
	wantIn(t, f.page("/settings?live=confirmed"), "Live mode is confirmed.", "Restart sherwood on the NAS to start live trading",
		"Ready for live: 4 of 4", "Live mode confirmed", "The mode recorded as live")
	wantIn(t, f.page("/"), "Live mode is confirmed, but live trading is not on yet")
	wantNotIn(t, f.page("/settings"), `action="/settings/live"`)

	wantLive(t, f.confirm("session", phoneAddr), "already")
	if n := f.phoneChanges(); n != 1 {
		t.Errorf("%d confirmations recorded, want 1", n)
	}
}

func TestTheConfirmationIsRefusedInPaperModeOrBeforeThePaperPeriodEnds(t *testing.T) {
	paper := newLiveFixture(t, config.ModePaper, 5, nil)
	wantNotIn(t, paper.page("/settings"), `action="/settings/live"`)
	wantLive(t, paper.confirm("session", phoneAddr), "paper")

	short := newLiveFixture(t, config.ModeLive, 3, nil)
	body := short.page("/settings")
	wantIn(t, body, "Live trading is off, so nothing is sent to the broker.", "The paper record is 3 weeks long, and the strategy file asks for at least 4 weeks.",
		"3 of at least 4 weeks")
	wantNotIn(t, body, `action="/settings/live"`)
	wantIn(t, short.page("/"), "Live trading is off:", "The paper record is 3 weeks long")
	wantLive(t, short.confirm("session", phoneAddr), "short")
	if paper.phoneChanges()+short.phoneChanges() != 0 {
		t.Error("a refused confirmation was recorded")
	}
}

func TestSettingsShowsTheGateBesideThePaperRecord(t *testing.T) {
	f := newLiveFixture(t, config.ModeLive, 5, nil)
	body := f.page("/settings")
	wantIn(t, body, "Paper record", "Weeks so far", "Live mode needs at least 4",
		`id="live"`, "Confirmed in the app", "5 of at least 4 weeks", `action="/settings/live"`, "Confirm live mode",
		"Live mode has not been confirmed in the app for this strategy file.")

	on := newLiveFixture(t, config.ModeLive, 5, func(cfg *Config) { cfg.LiveTrading = true })
	wantIn(t, on.page("/settings"), "Live trading is on: orders are placed with the broker and use real money.",
		// Automatic orders start off with real money, and turning them on
		// says what that means.
		"Every order waits for your approval", "Turning this on lets sherwood buy and sell with real money without asking you.")
}

// TestSettingsShowsBookMovesInTheHistory is task 007's settings-history
// check: starting cash, an assigned holding and a rebalance read as words.
func TestSettingsShowsBookMovesInTheHistory(t *testing.T) {
	f := newFixture(t)
	for _, row := range [][3]string{
		{"books.made-up-steady.starting_cash", "", "800.00"},
		{"books.made-up-steady.shares.AAA", "", "6"},
		{"books.made-up-steady.shares.AAA", "6", "10"},
		{"books.made-up-swing.cash", "200.00", "600.00"},
		{"books.made-up-steady.capital", "", "800.00"},
		{"books.made-up-swing.capital", "800.00", "900.00"},
		{"books.made-up-swing.rebalanced", "0.00", "-40.00"},
	} {
		var old any
		if row[1] != "" {
			old = row[1]
		}
		if _, err := f.store.Writer().Exec(`INSERT INTO settings_changes (changed_at, setting, old_value, new_value, source)
			VALUES (?, ?, ?, ?, 'nas')`, store.FormatTime(f.clock.Now()), row[0], old, row[2]); err != nil {
			t.Fatal(err)
		}
	}
	wantIn(t, f.page("/settings"),
		"made-up-steady&#39;s starting cash set to $800.00",
		"made-up-steady&#39;s AAA shares set to 6, assigned from the unassigned book",
		"made-up-steady&#39;s AAA shares: 6 to 10",
		"made-up-swing&#39;s cash: $200.00 to $600.00",
		"made-up-steady&#39;s capital set to $800.00",
		"made-up-swing&#39;s capital: $800.00 to $900.00",
		"Cash moved into made-up-swing by rebalances, in all: $0.00 to -$40.00")
}

// In live mode a paper_only strategy keeps the paper setting, so Settings
// says how it stands and changes it on its own.
func TestPaperOnlyStrategiesHaveTheirOwnAutomaticOrders(t *testing.T) {
	f := newFixtureWith(t, config.ModeLive, func(_ *fixture, cfg *Config) { cfg.Strategy = coinStrategy(t) })
	wantIn(t, f.page("/settings"), "test-coin trades on paper only, and has its own setting: its orders go out unless you decline them.")
	c, token := f.session()
	w := f.postSwitch(automaticPath, token, c, fromAddr(phoneAddr), automaticField, "off", automaticModeField, "paper")
	if got := w.Header().Get("Location"); got != "/settings?automatic=paper-off#automatic" {
		t.Fatalf("turning it off = %d to %q", w.Code, got)
	}
	wantIn(t, f.page("/settings?automatic=paper-off"), "Automatic orders are off for paper-only strategies.", "its orders wait for you too")
	wantNotIn(t, newFixture(t).page("/settings"), "trades on paper only")
}
