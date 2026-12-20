package paper

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/alexherrero/sherwood/internal/broker"
	"github.com/alexherrero/sherwood/internal/clock"
	"github.com/alexherrero/sherwood/internal/holdings"
	"github.com/alexherrero/sherwood/internal/money"
	"github.com/alexherrero/sherwood/internal/orders"
)

// Every symbol, amount and strategy here is made up.

// storeDividend stores a dividend record as the research data job does.
func storeDividend(t *testing.T, h *harness, sym, exDate, amount string) {
	t.Helper()
	if _, err := h.store.Writer().Exec(`INSERT INTO dividends (symbol, ex_date, amount, source, fetched_at)
		VALUES (?, ?, ?, 'primary', '2026-03-01T00:00:00.000000000Z')`, sym, exDate, amount); err != nil {
		t.Fatal(err)
	}
}

// TestDividendsPayTheBooksItWorksOnTheExDate checks the paper broker owes a
// dividend on each stored record whose ex-date has begun, on the shares the
// books it works held as it began, rounded to the cent, and none on a
// record not yet begun, before since, or for a stock not held.
func TestDividendsPayTheBooksItWorksOnTheExDate(t *testing.T) {
	h := newHarness(t)
	h.hold(t, "1000.00", map[string]string{"AAA": "10", "BBB": "3"})
	err := orders.Update(context.Background(), h.store, func(tx *sql.Tx) error {
		bk, err := holdings.ReadBook(context.Background(), tx)
		if err != nil {
			return err
		}
		if err := bk.Assign("paper-only", "AAA", q("4")); err != nil {
			return err
		}
		return bk.WriteMoves(context.Background(), tx)
	})
	if err != nil {
		t.Fatal(err)
	}
	storeDividend(t, h, "AAA", "2026-03-03", "0.3333") // begun: paid
	storeDividend(t, h, "AAA", "2026-03-04", "0.50")   // tomorrow: not yet
	storeDividend(t, h, "AAA", "2026-03-02", "0.40")   // before the holdings were recorded
	storeDividend(t, h, "CCC", "2026-03-03", "1.00")   // not held

	all, err := New(Config{Store: h.store, Clock: h.clock, Calendar: clock.NYSE(), Policy: money.WholeShares,
		DividendSource: "primary"})
	if err != nil {
		t.Fatal(err)
	}
	got, err := all.Dividends(context.Background(), before)
	if err != nil {
		t.Fatal(err)
	}
	want := broker.Dividend{ID: "paper:AAA:2026-03-03", Symbol: "AAA", Amount: money.MustParseMoney("3.33"), Shares: q("10"),
		RecordDate: session, PaidAt: session, State: broker.DividendPaid}
	if len(got) != 1 || got[0].ID != want.ID || !got[0].Amount.Equal(want.Amount) || !got[0].Shares.Equal(want.Shares) ||
		!got[0].PaidAt.Equal(want.PaidAt) || got[0].State != want.State {
		t.Fatalf("dividends %+v, want %+v", got, want)
	}
	if got, _ := all.Dividends(context.Background(), session); len(got) != 0 {
		t.Errorf("since the ex-date began: %+v, want none", got)
	}

	// A broker working the paper_only book alone owes it on its 4 shares.
	only, err := New(Config{Store: h.store, Clock: h.clock, Calendar: clock.NYSE(), Policy: money.WholeShares,
		DividendSource: "primary", Only: func(s string) bool { return s == "paper-only" }})
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := only.Dividends(context.Background(), before); len(got) != 1 || got[0].Amount.String() != "1.33" || got[0].Shares.String() != "4" {
		t.Errorf("paper_only dividends %+v, want 1.33 on 4 shares", got)
	}

	// Without a dividend source it pays none.
	if got, err := h.pb.Dividends(context.Background(), time.Time{}); err != nil || len(got) != 0 {
		t.Errorf("no source: %+v, %v", got, err)
	}
}
