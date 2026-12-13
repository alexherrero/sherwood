package holdings

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"testing"

	"github.com/alexherrero/sherwood/internal/money"
)

// Every symbol, strategy and amount here is made up.

func qty(s string) money.Quantity { return money.MustParseQuantity(s) }
func px(s string) money.Price     { return money.MustParsePrice(s) }
func usd(s string) money.Money    { return money.MustParseMoney(s) }

func TestTwoStrategiesBuyingOneStockKeepTheirOwnBooks(t *testing.T) {
	s := openStore(t)
	ctx := context.Background()
	if err := inTx(t, s, func(tx *sql.Tx) error {
		bk, err := ReadBook(ctx, tx)
		if err != nil {
			return err
		}
		bk.cash["steady"], bk.cash["swing"] = usd("1000.00"), usd("500.00")
		bk.Buy("steady", "AAAA", qty("10"), px("10.00"), day(2026, 11, 2))
		bk.Buy("swing", "AAAA", qty("5"), px("13.00"), day(2026, 11, 9))
		bk.Buy("steady", "AAAA", qty("10"), px("12.00"), day(2026, 11, 10))
		_, _, err = bk.Write(ctx, tx, SourceFills, t0)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	b, err := CurrentBooks(ctx, s.Reader())
	if err != nil {
		t.Fatal(err)
	}
	steady, _ := b.Find("steady", "AAAA")
	swing, _ := b.Find("swing", "AAAA")
	if steady.Quantity.String() != "20" || steady.AverageCost.String() != "11.00" || !steady.Opened.Equal(day(2026, 11, 2)) {
		t.Errorf("steady's AAAA = %s at %s from %v, want 20 at 11.00 from 2 Nov", steady.Quantity, steady.AverageCost, steady.Opened)
	}
	if swing.Quantity.String() != "5" || swing.AverageCost.String() != "13.00" {
		t.Errorf("swing's AAAA = %s at %s, want 5 at 13.00", swing.Quantity, swing.AverageCost)
	}
	// The account holds their sum: 25 shares costing 220 + 65 = 285.
	all, ok := b.Set.Find("AAAA")
	if !ok || all.Quantity.String() != "25" || all.AverageCost.String() != "11.40" || !all.Opened.Equal(day(2026, 11, 2)) {
		t.Errorf("account AAAA = %s at %s from %v, want 25 at 11.40 from 2 Nov", all.Quantity, all.AverageCost, all.Opened)
	}
	if got := b.CashOf("steady").String(); got != "780.00" {
		t.Errorf("steady's cash = %s, want 780.00", got)
	}
	if got := b.CashOf("swing").String(); got != "435.00" {
		t.Errorf("swing's cash = %s, want 435.00", got)
	}
	if got := b.Cash.Amount.String(); got != "1215.00" {
		t.Errorf("account cash = %s, want 1215.00", got)
	}
	if got := b.Owners("AAAA"); !slices.Equal(got, []string{"steady", "swing"}) {
		t.Errorf("owners = %v", got)
	}
}

func TestASellTakesTheStrategysSharesThenUnassigned(t *testing.T) {
	bk := &Book{held: map[string]map[string]Holding{}, cash: map[string]money.Money{}}
	bk.put(Unassigned, holding("AAAA", "4", "9.00", day(2026, 3, 2)))
	bk.put("steady", holding("AAAA", "6", "10.00", day(2026, 11, 2)))
	bk.put("swing", holding("AAAA", "3", "11.00", day(2026, 11, 3)))
	// A trim of steady's own shares leaves swing and unassigned alone.
	if err := bk.Sell("steady", "AAAA", qty("2"), px("12.00")); err != nil {
		t.Fatal(err)
	}
	b := bk.Books()
	if h, _ := b.Find("steady", "AAAA"); h.Quantity.String() != "4" {
		t.Errorf("steady holds %s, want 4", h.Quantity)
	}
	if h, _ := b.Find("swing", "AAAA"); h.Quantity.String() != "3" {
		t.Errorf("swing holds %s, want 3", h.Quantity)
	}
	if got := b.CashOf("steady").String(); got != "24.00" {
		t.Errorf("steady's cash = %s, want 24.00", got)
	}
	// A stop placed before the books existed sells every share under one
	// name: steady's 4 and then the 4 unassigned, never swing's.
	if err := bk.Sell("steady", "AAAA", qty("8"), px("8.00")); err != nil {
		t.Fatal(err)
	}
	b = bk.Books()
	if _, held := b.Find("steady", "AAAA"); held {
		t.Error("steady still holds AAAA")
	}
	if _, held := b.Find(Unassigned, "AAAA"); held {
		t.Error("unassigned still holds AAAA")
	}
	if h, _ := b.Find("swing", "AAAA"); h.Quantity.String() != "3" {
		t.Errorf("swing holds %s, want 3", h.Quantity)
	}
	if got, want := b.CashOf("steady").String(), "56.00"; got != want {
		t.Errorf("steady's cash = %s, want %s", got, want)
	}
	if got := b.CashOf(Unassigned).String(); got != "32.00" {
		t.Errorf("unassigned cash = %s, want 32.00", got)
	}
	// More than the strategy and unassigned hold together is refused, and
	// changes nothing.
	if err := bk.Sell("steady", "AAAA", qty("1"), px("8.00")); !errors.Is(err, ErrNotHeld) {
		t.Errorf("sell of nothing: err = %v, want ErrNotHeld", err)
	}
	if err := bk.Sell("swing", "AAAA", qty("4"), px("8.00")); !errors.Is(err, ErrOversold) {
		t.Errorf("oversell: err = %v, want ErrOversold", err)
	}
	if h, _ := bk.Books().Find("swing", "AAAA"); h.Quantity.String() != "3" {
		t.Errorf("a refused sell changed swing to %s", h.Quantity)
	}
}

func TestAnImportCarriesTheBooksOver(t *testing.T) {
	s := openStore(t)
	ctx := context.Background()
	if _, _, err := Record(ctx, s, Snapshot{Source: SourceImport, AsOf: t0, Cash: usd("100.00"),
		Holdings: []Holding{holding("AAAA", "10", "9.00", day(2026, 3, 2))}}); err != nil {
		t.Fatal(err)
	}
	b, err := CurrentBooks(ctx, s.Reader())
	if err != nil {
		t.Fatal(err)
	}
	if h, _ := b.Find(Unassigned, "AAAA"); h.Quantity.String() != "10" || b.CashOf(Unassigned).String() != "100.00" {
		t.Fatalf("a first import is not wholly unassigned: %s shares, %s cash", h.Quantity, b.CashOf(Unassigned))
	}
	// Give steady 6 shares and 40 of the cash, then import again.
	if err := inTx(t, s, func(tx *sql.Tx) error {
		bk, err := ReadBook(ctx, tx)
		if err != nil {
			return err
		}
		bk.held[Unassigned]["AAAA"] = holding("AAAA", "4", "9.00", day(2026, 3, 2))
		bk.put("steady", holding("AAAA", "6", "9.00", day(2026, 3, 2)))
		bk.cash[Unassigned], bk.cash["steady"] = usd("60.00"), usd("40.00")
		return bk.WriteMoves(ctx, tx)
	}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := Record(ctx, s, Snapshot{Source: SourceImport, AsOf: t1, Cash: usd("150.00"),
		Holdings: []Holding{holding("AAAA", "12", "9.50", day(2026, 3, 2)), holding("BBBB", "1", "20.00", day(2026, 5, 1))}}); err != nil {
		t.Fatal(err)
	}
	b, err = CurrentBooks(ctx, s.Reader())
	if err != nil {
		t.Fatal(err)
	}
	if h, _ := b.Find("steady", "AAAA"); h.Quantity.String() != "6" || b.CashOf("steady").String() != "40.00" {
		t.Errorf("steady after the import: %s shares, %s cash, want 6 and 40.00", h.Quantity, b.CashOf("steady"))
	}
	if h, _ := b.Find(Unassigned, "AAAA"); h.Quantity.String() != "6" || h.AverageCost.String() != "9.50" {
		t.Errorf("unassigned AAAA = %s at %s, want 6 at the reading's 9.50", h.Quantity, h.AverageCost)
	}
	if _, ok := b.Find(Unassigned, "BBBB"); !ok || b.CashOf(Unassigned).String() != "110.00" {
		t.Errorf("unassigned BBBB held %v, cash %s, want held and 110.00", ok, b.CashOf(Unassigned))
	}
	// The account set is the reading exactly.
	if h, _ := b.Set.Find("AAAA"); h.AverageCost.String() != "9.50" {
		t.Errorf("account AAAA cost = %s, want the reading's 9.50", h.AverageCost)
	}
	// A reading with fewer shares than steady owns is refused and writes
	// nothing.
	_, _, err = Record(ctx, s, Snapshot{Source: SourceImport, AsOf: t1, Cash: usd("150.00"),
		Holdings: []Holding{holding("AAAA", "5", "9.50", day(2026, 3, 2))}})
	if !errors.Is(err, ErrBooksExceed) {
		t.Fatalf("short reading: err = %v, want ErrBooksExceed", err)
	}
	if after, _ := CurrentBooks(ctx, s.Reader()); after.Set.ID != b.Set.ID {
		t.Error("a refused import wrote a snapshot")
	}
	_, _, err = Record(ctx, s, Snapshot{Source: SourceImport, AsOf: t1, Cash: usd("30.00"),
		Holdings: []Holding{holding("AAAA", "12", "9.50", day(2026, 3, 2))}})
	if !errors.Is(err, ErrBooksExceed) {
		t.Errorf("short cash: err = %v, want ErrBooksExceed", err)
	}
}

func TestASnapshotWithoutBooksReadsAsUnassigned(t *testing.T) {
	s := openStore(t)
	ctx := context.Background()
	if err := inTx(t, s, func(tx *sql.Tx) error {
		if _, err := Replace(ctx, tx, SourceImport, t0, []Holding{holding("AAAA", "3", "9.00", day(2026, 3, 2))}); err != nil {
			return err
		}
		_, err := RecordCash(ctx, tx, SourceImport, t0, usd("7.00"))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	b, err := CurrentBooks(ctx, s.Reader())
	if err != nil {
		t.Fatal(err)
	}
	if h, _ := b.Find(Unassigned, "AAAA"); h.Quantity.String() != "3" || b.CashOf(Unassigned).String() != "7.00" {
		t.Errorf("unassigned = %s shares and %s cash, want 3 and 7.00", h.Quantity, b.CashOf(Unassigned))
	}
	if got := b.Names(); !slices.Equal(got, []string{Unassigned}) {
		t.Errorf("names = %v", got)
	}
}

func TestBooksThatDoNotAddUpAreCorrupt(t *testing.T) {
	s := openStore(t)
	ctx := context.Background()
	if err := inTx(t, s, func(tx *sql.Tx) error {
		set, err := Replace(ctx, tx, SourceFills, t0, []Holding{holding("AAAA", "3", "9.00", day(2026, 3, 2))})
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO book_holdings VALUES (?, 0, 'steady', 'AAAA', '2', '9.00', '2026-03-02')`, set.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := CurrentBooks(ctx, s.Reader()); !errors.Is(err, ErrCorrupt) {
		t.Errorf("err = %v, want ErrCorrupt", err)
	}
}

func TestMovesBetweenBooksWriteARevisionNotASnapshot(t *testing.T) {
	s := openStore(t)
	ctx := context.Background()
	if err := inTx(t, s, func(tx *sql.Tx) error {
		bk, err := ReadBook(ctx, tx)
		if err != nil {
			return err
		}
		return bk.WriteMoves(ctx, tx)
	}); !errors.Is(err, ErrNone) {
		t.Errorf("moves with nothing recorded: err = %v, want ErrNone", err)
	}
	set, cash, err := Record(ctx, s, Snapshot{Source: SourceImport, AsOf: t0, Cash: usd("100.00"),
		Holdings: []Holding{holding("AAAA", "10", "9.00", day(2026, 3, 2))}})
	if err != nil {
		t.Fatal(err)
	}
	if err := inTx(t, s, func(tx *sql.Tx) error {
		bk, err := ReadBook(ctx, tx)
		if err != nil {
			return err
		}
		if err := bk.Assign("steady", "AAAA", qty("4")); err != nil {
			return err
		}
		if err := bk.MoveCash(Unassigned, "steady", usd("30.00")); err != nil {
			return err
		}
		return bk.WriteMoves(ctx, tx)
	}); err != nil {
		t.Fatal(err)
	}
	b, err := CurrentBooks(ctx, s.Reader())
	if err != nil {
		t.Fatal(err)
	}
	if b.Set.ID != set.ID || b.Cash.ID != cash.ID {
		t.Errorf("moves wrote snapshot %d and cash %d, want the same %d and %d", b.Set.ID, b.Cash.ID, set.ID, cash.ID)
	}
	if h, _ := b.Find("steady", "AAAA"); h.Quantity.String() != "4" || b.CashOf("steady").String() != "30.00" {
		t.Errorf("steady = %s shares and %s cash, want 4 and 30.00", h.Quantity, b.CashOf("steady"))
	}
	if h, _ := b.Find(Unassigned, "AAAA"); h.Quantity.String() != "6" || b.CashOf(Unassigned).String() != "70.00" {
		t.Errorf("unassigned = %s shares and %s cash, want 6 and 70.00", h.Quantity, b.CashOf(Unassigned))
	}
	// A move may not change the account's totals, and writes nothing then.
	for name, change := range map[string]func(bk *Book){
		"a buy":  func(bk *Book) { bk.Buy("steady", "AAAA", qty("1"), px("9.00"), day(2026, 11, 2)) },
		"cash":   func(bk *Book) { bk.cash["steady"] = usd("31.00") },
		"shares": func(bk *Book) { bk.put("steady", holding("AAAA", "5", "9.00", day(2026, 3, 2))) },
	} {
		err := inTx(t, s, func(tx *sql.Tx) error {
			bk, err := ReadBook(ctx, tx)
			if err != nil {
				return err
			}
			change(bk)
			return bk.WriteMoves(ctx, tx)
		})
		if !errors.Is(err, ErrMoveChangesTotals) {
			t.Errorf("%s: err = %v, want ErrMoveChangesTotals", name, err)
		}
	}
	if after, _ := CurrentBooks(ctx, s.Reader()); after.CashOf("steady").String() != "30.00" {
		t.Errorf("a refused move changed steady's cash to %s", after.CashOf("steady"))
	}
}

// A sell's cost is that of the shares it takes: the strategy's own first,
// then the unassigned book's, each at its own average cost.
func TestASellsCostBlendsTheSharesItTakes(t *testing.T) {
	bk := &Book{held: map[string]map[string]Holding{}, cash: map[string]money.Money{}}
	bk.put("steady", holding("AAAA", "3", "10.00", day(2026, 11, 2)))
	bk.put(Unassigned, holding("AAAA", "7", "20.00", day(2026, 3, 2)))
	b := bk.Books()
	for _, c := range []struct {
		strategy, qty, want string
		ok                  bool
	}{
		{"steady", "2", "10.00", true},
		{"steady", "3", "10.00", true},
		{"steady", "10", "17.00", true}, // (3 × 10.00 + 7 × 20.00) / 10
		{"swing", "4", "20.00", true},   // none of its own: all unassigned
		{Unassigned, "7", "20.00", true},
		{Unassigned, "8", "", false}, // the unassigned book does not borrow
		{"steady", "11", "", false},
		{"steady", "0", "", false},
	} {
		got, ok := b.SellCost(c.strategy, "AAAA", money.MustParseQuantity(c.qty))
		if ok != c.ok || (ok && !got.Equal(money.MustParseMoney(c.want))) {
			t.Errorf("SellCost(%s, %s) = %s, %v; want %s, %v", c.strategy, c.qty, got, ok, c.want, c.ok)
		}
	}
}
