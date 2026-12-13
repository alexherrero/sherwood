package books

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/alexherrero/sherwood/internal/clock"
	"github.com/alexherrero/sherwood/internal/config"
	"github.com/alexherrero/sherwood/internal/holdings"
	"github.com/alexherrero/sherwood/internal/money"
	"github.com/alexherrero/sherwood/internal/store"
)

// Every symbol, strategy and amount here is made up.

var t0 = time.Date(2026, 11, 16, 21, 30, 0, 0, time.UTC)

func usd(s string) money.Money { return money.MustParseMoney(s) }

func open(t *testing.T) *store.Store {
	t.Helper()
	s, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "sherwood.db"), t0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func file(shares ...string) *config.Strategy {
	f := &config.Strategy{}
	for i, sh := range shares {
		f.Strategies = append(f.Strategies, config.StrategyDef{Name: []string{"steady", "swing", "late"}[i],
			PortfolioShare: config.MustDecimal(sh)})
	}
	return f
}

// record imports 10 AAAA at 9.00 and cash.
func record(t *testing.T, s *store.Store, cash string) {
	t.Helper()
	if _, _, err := holdings.Record(context.Background(), s, holdings.Snapshot{Source: holdings.SourceImport, AsOf: t0,
		Cash: usd(cash), Holdings: []holdings.Holding{{Symbol: "AAAA", Quantity: money.MustParseQuantity("10"),
			AverageCost: usd("9.00"), Opened: time.Date(2026, 3, 2, 0, 0, 0, 0, clock.Eastern)}}}); err != nil {
		t.Fatal(err)
	}
}

func current(t *testing.T, s *store.Store) holdings.Books {
	t.Helper()
	b, err := holdings.CurrentBooks(context.Background(), s.Reader())
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// history lists the settings history as "setting old→new source".
func history(t *testing.T, s *store.Store) []string {
	t.Helper()
	rows, err := s.Reader().Query(`SELECT setting, coalesce(old_value, ''), coalesce(new_value, ''), source
		FROM settings_changes WHERE setting LIKE 'books.%' ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var name, o, n, src string
		if err := rows.Scan(&name, &o, &n, &src); err != nil {
			t.Fatal(err)
		}
		out = append(out, name+" "+o+"→"+n+" "+src)
	}
	return out
}

func TestSettingsNamesRoundTrip(t *testing.T) {
	for _, s := range []Setting{
		{Strategy: "steady", Kind: KindStartingCash},
		{Strategy: "a.b", Kind: KindCash},
		{Strategy: "swing.shares", Kind: KindShares, Symbol: "BRK.B"},
	} {
		if got, ok := ParseSetting(s.Name()); !ok || got != s {
			t.Errorf("ParseSetting(%q) = %+v, %v; want %+v", s.Name(), got, ok, s)
		}
	}
	for _, name := range []string{"limits.max_daily_loss", "books.", "books..cash", "books.steady.other"} {
		if _, ok := ParseSetting(name); ok {
			t.Errorf("ParseSetting(%q) parsed", name)
		}
	}
}

func TestStartingCashIsSetOnceFromThePortfolioShare(t *testing.T) {
	s := open(t)
	ctx := context.Background()
	if got, err := StartingCash(ctx, s, file("0.40", "0.30"), usd("2000.00"), t0); err != nil || got != nil {
		t.Fatalf("with nothing recorded: %+v, %v; want nothing", got, err)
	}
	record(t, s, "1000.00")
	// The account is worth 2000.00: steady's 40% is 800.00 and swing's 30%
	// 600.00, but only 200.00 of unassigned cash is left for swing.
	got, err := StartingCash(ctx, s, file("0.40", "0.30"), usd("2000.00"), t0)
	if err != nil {
		t.Fatal(err)
	}
	want := []Funded{{"steady", usd("800.00"), usd("800.00")}, {"swing", usd("600.00"), usd("200.00")}}
	if fmt.Sprintf("%+v", got) != fmt.Sprintf("%+v", want) {
		t.Fatalf("funded %+v, want %+v", got, want)
	}
	b := current(t, s)
	if b.CashOf("steady").String() != "800.00" || b.CashOf("swing").String() != "200.00" || !b.CashOf(holdings.Unassigned).IsZero() {
		t.Errorf("cash: steady %s, swing %s, unassigned %s", b.CashOf("steady"), b.CashOf("swing"), b.CashOf(holdings.Unassigned))
	}
	// Once: a second run, or a changed share, changes nothing; a strategy
	// added later gets its own, as far as the unassigned cash goes.
	got, err = StartingCash(ctx, s, file("0.50", "0.30", "0.10"), usd("2000.00"), t0.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if want := []Funded{{"late", usd("200.00"), usd("0.00")}}; fmt.Sprintf("%+v", got) != fmt.Sprintf("%+v", want) {
		t.Errorf("second run funded %+v, want %+v", got, want)
	}
	wantHistory := []string{
		"books.steady.starting_cash →800.00 nas",
		"books.swing.starting_cash →200.00 nas",
		"books.late.starting_cash →" + money.Money{}.String() + " nas",
	}
	if got := history(t, s); !reflect.DeepEqual(got, wantHistory) {
		t.Errorf("history %q, want %q", got, wantHistory)
	}
}

func TestAssignMovesSharesAndRecordsIt(t *testing.T) {
	s := open(t)
	ctx := context.Background()
	record(t, s, "1000.00")
	f := file("0.40", "0.30")
	if _, err := Assign(ctx, s, f, "AAAA", "nobody", nil, t0); !errors.Is(err, ErrUnknownStrategy) {
		t.Errorf("unknown strategy: err = %v", err)
	}
	four := money.MustParseQuantity("4")
	a, err := Assign(ctx, s, f, "AAAA", "steady", &four, t0)
	if err != nil {
		t.Fatal(err)
	}
	if a.Shares.String() != "4" || a.After.String() != "4" || a.Cost.String() != "9.00" || a.Left.String() != "6" {
		t.Errorf("assigned %+v", a)
	}
	// With no SHARES, every unassigned share moves.
	if a, err = Assign(ctx, s, f, "AAAA", "steady", nil, t0.Add(time.Minute)); err != nil || a.After.String() != "10" {
		t.Fatalf("assign all: %+v, %v", a, err)
	}
	if _, err := Assign(ctx, s, f, "AAAA", "swing", &four, t0); !errors.Is(err, holdings.ErrNotUnassigned) {
		t.Errorf("assigning shares no longer unassigned: err = %v", err)
	}
	if h, _ := current(t, s).Find("steady", "AAAA"); h.Quantity.String() != "10" {
		t.Errorf("steady holds %s", h.Quantity)
	}
	want := []string{"books.steady.shares.AAAA →4 nas", "books.steady.shares.AAAA 4→10 nas"}
	if got := history(t, s); !reflect.DeepEqual(got, want) {
		t.Errorf("history %q, want %q", got, want)
	}
}

func TestRebalanceMovesCashToTheShares(t *testing.T) {
	s := open(t)
	ctx := context.Background()
	record(t, s, "1000.00")
	f := file("0.40", "0.30")
	ten := money.MustParseQuantity("10")
	if _, err := Assign(ctx, s, f, "AAAA", "steady", &ten, t0); err != nil {
		t.Fatal(err)
	}
	closes := map[string]money.Price{"AAAA": money.MustParsePrice("100.00")}
	// The account is 1000.00 of stock and 1000.00 of cash. steady's stock is
	// worth 1000.00 against an 800.00 target, and it has no cash to give;
	// swing takes its 600.00.
	moves, total, err := Plan(current(t, s), f, closes)
	if err != nil {
		t.Fatal(err)
	}
	want := []Move{
		{Strategy: "steady", Value: usd("1000.00"), Target: usd("800.00"), Before: usd("0.00"), After: usd("0.00"), Short: usd("200.00")},
		{Strategy: "swing", Value: usd("0.00"), Target: usd("600.00"), Before: usd("0.00"), After: usd("600.00"), Short: usd("0.00")},
	}
	if total.String() != "2000.00" || fmt.Sprintf("%+v", moves) != fmt.Sprintf("%+v", want) {
		t.Fatalf("plan %+v (total %s), want %+v", moves, total, want)
	}
	if _, _, err := Plan(current(t, s), f, nil); !errors.Is(err, ErrUnvalued) {
		t.Errorf("no closes: err = %v, want ErrUnvalued", err)
	}
	// A plan that no longer matches the books is refused.
	stale := append([]Move(nil), moves...)
	stale[1].After = usd("500.00")
	if err := Rebalance(ctx, s, f, closes, stale, t0); !errors.Is(err, ErrChanged) {
		t.Errorf("stale plan: err = %v, want ErrChanged", err)
	}
	if err := Rebalance(ctx, s, f, closes, moves, t0); err != nil {
		t.Fatal(err)
	}
	b := current(t, s)
	if b.CashOf("swing").String() != "600.00" || b.CashOf(holdings.Unassigned).String() != "400.00" {
		t.Errorf("swing %s, unassigned %s; want 600.00 and 400.00", b.CashOf("swing"), b.CashOf(holdings.Unassigned))
	}
	// The share drops: swing gives cash back.
	f2 := file("0.40", "0.10")
	moves, _, err = Plan(current(t, s), f2, closes)
	if err != nil {
		t.Fatal(err)
	}
	if err := Rebalance(ctx, s, f2, closes, moves, t0.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if got := current(t, s).CashOf("swing").String(); got != "200.00" {
		t.Errorf("swing's cash after the share drops = %s, want 200.00", got)
	}
	wantHistory := []string{
		"books.steady.shares.AAAA →10 nas",
		"books.swing.cash " + money.Money{}.String() + "→600.00 nas",
		"books.swing.cash 600.00→200.00 nas",
	}
	if got := history(t, s); !reflect.DeepEqual(got, wantHistory) {
		t.Errorf("history %q, want %q", got, wantHistory)
	}
}
