package dividends

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/alexherrero/sherwood/internal/clock"
	"github.com/alexherrero/sherwood/internal/holdings"
	"github.com/alexherrero/sherwood/internal/money"
	"github.com/alexherrero/sherwood/internal/store"
)

// Every symbol, strategy and amount here is made up.

var t0 = time.Date(2026, 11, 16, 21, 30, 0, 0, time.UTC)

func usd(s string) money.Money    { return money.MustParseMoney(s) }
func qty(s string) money.Quantity { return money.MustParseQuantity(s) }
func day(y, m, d int) time.Time   { return time.Date(y, time.Month(m), d, 0, 0, 0, 0, time.UTC) }
func eastern(y, m, d, h int) time.Time {
	return time.Date(y, time.Month(m), d, h, 0, 0, 0, clock.Eastern)
}

func open(t *testing.T) *store.Store {
	t.Helper()
	s, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "sherwood.db"), t0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

// setup imports 10 AAAA and 100.00 at t0, all unassigned, then gives
// steady 6 shares and swing 3, leaving 1 unassigned.
func setup(t *testing.T, s *store.Store) {
	t.Helper()
	ctx := context.Background()
	if _, _, err := holdings.Record(ctx, s, holdings.Snapshot{Source: holdings.SourceImport, AsOf: t0, Cash: usd("100.00"),
		Holdings: []holdings.Holding{{Symbol: "AAAA", Quantity: qty("10"), AverageCost: usd("9.00"),
			Opened: time.Date(2026, 3, 2, 0, 0, 0, 0, clock.Eastern)}}}); err != nil {
		t.Fatal(err)
	}
	inTx(t, s, func(tx *sql.Tx) error {
		bk, err := holdings.ReadBook(ctx, tx)
		if err != nil {
			return err
		}
		if err := bk.Assign("steady", "AAAA", qty("6")); err != nil {
			return err
		}
		if err := bk.Assign("swing", "AAAA", qty("3")); err != nil {
			return err
		}
		return bk.WriteMoves(ctx, tx)
	})
}

func inTx(t *testing.T, s *store.Store, f func(*sql.Tx) error) {
	t.Helper()
	tx, err := s.Writer().BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := f(tx); err != nil {
		_ = tx.Rollback()
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
}

func record(t *testing.T, s *store.Store, p Payment, at time.Time) Recorded {
	t.Helper()
	var r Recorded
	inTx(t, s, func(tx *sql.Tx) error {
		var err error
		r, err = Record(context.Background(), tx, p, at)
		return err
	})
	return r
}

func cashOf(t *testing.T, s *store.Store) map[string]string {
	t.Helper()
	b, err := holdings.CurrentBooks(context.Background(), s.Reader())
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{"total": b.Cash.Amount.String(), "source": string(b.Cash.Source)}
	for _, n := range b.Names() {
		out[n] = b.CashOf(n).String()
	}
	return out
}

func pay(id, amount, shares string) Payment {
	return Payment{BrokerID: id, Symbol: "AAAA", Amount: usd(amount), Shares: qty(shares),
		RecordDate: day(2026, 11, 20), PaidAt: eastern(2026, 12, 1, 6)}
}

// TestRecordSplitsByTheBooksShares checks a payment on 10 shares held 6, 3
// and 1 is split 6:3:1, with the cents left over going to the largest
// holders first, as a dividend snapshot with the holdings unchanged.
func TestRecordSplitsByTheBooksShares(t *testing.T) {
	s := open(t)
	setup(t, s)
	r := record(t, s, pay("b-1", "2.51", "10"), eastern(2026, 12, 1, 9))
	// 251 cents: 150.6 → 150, 75.3 → 75, 25.1 → 25, 1 cent over, to steady.
	want := []Part{
		{Strategy: "steady", Shares: qty("6"), Amount: usd("1.51")},
		{Strategy: "swing", Shares: qty("3"), Amount: usd("0.75")},
		{Strategy: holdings.Unassigned, Shares: qty("1"), Amount: usd("0.25")},
	}
	if !r.Done || r.UnassignedBecause != "" || !reflect.DeepEqual(r.Parts, want) {
		t.Errorf("recorded %+v, want parts %+v", r, want)
	}
	got := cashOf(t, s)
	for k, v := range map[string]string{"total": "102.51", "source": "dividend", "steady": "1.51", "swing": "0.75", holdings.Unassigned: "100.25"} {
		if got[k] != v {
			t.Errorf("%s = %q, want %q (all %v)", k, got[k], v, got)
		}
	}
	set, err := holdings.Current(context.Background(), s.Reader())
	if err != nil {
		t.Fatal(err)
	}
	if set.Source != holdings.SourceDividend || len(set.Holdings) != 1 || set.Holdings[0].Quantity.String() != "10" {
		t.Errorf("holdings after the payment %+v, want 10 AAAA unchanged under source dividend", set)
	}
	var rows string
	if err := s.Reader().QueryRow(`SELECT group_concat(strategy || ':' || shares || ':' || amount, ' ') FROM
		(SELECT * FROM dividend_shares ORDER BY strategy)`).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if rows != "steady:6:1.51 swing:3:0.75 unassigned:1:0.25" {
		t.Errorf("dividend_shares %q", rows)
	}

	// Recording the same payment again writes nothing.
	if again := record(t, s, pay("b-1", "2.51", "10"), eastern(2026, 12, 1, 10)); again.Done {
		t.Errorf("a repeat was recorded: %+v", again)
	}
	if got := cashOf(t, s)["total"]; got != "102.51" {
		t.Errorf("total after a repeat %s, want 102.51", got)
	}
}

// TestRecordGivesUnmatchedSharesToUnassigned checks a payment whose shares
// the books cannot show goes wholly to the unassigned book, with the reason.
func TestRecordGivesUnmatchedSharesToUnassigned(t *testing.T) {
	s := open(t)
	setup(t, s)
	r := record(t, s, pay("b-2", "3.00", "12"), eastern(2026, 12, 1, 9))
	if len(r.Parts) != 1 || r.Parts[0].Strategy != holdings.Unassigned || r.Parts[0].Amount.String() != "3.00" ||
		r.UnassignedBecause != "the books held 10 shares of AAAA as its record date, 2026-11-20, began, and it was paid on 12" {
		t.Errorf("recorded %+v", r)
	}
	if got := cashOf(t, s); got[holdings.Unassigned] != "103.00" || got["steady"] != "0.00" {
		t.Errorf("cash %v, want all 3.00 in unassigned", got)
	}
	// A record date before anything was recorded.
	early := pay("b-3", "1.00", "10")
	early.RecordDate = day(2026, 11, 1)
	if r := record(t, s, early, eastern(2026, 12, 1, 10)); !strings.HasPrefix(r.UnassignedBecause, "no holdings were recorded before its record date") {
		t.Errorf("early record date: %+v", r)
	}
	// A symbol no book held.
	other := pay("b-4", "1.00", "5")
	other.Symbol = "BBBB"
	if r := record(t, s, other, eastern(2026, 12, 1, 11)); r.Parts[0].Strategy != holdings.Unassigned ||
		!strings.Contains(r.UnassignedBecause, "held 0 shares of BBBB") {
		t.Errorf("unheld symbol: %+v", r)
	}
}

// TestRecordReadsTheBooksAsTheRecordDateBegan checks shares that moved
// between books after the record date began do not change who is paid.
func TestRecordReadsTheBooksAsTheRecordDateBegan(t *testing.T) {
	s := open(t)
	setup(t, s)
	ctx := context.Background()
	// The record date is 2026-11-17; on it, at 10:00 ET, steady's 6 shares
	// go to swing.
	inTx(t, s, func(tx *sql.Tx) error {
		bk, err := holdings.ReadBook(ctx, tx)
		if err != nil {
			return err
		}
		if err := bk.Sell("steady", "AAAA", qty("6"), money.MustParsePrice("10.00")); err != nil {
			return err
		}
		bk.Buy("swing", "AAAA", qty("6"), money.MustParsePrice("10.00"), eastern(2026, 11, 17, 10))
		_, _, err = bk.Write(ctx, tx, holdings.SourceFills, eastern(2026, 11, 17, 10))
		return err
	})
	p := pay("b-5", "1.00", "10")
	p.RecordDate = day(2026, 11, 17)
	r := record(t, s, p, eastern(2026, 12, 1, 9))
	if len(r.Parts) != 3 || r.Parts[0].Strategy != "steady" || r.Parts[0].Amount.String() != "0.60" {
		t.Errorf("parts %+v, want steady paid 0.60 on the 6 shares it held as the day began", r.Parts)
	}
}

func TestRecordRefusesBadPayments(t *testing.T) {
	s := open(t)
	setup(t, s)
	for name, p := range map[string]Payment{
		"no id":      pay("", "1.00", "10"),
		"zero":       pay("b", "0.00", "10"),
		"part cent":  pay("b", "1.005", "10"),
		"bad symbol": func() Payment { p := pay("b", "1.00", "10"); p.Symbol = "a b"; return p }(),
		"no date":    func() Payment { p := pay("b", "1.00", "10"); p.RecordDate = time.Time{}; return p }(),
	} {
		tx, err := s.Writer().BeginTx(context.Background(), nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := Record(context.Background(), tx, p, eastern(2026, 12, 1, 9)); !errors.Is(err, ErrPayment) {
			t.Errorf("%s: err = %v, want ErrPayment", name, err)
		}
		_ = tx.Rollback()
	}
	// A recording time before the newest snapshot is refused by the store.
	tx, err := s.Writer().BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := Record(context.Background(), tx, pay("b-6", "1.00", "10"), t0.Add(-time.Hour)); err == nil {
		t.Error("a payment recorded before the newest snapshot was accepted")
	}
}
