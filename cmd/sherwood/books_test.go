package main

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"

	"github.com/alexherrero/sherwood/internal/clock"
	"github.com/alexherrero/sherwood/internal/holdings"
	"github.com/alexherrero/sherwood/internal/money"
	"github.com/alexherrero/sherwood/internal/store"
)

// Every symbol, strategy and amount here is made up. The example strategy
// file's strategies are example-trend (portfolio_share 0.40) and
// example-pullback (0.30).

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

func TestRebalanceBooksAsksBeforeMovingCash(t *testing.T) {
	f := writeExamples(t, nil, nil)
	importBooks(t, f, "1000.00")

	out, err := runBooks(f, "no\n", rebalanceCommand)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"The account is worth 1000.00",
		"example-trend: worth 0.00, target 400.00. Takes 400.00 from the unassigned book",
		"example-pullback: worth 0.00, target 300.00. Takes 300.00 from the unassigned book",
		"Type yes to make these moves:", "Nothing was moved."} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	if b, hist := readBooks(t, f); !b.CashOf("example-trend").IsZero() || len(hist) != 0 {
		t.Fatalf("an unconfirmed rebalance moved cash: %s, %q", b.CashOf("example-trend"), hist)
	}

	out, err = runBooks(f, "yes\n", rebalanceCommand)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "Moved. Recorded in the settings history.") {
		t.Errorf("output:\n%s", out)
	}
	b, hist := readBooks(t, f)
	if b.CashOf("example-trend").String() != "400.00" || b.CashOf("example-pullback").String() != "300.00" ||
		b.CashOf(holdings.Unassigned).String() != "300.00" {
		t.Errorf("cash: trend %s, pullback %s, unassigned %s", b.CashOf("example-trend"), b.CashOf("example-pullback"),
			b.CashOf(holdings.Unassigned))
	}
	if len(hist) != 2 || !strings.HasPrefix(hist[0], "books.example-trend.cash ") || !strings.HasSuffix(hist[0], "→400.00 nas") ||
		!strings.HasSuffix(hist[1], "→300.00 nas") {
		t.Errorf("history %q", hist)
	}

	// Balanced now: nothing to move, and nothing is asked.
	if out, err = runBooks(f, "", rebalanceCommand); err != nil || !strings.Contains(out, "Nothing to move.") ||
		strings.Contains(out, "Type yes") {
		t.Errorf("second run: %v\n%s", err, out)
	}
}
