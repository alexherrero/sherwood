package main

import (
	"bytes"
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/alexherrero/sherwood/internal/clock"
	"github.com/alexherrero/sherwood/internal/holdings"
	"github.com/alexherrero/sherwood/internal/money"
	"github.com/alexherrero/sherwood/internal/store"
)

// Every symbol, strategy and amount here is made up. The example strategy
// file's strategies are example-trend (capital 1000.00) and
// example-pullback (capital 500.00).

func runBooks(f files, stdin string, args ...string) (string, error) {
	var stdout bytes.Buffer
	e := env{
		args:   append(args, "-settings", f.settings, "-strategy", f.strategy),
		getenv: func(string) string { return "" },
		stdin:  strings.NewReader(stdin),
		stdout: &stdout,
		stderr: &bytes.Buffer{},
		clock:  clock.NewFake(covered),
		// A helper that would fail the run if it were ever started.
		helperCommand: []string{"/nonexistent/helper"},
	}
	err := run(context.Background(), e)
	return stdout.String(), err
}

// importBooks records made-up holdings and cash, all unassigned.
func importBooks(t *testing.T, f files, cash string, held ...holdings.Holding) {
	t.Helper()
	ctx := context.Background()
	db, err := store.Open(ctx, f.database, covered.Add(-time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if _, _, err := holdings.Record(ctx, db, holdings.Snapshot{Source: holdings.SourceImport, AsOf: covered.Add(-time.Hour),
		Holdings: held, Cash: money.MustParseMoney(cash)}); err != nil {
		t.Fatal(err)
	}
}

func readBooks(t *testing.T, f files) (holdings.Books, []string) {
	t.Helper()
	ctx := context.Background()
	db, err := store.Open(ctx, f.database, covered)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	b, err := holdings.CurrentBooks(ctx, db.Reader())
	if err != nil {
		t.Fatal(err)
	}
	rows, err := db.Reader().Query(`SELECT setting || ' ' || coalesce(old_value, '') || '→' || new_value || ' ' || source
		FROM settings_changes WHERE setting LIKE 'books.%' ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var hist []string
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			t.Fatal(err)
		}
		hist = append(hist, line)
	}
	return b, hist
}

func TestAssignHoldingMovesSharesToAStrategy(t *testing.T) {
	f := writeExamples(t, nil, nil)
	importBooks(t, f, "500.00", holdings.Holding{Symbol: "AAA", Quantity: money.MustParseQuantity("10"),
		AverageCost: money.MustParseMoney("12.50"), Opened: time.Date(2026, 3, 2, 0, 0, 0, 0, clock.Eastern)})

	out, err := runBooks(f, "", assignCommand, "aaa", "example-trend", "6")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Moved 6 shares of AAA from the unassigned book to example-trend.",
		"example-trend now holds 6 shares of AAA at an average cost of 12.50; 4 shares are still unassigned.",
		"No order was sent"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	b, hist := readBooks(t, f)
	if h, _ := b.Find("example-trend", "AAA"); h.Quantity.String() != "6" {
		t.Errorf("example-trend holds %s AAA, want 6", h.Quantity)
	}
	if strings.Join(hist, "|") != "books.example-trend.shares.AAA →6 nas" {
		t.Errorf("history %q", hist)
	}

	// Refusals change nothing.
	for name, args := range map[string][]string{
		"a strategy not in the file": {assignCommand, "AAA", "made-up-other"},
		"more than is unassigned":    {assignCommand, "AAA", "example-pullback", "5"},
		"no strategy":                {assignCommand, "AAA"},
		"zero shares":                {assignCommand, "AAA", "example-pullback", "0"},
	} {
		if _, err := runBooks(f, "", args...); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
	if _, hist := readBooks(t, f); len(hist) != 1 {
		t.Errorf("a refusal was recorded: %q", hist)
	}
}

func TestFundBooksAsksBeforeMovingCapital(t *testing.T) {
	f := writeExamples(t, nil, nil)
	importBooks(t, f, "1200.00")

	out, err := runBooks(f, "no\n", fundCommand)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"The unassigned book has 1200.00 of cash.",
		"example-trend: capital 1000.00, given 0.00 so far. Takes 1000.00 from the unassigned book (cash 0.00 to 1000.00).",
		"example-pullback: capital 500.00, given 0.00 so far. Needs 500.00 more, but the unassigned cash is short, so nothing moves.",
		"Type yes to make these moves:", "Nothing was moved."} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	if b, hist := readBooks(t, f); !b.CashOf("example-trend").IsZero() || len(hist) != 0 {
		t.Fatalf("an unconfirmed fund-books moved cash: %s, %q", b.CashOf("example-trend"), hist)
	}

	out, err = runBooks(f, "yes\n", fundCommand)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "Moved. Recorded in the settings history.") {
		t.Errorf("output:\n%s", out)
	}
	b, hist := readBooks(t, f)
	if b.CashOf("example-trend").String() != "1000.00" || !b.CashOf("example-pullback").IsZero() ||
		b.CashOf(holdings.Unassigned).String() != "200.00" {
		t.Errorf("cash: trend %s, pullback %s, unassigned %s", b.CashOf("example-trend"), b.CashOf("example-pullback"),
			b.CashOf(holdings.Unassigned))
	}
	if strings.Join(hist, "|") != "books.example-trend.capital →1000.00 nas" {
		t.Errorf("history %q", hist)
	}

	// example-trend's capital is lowered to 600.00: it gives 400.00 back,
	// which lets example-pullback take its whole 500.00.
	lowered := strings.Replace(readRepoFile(t, "strategy.example.yaml"), `capital: "1000.00"`, `capital: "600.00"`, 1)
	if err := os.WriteFile(f.strategy, []byte(lowered), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err = runBooks(f, "yes\n", fundCommand)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"example-trend: capital 600.00, given 1000.00 so far. Gives 400.00 back to the unassigned book (cash 1000.00 to 600.00).",
		"example-pullback: capital 500.00, given 0.00 so far. Takes 500.00 from the unassigned book (cash 0.00 to 500.00)."} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	b, hist = readBooks(t, f)
	if b.CashOf("example-trend").String() != "600.00" || b.CashOf("example-pullback").String() != "500.00" ||
		b.CashOf(holdings.Unassigned).String() != "100.00" {
		t.Errorf("cash: trend %s, pullback %s, unassigned %s", b.CashOf("example-trend"), b.CashOf("example-pullback"),
			b.CashOf(holdings.Unassigned))
	}
	if got := strings.Join(hist, "|"); got != "books.example-trend.capital →1000.00 nas|books.example-trend.capital 1000.00→600.00 nas|"+
		"books.example-pullback.capital →500.00 nas" {
		t.Errorf("history %q", got)
	}

	// Each book has its capital now: nothing to move, and nothing is asked.
	if out, err = runBooks(f, "", fundCommand); err != nil || !strings.Contains(out, "Nothing to move.") ||
		strings.Contains(out, "Type yes") {
		t.Errorf("third run: %v\n%s", err, out)
	}
}

func TestRebalanceBooksIsRetired(t *testing.T) {
	f := writeExamples(t, nil, nil)
	importBooks(t, f, "1200.00")
	_, err := runBooks(f, "yes\n", retiredRebalanceCommand)
	if err == nil || !strings.Contains(err.Error(), fundCommand) {
		t.Fatalf("rebalance-books = %v, want a refusal naming %s", err, fundCommand)
	}
	if _, hist := readBooks(t, f); len(hist) != 0 {
		t.Errorf("rebalance-books moved cash: %q", hist)
	}
}
