package execution

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/alexherrero/sherwood/internal/broker"
	"github.com/alexherrero/sherwood/internal/broker/brokertest"
	"github.com/alexherrero/sherwood/internal/broker/paper"
	"github.com/alexherrero/sherwood/internal/clock"
	"github.com/alexherrero/sherwood/internal/halt"
	"github.com/alexherrero/sherwood/internal/holdings"
	"github.com/alexherrero/sherwood/internal/logging/loggingtest"
	"github.com/alexherrero/sherwood/internal/money"
)

// Every symbol, amount and strategy here is made up.

// liveHarness is newHarness with the fake as the live broker.
func liveHarness(t *testing.T) *harness {
	t.Helper()
	h := newHarness(t, passAll{})
	log, _ := loggingtest.New(t)
	var err error
	if h.ex, err = New(Config{Store: h.store, Clock: h.clock, Calendar: clock.NYSE(), Adapter: h.fake, Checker: passAll{},
		Switch: h.sw, Strategy: h.strategy, Logger: log, Live: true}); err != nil {
		t.Fatal(err)
	}
	return h
}

func cashNow(t *testing.T, h *harness) (string, string) {
	t.Helper()
	b, err := holdings.CurrentBooks(context.Background(), h.store.Reader())
	if err != nil {
		t.Fatal(err)
	}
	return b.Cash.Amount.String(), b.CashOf("test-trend").String()
}

// TestReconciliationRecordsALiveDividendBeforeComparingTheCash checks a
// dividend the live broker paid after the account was read is recorded in
// the book that held the shares, so the cash agrees and nothing halts; a
// pending one waits, one paid before the import is already in its cash,
// and a second run records nothing again.
func TestReconciliationRecordsALiveDividendBeforeComparingTheCash(t *testing.T) {
	h := liveHarness(t)
	h.hold(t, map[string]string{"AAA": "10"}) // imported at prevShut, with 10000.00
	h.agree(map[string]string{"AAA": "10"})
	paidAt := time.Date(2026, 3, 3, 6, 0, 0, 0, clock.Eastern)
	record := time.Date(2026, 3, 3, 0, 0, 0, 0, time.UTC)
	h.fake.Divs = []broker.Dividend{
		{ID: "d-paid", Symbol: "AAA", Amount: money.MustParseMoney("4.10"), Shares: q("10"), RecordDate: record,
			PaidAt: paidAt, State: broker.DividendPaid},
		{ID: "d-before", Symbol: "AAA", Amount: money.MustParseMoney("4.00"), Shares: q("10"), RecordDate: record,
			PaidAt: prevShut.Add(-time.Hour), State: broker.DividendPaid},
		{ID: "d-pending", Symbol: "AAA", Amount: money.MustParseMoney("4.20"), Shares: q("10"), RecordDate: record,
			State: broker.DividendPending},
	}
	h.fake.Acct.Cash = money.MustParseMoney("10004.10")
	res := h.reconcile(t)
	if len(res.Differences) != 0 || len(res.Dividends) != 1 || res.Dividends[0].BrokerID != "d-paid" {
		t.Fatalf("differences %q, dividends %+v; want d-paid recorded and no difference", res.Differences, res.Dividends)
	}
	if total, own := cashNow(t, h); total != "10004.10" || own != "10004.10" {
		t.Errorf("cash %s, test-trend's %s; want 10004.10 for both: test-trend owns all the cash", total, own)
	}
	if res := h.reconcile(t); len(res.Differences) != 0 || len(res.Dividends) != 0 {
		t.Errorf("a second run: differences %q, dividends %+v", res.Differences, res.Dividends)
	}
	if h.halted(t).Has(halt.Reconciliation) {
		t.Error("trading halted")
	}
}

// TestAReinvestedDividendHalts checks a reinvested dividend is a
// difference that halts trading and names reinvestment.
func TestAReinvestedDividendHalts(t *testing.T) {
	h := liveHarness(t)
	h.hold(t, map[string]string{"AAA": "10"})
	h.agree(map[string]string{"AAA": "10"})
	h.fake.Divs = []broker.Dividend{{ID: "d-drip", Symbol: "AAA", Amount: money.MustParseMoney("4.10"), Shares: q("10"),
		RecordDate: time.Date(2026, 2, 27, 0, 0, 0, 0, time.UTC), PaidAt: time.Date(2026, 3, 3, 6, 0, 0, 0, clock.Eastern),
		State: broker.DividendReinvested}}
	res := h.reconcile(t)
	if !strings.Contains(strings.Join(res.Differences, " "), "turn off dividend reinvestment") || !h.halted(t).Has(halt.Reconciliation) {
		t.Fatalf("differences %q; want reinvestment named and a reconciliation halt", res.Differences)
	}
}

// TestAFailedDividendListingHalts checks the listing is a broker call: a
// failure halts as a broker error and stops the run.
func TestAFailedDividendListingHalts(t *testing.T) {
	h := liveHarness(t)
	h.hold(t, map[string]string{"AAA": "10"})
	h.agree(map[string]string{"AAA": "10"})
	h.fake.Fail(brokertest.Dividends, errors.New("made-up failure"))
	h.clock.Set(sendTime.Add(-35 * time.Minute))
	if _, err := h.ex.Reconcile(context.Background()); !errors.Is(err, ErrHalted) || !h.halted(t).Has(halt.BrokerError) {
		t.Fatalf("err = %v, halts %+v; want a broker error halt", err, h.halted(t).Active)
	}
}

// TestAPaperDividendInLiveModeIsLeftOutOfTheCashCompared checks a paper
// dividend, recorded in live mode, is taken back out of the cash before it
// is compared with the live broker's, as the paper fills are.
func TestAPaperDividendInLiveModeIsLeftOutOfTheCashCompared(t *testing.T) {
	h, paper := coinHarness(t, true)
	h.hold(t, map[string]string{"AAA": "10"})
	h.agree(map[string]string{"AAA": "10"})
	paper.Divs = []broker.Dividend{{ID: "paper:AAA:2026-03-03", Symbol: "AAA", Amount: money.MustParseMoney("3.00"),
		Shares: q("4"), RecordDate: session, PaidAt: session, State: broker.DividendPaid}}
	res := h.reconcile(t)
	if len(res.Differences) != 0 || len(res.Dividends) != 1 {
		t.Fatalf("differences %q, dividends %+v; want the paper dividend recorded and no difference", res.Differences, res.Dividends)
	}
	if total, _ := cashNow(t, h); total != "10003.00" {
		t.Errorf("recorded cash %s, want 10003.00", total)
	}
}

// TestPaperModeRecordsAStoredDividendOnItsExDate checks the paper broker as
// the adapter: a holding through an ex-date in the stored dividend records
// gets the cash in its book at the morning's reconciliation, which stays
// clean, and the next one pays nothing again.
func TestPaperModeRecordsAStoredDividendOnItsExDate(t *testing.T) {
	h := newHarness(t, passAll{})
	pb, err := paper.New(paper.Config{Store: h.store, Clock: h.clock, Calendar: clock.NYSE(), Policy: money.WholeShares,
		DividendSource: "primary"})
	if err != nil {
		t.Fatal(err)
	}
	log, _ := loggingtest.New(t)
	if h.ex, err = New(Config{Store: h.store, Clock: h.clock, Calendar: clock.NYSE(), Adapter: pb, Checker: passAll{},
		Switch: h.sw, Strategy: h.strategy, Logger: log}); err != nil {
		t.Fatal(err)
	}
	h.hold(t, map[string]string{"AAA": "10"}) // test-trend's, recorded at prevShut
	if _, err := h.store.Writer().Exec(`INSERT INTO dividends (symbol, ex_date, amount, source, fetched_at)
		VALUES ('AAA', '2026-03-03', '0.25', 'primary', '2026-03-01T00:00:00.000000000Z')`); err != nil {
		t.Fatal(err)
	}
	res := h.reconcile(t) // 09:00 on the ex-date
	if len(res.Differences) != 0 || len(res.Dividends) != 1 || res.Dividends[0].BrokerID != "paper:AAA:2026-03-03" {
		t.Fatalf("differences %q, dividends %+v", res.Differences, res.Dividends)
	}
	if total, own := cashNow(t, h); total != "10002.50" || own != "10002.50" {
		t.Errorf("cash %s, test-trend's %s; want 10002.50", total, own)
	}
	if res := h.reconcile(t); len(res.Dividends) != 0 || len(res.Differences) != 0 {
		t.Errorf("a second run: %+v", res)
	}
}
