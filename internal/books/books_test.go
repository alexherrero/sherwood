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
	"github.com/alexherrero/sherwood/internal/limits"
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

func file(capital ...string) *config.Strategy {
	f := &config.Strategy{}
	for i, c := range capital {
		f.Strategies = append(f.Strategies, config.StrategyDef{Name: []string{"steady", "swing", "late"}[i], Capital: usd(c)})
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
		{Strategy: "steady", Kind: KindCapital},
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

func TestNewStrategiesAreFundedInFullOrNotAtAll(t *testing.T) {
	s := open(t)
	ctx := context.Background()
	if got, err := FundNew(ctx, s, file("800.00", "600.00"), t0); err != nil || got != nil {
		t.Fatalf("with nothing recorded: %+v, %v; want nothing", got, err)
	}
	record(t, s, "1000.00")
	// steady takes its 800.00; swing's 600.00 is more than the 200.00 left,
	// so it gets nothing and says so.
	got, err := FundNew(ctx, s, file("800.00", "600.00"), t0)
	if err != nil {
		t.Fatal(err)
	}
	want := []Funded{{"steady", usd("800.00"), true, usd("1000.00")}, {"swing", usd("600.00"), false, usd("200.00")}}
	if fmt.Sprintf("%+v", got) != fmt.Sprintf("%+v", want) {
		t.Fatalf("funded %+v, want %+v", got, want)
	}
	b := current(t, s)
	if b.CashOf("steady").String() != "800.00" || !b.CashOf("swing").IsZero() || b.CashOf(holdings.Unassigned).String() != "200.00" {
		t.Errorf("cash: steady %s, swing %s, unassigned %s", b.CashOf("steady"), b.CashOf("swing"), b.CashOf(holdings.Unassigned))
	}
	// A later run: steady keeps what it has even with a new capital, swing
	// is still short, and late, added since, takes its 150.00.
	got, err = FundNew(ctx, s, file("900.00", "600.00", "150.00"), t0.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	want = []Funded{{"swing", usd("600.00"), false, usd("200.00")}, {"late", usd("150.00"), true, usd("200.00")}}
	if fmt.Sprintf("%+v", got) != fmt.Sprintf("%+v", want) {
		t.Errorf("second run funded %+v, want %+v", got, want)
	}
	// A deposit lands in the unassigned book: swing is funded at last.
	record(t, s, "1650.00")
	got, err = FundNew(ctx, s, file("900.00", "600.00", "150.00"), t0.Add(3*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Strategy != "swing" || !got[0].Moved {
		t.Errorf("after the deposit funded %+v, want swing", got)
	}
	wantHistory := []string{
		"books.steady.capital →800.00 nas",
		"books.late.capital →150.00 nas",
		"books.swing.capital →600.00 nas",
	}
	if got := history(t, s); !reflect.DeepEqual(got, wantHistory) {
		t.Errorf("history %q, want %q", got, wantHistory)
	}
}

// spend has strategy buy BBBB for amount at 10.00 a share, as a fill does.
func spend(t *testing.T, s *store.Store, strategy, amount string) {
	t.Helper()
	tx, err := s.Writer().Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	bk, err := holdings.ReadBook(context.Background(), tx)
	if err != nil {
		t.Fatal(err)
	}
	qty := money.MustParseQuantity(usd(amount).Decimal().Div(usd("10").Decimal()).String())
	bk.Buy(strategy, "BBBB", qty, money.MustParsePrice("10.00"), t0)
	if _, _, err := bk.Write(context.Background(), tx, holdings.SourceFills, t0.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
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

func TestFundMovesOnlyTheCapitalDifference(t *testing.T) {
	s := open(t)
	ctx := context.Background()
	record(t, s, "1000.00")
	if _, err := FundNew(ctx, s, file("300.00", "200.00"), t0); err != nil {
		t.Fatal(err)
	}
	// steady spends 250.00 on shares; what a book holds in shares does not
	// count, only the capital it was given.
	spend(t, s, "steady", "250.00")
	plan := func(f *config.Strategy) []Move {
		t.Helper()
		given, err := ReadGiven(ctx, s.Reader(), f)
		if err != nil {
			t.Fatal(err)
		}
		moves, err := Plan(current(t, s), f, given)
		if err != nil {
			t.Fatal(err)
		}
		return moves
	}
	if moves := plan(file("300.00", "200.00")); moves[0].Moved() || moves[1].Moved() || moves[0].Short.IsPositive() {
		t.Fatalf("unchanged capital plans %+v, want no moves", moves)
	}
	// steady's capital drops by 100.00, but it has only 50.00 of cash, which
	// goes back; swing's rises by 400.00, which the 550.00 spare covers;
	// late's 900.00 is more than the 150.00 left, so it takes nothing.
	f := file("200.00", "600.00", "900.00")
	moves := plan(f)
	want := []Move{
		{Strategy: "steady", Capital: usd("200.00"), Given: usd("300.00"), GivenAfter: usd("250.00"),
			Before: usd("50.00"), After: usd("0.00"), Short: usd("50.00")},
		{Strategy: "swing", Capital: usd("600.00"), Given: usd("200.00"), GivenAfter: usd("600.00"),
			Before: usd("200.00"), After: usd("600.00"), Short: usd("0.00")},
		{Strategy: "late", Capital: usd("900.00"), Given: usd("0.00"), GivenAfter: usd("0.00"),
			Before: usd("0.00"), After: usd("0.00"), Short: usd("900.00")},
	}
	if fmt.Sprintf("%+v", moves) != fmt.Sprintf("%+v", want) {
		t.Fatalf("plan\n%+v\nwant\n%+v", moves, want)
	}
	// A plan that no longer matches the books is refused.
	stale := append([]Move(nil), moves...)
	stale[1].After = usd("500.00")
	if err := Fund(ctx, s, f, stale, t0); !errors.Is(err, ErrChanged) {
		t.Errorf("stale plan: err = %v, want ErrChanged", err)
	}
	if err := Fund(ctx, s, f, moves, t0.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	b := current(t, s)
	if b.CashOf("steady").String() != "0.00" || b.CashOf("swing").String() != "600.00" || b.CashOf(holdings.Unassigned).String() != "150.00" {
		t.Errorf("steady %s, swing %s, unassigned %s", b.CashOf("steady"), b.CashOf("swing"), b.CashOf(holdings.Unassigned))
	}
	wantHistory := []string{
		"books.steady.capital →300.00 nas",
		"books.swing.capital →200.00 nas",
		"books.steady.capital 300.00→250.00 nas",
		"books.swing.capital 200.00→600.00 nas",
	}
	if got := history(t, s); !reflect.DeepEqual(got, wantHistory) {
		t.Errorf("history %q, want %q", got, wantHistory)
	}
	if _, err := Plan(holdings.Books{}, f, nil); !errors.Is(err, ErrNoCash) {
		t.Errorf("no cash reading: err = %v, want ErrNoCash", err)
	}
}

func TestCapitalGivenBeforeCapitalExistedIsRead(t *testing.T) {
	s := open(t)
	ctx := context.Background()
	tx, err := s.Writer().Begin()
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range [][3]string{
		{"books.steady.starting_cash", "", "800.00"},
		{"books.steady.cash", "120.00", "20.00"},
		{"books.swing.starting_cash", "", "0"},
	} {
		if err := limits.RecordChange(ctx, tx, t0, c[0], c[1], c[2], limits.NAS); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	given, err := ReadGiven(ctx, s.Reader(), file("1.00", "1.00", "1.00"))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]Given{"steady": {usd("700.00"), true}, "swing": {usd("0"), false}, "late": {}}
	if fmt.Sprint(given) != fmt.Sprint(want) {
		t.Errorf("given %v, want %v", given, want)
	}
}
