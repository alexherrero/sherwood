package research

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/shopspring/decimal"

	"github.com/alexherrero/sherwood/internal/clock"
	"github.com/alexherrero/sherwood/internal/logging/loggingtest"
	"github.com/alexherrero/sherwood/internal/prices"
	"github.com/alexherrero/sherwood/internal/store"
)

const testContact = "Example Name someone@example.com"

// fakeActions is a dividend source that answers from a map, counting calls.
type fakeActions struct {
	mu    sync.Mutex
	by    map[string][]prices.Action
	fail  map[string]error
	calls []string
}

func (f *fakeActions) Name() string { return "tiingo" }

func (f *fakeActions) Actions(_ context.Context, sym string, from, to time.Time) ([]prices.Action, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, sym+" "+from.Format(time.DateOnly)+" "+to.Format(time.DateOnly))
	if err := f.fail[sym]; err != nil {
		return nil, err
	}
	return f.by[sym], nil
}

// fakeSEC serves the fixtures, refusing a request without the contact.
type fakeSEC struct {
	*httptest.Server
	mu       sync.Mutex
	requests []string
	down     bool
}

func newFakeSEC(t *testing.T) *fakeSEC {
	t.Helper()
	f := &fakeSEC{}
	tickers, facts := fixture(t, "company_tickers.json"), fixture(t, "companyfacts.json")
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.requests = append(f.requests, r.URL.Path)
		down := f.down
		f.mu.Unlock()
		if r.Header.Get("User-Agent") != testContact {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		switch {
		case down:
			w.WriteHeader(http.StatusServiceUnavailable)
		case r.URL.Path == "/files/company_tickers.json":
			_, _ = w.Write(tickers)
		case r.URL.Path == "/api/xbrl/companyfacts/CIK0001111111.json":
			_, _ = w.Write(facts)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(f.Close)
	return f
}

func (f *fakeSEC) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.requests)
}

func (f *fakeSEC) setDown() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.down = true
}

type rig struct {
	r     *Refresher
	store *store.Store
	clock *clock.Fake
	divs  *fakeActions
	sec   *fakeSEC
	logs  *loggingtest.Output
}

func newRig(t *testing.T) *rig {
	t.Helper()
	now := time.Date(2026, 6, 1, 19, 30, 0, 0, clock.Eastern)
	s, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "test.db"), now)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	log, out := loggingtest.New(t)
	g := &rig{store: s, clock: clock.NewFake(now), logs: out, sec: newFakeSEC(t),
		divs: &fakeActions{by: map[string][]prices.Action{
			"WIDG": {{Date: ymd("2010-03-01"), Dividend: decimal.RequireFromString("0.5")},
				{Date: ymd("2020-06-01"), Split: decimal.NewFromInt(2)}},
		}, fail: map[string]error{}}}
	g.r = &Refresher{Store: s, Clock: g.clock, Log: log, Dividends: g.divs,
		SEC: &EDGAR{Contact: testContact, BaseURL: g.sec.URL, TickersURL: g.sec.URL + "/files/company_tickers.json",
			MinInterval: time.Nanosecond}}
	return g
}

func (g *rig) load(t *testing.T, sym string) *Data {
	t.Helper()
	m, err := Load(context.Background(), g.store.Reader(), "tiingo", []string{sym})
	if err != nil {
		t.Fatal(err)
	}
	return m[sym]
}

func TestRefreshStoresDividendsAndSECFigures(t *testing.T) {
	g := newRig(t)
	sum, err := g.r.Refresh(context.Background(), []string{"WIDG", "EXFD", "CRYPTO:BTC", "WIDG"})
	if err != nil {
		t.Fatal(err)
	}
	if sum.Reached != 2 || sum.SECStored != 1 || sum.SECNotCovered != 1 {
		t.Errorf("summary = %s", sum)
	}
	if len(g.divs.calls) != 2 || g.divs.calls[1] != "WIDG 2001-06-01 2026-06-01" {
		t.Errorf("reach calls = %v (25 years back, coins skipped)", g.divs.calls)
	}
	d := g.load(t, "WIDG")
	if len(d.Dividends) != 1 || len(d.Splits) != 1 || d.DividendsFrom != ymd("2001-06-01") || d.Reach.Outcome != Stored {
		t.Errorf("dividends %+v, splits %+v, from %s, reach %+v", d.Dividends, d.Splits, d.DividendsFrom, d.Reach)
	}
	if d.Company == nil || d.Company.Name != "Example Widgets Inc" || len(d.Facts) == 0 || d.SEC.Outcome != Stored {
		t.Errorf("company %+v, %d facts, sec %+v", d.Company, len(d.Facts), d.SEC)
	}
	// Round trip: the loaded facts give the same figures as the parsed ones.
	if got := Compute(d.Facts, nil, ymd("2025-06-01")); got == nil || text(got.Revenue) != "1250" {
		t.Errorf("figures from stored facts = %+v", got)
	}
	ex := g.load(t, "EXFD")
	if ex.SEC.Outcome != NotCovered || !strings.Contains(ex.View(ymd("2026-06-01")).NoFundamentals, "the SEC lists no company under EXFD") {
		t.Errorf("EXFD = %+v", ex.SEC)
	}
	if strings.Contains(g.logs.String(), "someone@example.com") {
		t.Error("the contact reached the log")
	}
}

func TestRefreshSkipsWhatIsFresh(t *testing.T) {
	g := newRig(t)
	if _, err := g.r.Refresh(context.Background(), []string{"WIDG"}); err != nil {
		t.Fatal(err)
	}
	before := g.sec.count()
	g.clock.Set(g.clock.Now().Add(6 * 24 * time.Hour))
	sum, err := g.r.Refresh(context.Background(), []string{"WIDG"})
	if err != nil {
		t.Fatal(err)
	}
	if sum.Reached != 0 || sum.SECFresh != 1 || g.sec.count() != before || len(g.divs.calls) != 1 {
		t.Errorf("a fresh stock was fetched again: %s", sum)
	}
	g.clock.Set(g.clock.Now().Add(2 * 24 * time.Hour))
	if sum, _ = g.r.Refresh(context.Background(), []string{"WIDG"}); sum.SECStored != 1 {
		t.Errorf("a week-old stock was not fetched again: %s", sum)
	}
}

func TestAFailedFetchKeepsTheStoredData(t *testing.T) {
	g := newRig(t)
	if _, err := g.r.Refresh(context.Background(), []string{"WIDG"}); err != nil {
		t.Fatal(err)
	}
	g.sec.setDown()
	g.clock.Set(g.clock.Now().Add(8 * 24 * time.Hour))
	sum, err := g.r.Refresh(context.Background(), []string{"WIDG"})
	if err != nil {
		t.Fatal(err)
	}
	if sum.SECFailed != 1 {
		t.Errorf("summary = %s", sum)
	}
	d := g.load(t, "WIDG")
	if d.SEC.Outcome != Failed || len(d.Facts) == 0 || d.SEC.Stored.IsZero() {
		t.Errorf("after a failure: %+v with %d facts", d.SEC, len(d.Facts))
	}
	if d.View(ymd("2025-06-01")).Fundamentals == nil {
		t.Error("the stored figures were lost")
	}
}

func TestRefreshRecordsAFailedReachAndTriesAgain(t *testing.T) {
	g := newRig(t)
	g.divs.fail["WIDG"] = errors.New("tiingo: HTTP status 429 for WIDG")
	g.divs.fail["NONE"] = fmt.Errorf("%w: tiingo does not know NONE", prices.ErrNoData)
	sum, err := g.r.Refresh(context.Background(), []string{"WIDG", "NONE"})
	if err != nil {
		t.Fatal(err)
	}
	if sum.ReachFailed != 2 || g.load(t, "WIDG").Reach.Outcome != Failed || g.load(t, "NONE").Reach.Outcome != NotCovered {
		t.Errorf("summary = %s", sum)
	}
	delete(g.divs.fail, "WIDG")
	if sum, _ = g.r.Refresh(context.Background(), []string{"WIDG"}); sum.Reached != 1 {
		t.Errorf("the failed reach was not tried again: %s", sum)
	}
}

func TestRefreshCapsTheReaches(t *testing.T) {
	g := newRig(t)
	g.r.MaxReaches = 1
	sum, err := g.r.Refresh(context.Background(), []string{"AAAA", "BBBB", "CCCC"})
	if err != nil {
		t.Fatal(err)
	}
	if sum.Reached != 1 || sum.ReachLeft != 2 {
		t.Errorf("summary = %s", sum)
	}
}

func TestRefreshWithoutAContactSkipsTheSEC(t *testing.T) {
	g := newRig(t)
	g.r.SEC.Contact = ""
	sum, err := g.r.Refresh(context.Background(), []string{"WIDG"})
	if err != nil {
		t.Fatal(err)
	}
	if sum.SECSkipped != "research.sec_contact is not set" || g.sec.count() != 0 {
		t.Errorf("summary = %s, %d requests", sum, g.sec.count())
	}
	if !strings.Contains(g.logs.String(), "research.sec_contact is not set") {
		t.Error("the log does not say why")
	}
}

// TestTheReachReplacesItsRange checks the long reach removes a stored
// dividend or split in its range that its response no longer gives, and
// keeps one from before its range.
func TestTheReachReplacesItsRange(t *testing.T) {
	g := newRig(t)
	at := store.FormatTime(g.clock.Now())
	for _, q := range []string{
		`INSERT INTO dividends (symbol, ex_date, amount, source, fetched_at) VALUES ('WIDG', '2020-03-02', '9', 'tiingo', ?)`,
		`INSERT INTO splits (symbol, ex_date, factor, source, fetched_at) VALUES ('WIDG', '2019-05-01', '3', 'tiingo', ?)`,
		`INSERT INTO dividends (symbol, ex_date, amount, source, fetched_at) VALUES ('WIDG', '1999-03-02', '1', 'tiingo', ?)`,
	} {
		if _, err := g.store.Writer().Exec(q, at); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := g.r.Refresh(context.Background(), []string{"WIDG"}); err != nil {
		t.Fatal(err)
	}
	d := g.load(t, "WIDG")
	var dates []string
	for _, x := range d.Dividends {
		dates = append(dates, x.ExDate.Format(time.DateOnly))
	}
	for _, x := range d.Splits {
		dates = append(dates, "split "+x.ExDate.Format(time.DateOnly))
	}
	if strings.Contains(strings.Join(dates, " "), "2020-03-02") || strings.Contains(strings.Join(dates, " "), "2019-05-01") ||
		!strings.Contains(strings.Join(dates, " "), "1999-03-02") {
		t.Errorf("stored after the reach: %v", dates)
	}
}
