package intraday

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alexherrero/sherwood/internal/clock"
	"github.com/alexherrero/sherwood/internal/holdings"
	"github.com/alexherrero/sherwood/internal/money"
	"github.com/alexherrero/sherwood/internal/prices"
	"github.com/alexherrero/sherwood/internal/store"
)

// fakeSource gives one price per five minutes of the regular session.
type fakeSource struct {
	clk   *clock.Fake
	asked []string
	from  map[string]time.Time
	fail  map[string]error
}

func (*fakeSource) Name() string { return "made-up" }

func (f *fakeSource) DayPrices(_ context.Context, sym string, from time.Time) ([]prices.DayPrice, error) {
	f.asked = append(f.asked, sym)
	f.from[sym] = from
	if err := f.fail[sym]; err != nil {
		return nil, err
	}
	var out []prices.DayPrice
	for t := from.UTC().Truncate(prices.DayBar); !t.After(f.clk.Now()); t = t.Add(prices.DayBar) {
		if in, err := clock.NYSE().InRegularSession(t); err != nil {
			return nil, err
		} else if in && t.In(clock.Eastern).Format("15:04") < "16:00" || strings.HasPrefix(sym, "CRYPTO:") {
			out = append(out, prices.DayPrice{Start: t, Price: money.MustParsePrice("10.00")})
		}
	}
	if len(out) == 0 {
		return nil, prices.ErrNoData
	}
	return out, nil
}

type fixture struct {
	*Sampler
	t   *testing.T
	clk *clock.Fake
	src *fakeSource
	job time.Time
}

func et(t *testing.T, s string) time.Time {
	t.Helper()
	at, err := time.ParseInLocation("2006-01-02 15:04", s, clock.Eastern)
	if err != nil {
		t.Fatal(err)
	}
	return at
}

func newFixture(t *testing.T, now string, budget int, held ...string) *fixture {
	t.Helper()
	f := &fixture{t: t, clk: clock.NewFake(et(t, now))}
	st, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "s.db"), f.clk.Now())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	f.src = &fakeSource{clk: f.clk, from: map[string]time.Time{}, fail: map[string]error{}}
	f.Sampler = New(Config{Store: st, Clock: f.clk, Calendar: clock.NYSE(), Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Source: f.src, Budget: budget, NextJob: func(time.Time) (time.Time, error) { return f.job, nil }})
	var hs []holdings.Holding
	for _, sym := range held {
		hs = append(hs, holdings.Holding{Symbol: sym, Quantity: money.MustParseQuantity("1"), AverageCost: money.MustParseMoney("10.00"),
			Opened: time.Date(2026, 3, 2, 0, 0, 0, 0, clock.Eastern)})
	}
	if _, _, err := holdings.Record(context.Background(), st, holdings.Snapshot{Source: holdings.SourceImport,
		AsOf: f.clk.Now().AddDate(0, 0, -30), Holdings: hs, Cash: money.MustParseMoney("0")}); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *fixture) exec(q string, args ...any) {
	f.t.Helper()
	if _, err := f.Store.Writer().Exec(q, args...); err != nil {
		f.t.Fatal(err)
	}
}

// at moves the clock and makes one pass, and returns what it asked for.
func (f *fixture) at(when string) string {
	f.t.Helper()
	f.clk.Set(et(f.t, when))
	f.src.asked = nil
	if err := f.pass(context.Background()); err != nil {
		f.t.Fatal(err)
	}
	return strings.Join(f.src.asked, " ")
}

// Mon 16 Nov 2026 is a trading day.
func TestHeldStocksAreAskedForHourlyWhileTheMarketIsOpen(t *testing.T) {
	f := newFixture(t, "2026-11-16 10:00", 500, "AAAA", "BBBB")
	for _, c := range []struct{ when, want string }{
		{"2026-11-16 10:00", "AAAA BBBB"}, {"2026-11-16 10:30", ""}, {"2026-11-16 11:01", "AAAA BBBB"},
		// After the close: once more for the last bar, then nothing until
		// the next session has begun.
		{"2026-11-16 16:01", ""}, {"2026-11-16 16:03", "AAAA BBBB"}, {"2026-11-16 20:00", ""},
		{"2026-11-17 08:00", ""}, {"2026-11-17 09:36", "AAAA BBBB"},
	} {
		if got := f.at(c.when); got != c.want {
			t.Errorf("at %s it asked for %q, want %q", c.when, got, c.want)
		}
	}
	// The first fetch reaches back six sessions; a later one starts at the
	// last bar kept, which may have been forming.
	if got := f.src.from["AAAA"]; !got.Equal(et(t, "2026-11-16 15:55")) {
		t.Errorf("the last fetch started at %v", got)
	}
	ps, err := Since(context.Background(), f.Store.Reader(), "AAAA", et(t, "2026-11-16 09:30"))
	if err != nil || len(ps) != 78+2 {
		t.Fatalf("%d prices are kept, %v", len(ps), err)
	}
	if last := ps[len(ps)-1].At; !last.Equal(et(t, "2026-11-17 09:36")) {
		t.Errorf("a bar still forming stands at %v, want when it was fetched", last)
	}
	if first, err := Since(context.Background(), f.Store.Reader(), "AAAA", time.Time{}); err != nil || !first[0].At.Equal(et(t, "2026-11-09 09:35")) {
		t.Errorf("the first price kept is at %v, %v", first[0].At, err)
	}
}

func TestWhatYouLookAtComesFirstAndOftener(t *testing.T) {
	f := newFixture(t, "2026-11-16 10:00", 500, "AAAA", "BBBB")
	f.Viewed("WWWW")
	for _, c := range []struct{ when, want string }{
		{"2026-11-16 10:00", "WWWW AAAA BBBB"}, {"2026-11-16 10:03", ""},
	} {
		if got := f.at(c.when); got != c.want {
			t.Errorf("at %s it asked for %q, want %q", c.when, got, c.want)
		}
	}
	f.clk.Set(et(t, "2026-11-16 10:05"))
	f.Viewed("WWWW", "BBBB")
	if got := f.at("2026-11-16 10:05"); got != "BBBB WWWW" {
		t.Errorf("five minutes on it asked for %q", got)
	}
	// Three minutes after the page closed it no longer counts.
	if got := f.at("2026-11-16 10:12"); got != "" {
		t.Errorf("with the page closed it asked for %q", got)
	}
}

// With the app open all day, the interval grows so the allowance lasts until
// the close, and the allowance is never passed.
func TestTheAllowanceLastsTheDay(t *testing.T) {
	f := newFixture(t, "2026-11-16 09:31", 100, "AAAA", "BBBB", "CCCC", "DDDD")
	made, lastHour := 0, 0
	for now := et(t, "2026-11-16 09:31"); now.Before(et(t, "2026-11-16 16:00")); now = now.Add(time.Minute) {
		f.clk.Set(now)
		f.Viewed("AAAA", "BBBB", "CCCC", "DDDD")
		f.src.asked = nil
		if err := f.pass(context.Background()); err != nil {
			t.Fatal(err)
		}
		made += len(f.src.asked)
		if now.After(et(t, "2026-11-16 15:00")) {
			lastHour += len(f.src.asked)
		}
	}
	if made > 100 || made < 80 || lastHour == 0 {
		t.Errorf("%d requests of 100, %d in the last hour", made, lastHour)
	}
	// A restart does not forget the count.
	again := New(f.Config)
	if used, err := again.used(context.Background(), f.clk.Now()); err != nil || used != made {
		t.Errorf("after a restart %d are counted, %v; want %d", used, err, made)
	}
	f.exec(`UPDATE intraday_requests SET requests = 100`)
	f.Viewed("NEWW")
	if got := f.at("2026-11-16 15:59"); got != "" {
		t.Errorf("with nothing left it asked for %q", got)
	}
}

func TestItStandsStillAroundAJob(t *testing.T) {
	f := newFixture(t, "2026-11-16 10:00", 500, "AAAA")
	f.job = et(t, "2026-11-16 10:01")
	if got := f.at("2026-11-16 10:00"); got != "" {
		t.Errorf("a minute before a job it asked for %q", got)
	}
	f.job = et(t, "2026-11-16 16:30")
	f.exec(`INSERT INTO job_runs (job_name, trading_date, input_hash, started_at) VALUES ('made-up', '2026-11-16', 'x', ?)`,
		store.FormatTime(et(t, "2026-11-16 10:01")))
	if got := f.at("2026-11-16 10:02"); got != "" {
		t.Errorf("while a job runs it asked for %q", got)
	}
	f.exec(`UPDATE job_runs SET outcome = 'succeeded', finished_at = ?`, store.FormatTime(et(t, "2026-11-16 10:03")))
	if got := f.at("2026-11-16 10:04"); got != "AAAA" {
		t.Errorf("after the job it asked for %q", got)
	}
}

func TestARefusalStopsThePassAndAnUnknownStockDoesNot(t *testing.T) {
	f := newFixture(t, "2026-11-16 10:00", 500, "AAAA", "BBBB")
	f.src.fail["AAAA"] = fmt.Errorf("%w: none", prices.ErrNoData)
	if got := f.at("2026-11-16 10:00"); got != "AAAA BBBB" {
		t.Errorf("it asked for %q", got)
	}
	f.src.fail["AAAA"] = prices.ErrBadResponse
	f.clk.Set(et(t, "2026-11-16 11:30"))
	f.src.asked = nil
	if err := f.pass(context.Background()); !errors.Is(err, prices.ErrBadResponse) || len(f.src.asked) != 1 {
		t.Errorf("a refusal gave %v after asking for %v", err, f.src.asked)
	}
}

func TestACoinIsAskedForAroundTheClock(t *testing.T) {
	f := newFixture(t, "2026-11-14 03:00", 500, "CRYPTO:BTC") // a Saturday night
	if got := f.at("2026-11-14 03:00"); got != "CRYPTO:BTC" {
		t.Errorf("it asked for %q", got)
	}
	if got := f.at("2026-11-14 04:01"); got != "CRYPTO:BTC" {
		t.Errorf("an hour later it asked for %q", got)
	}
}

func TestOldPricesAreDropped(t *testing.T) {
	f := newFixture(t, "2026-11-16 10:00", 500, "AAAA")
	f.exec(`INSERT INTO intraday_prices VALUES ('AAAA', ?, '9.00', 'made-up', ?)`,
		store.FormatTime(et(t, "2026-10-30 10:00")), store.FormatTime(et(t, "2026-10-30 10:05")))
	f.at("2026-11-16 10:00")
	if _, ok, err := Before(context.Background(), f.Store.Reader(), "AAAA", et(t, "2026-11-02 00:00")); ok || err != nil {
		t.Errorf("a price from seventeen days ago is still kept, %v", err)
	}
}

// A run ends with its context, and a panic in the source ends only this.
func TestRunNeverTakesSherwoodDown(t *testing.T) {
	f := newFixture(t, "2026-11-16 10:00", 500, "AAAA")
	f.Source = panicky{}
	done := make(chan struct{})
	go func() { f.Run(context.Background()); close(done) }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("a panic did not end the run")
	}
}

type panicky struct{}

func (panicky) Name() string { return "made-up" }
func (panicky) DayPrices(context.Context, string, time.Time) ([]prices.DayPrice, error) {
	panic("made up")
}
