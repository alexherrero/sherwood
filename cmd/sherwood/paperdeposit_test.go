package main

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"

	"github.com/alexherrero/sherwood/internal/clock"
	"github.com/alexherrero/sherwood/internal/config"
	"github.com/alexherrero/sherwood/internal/holdings"
	"github.com/alexherrero/sherwood/internal/limits"
	"github.com/alexherrero/sherwood/internal/money"
	"github.com/alexherrero/sherwood/internal/store"
)

// Every amount here is made up.

func runDeposit(f files, at time.Time, stdin string, args ...string) (string, error) {
	var stdout bytes.Buffer
	e := env{
		args:   append(append([]string{paperDepositCommand}, args...), "-settings", f.settings),
		getenv: func(string) string { return "" },
		stdin:  strings.NewReader(stdin),
		stdout: &stdout,
		stderr: &bytes.Buffer{},
		clock:  clock.NewFake(at),
		// A helper that would fail the run if it were ever started.
		helperCommand: []string{"/nonexistent/helper"},
	}
	err := run(context.Background(), e)
	return stdout.String(), err
}

// readCash reads the current cash reading and its source, and the
// unassigned book's cash.
func readCash(t *testing.T, f files) (cash, source, unassigned string) {
	t.Helper()
	ctx := context.Background()
	db, err := store.Open(ctx, f.database, covered)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	c, err := holdings.LatestCash(ctx, db.Reader())
	if err != nil {
		return "", "", ""
	}
	b, err := holdings.CurrentBooks(ctx, db.Reader())
	if err != nil {
		t.Fatal(err)
	}
	return c.Amount.String(), string(c.Source), b.CashOf(holdings.Unassigned).String()
}

func readGate(t *testing.T, f files, mode config.Mode) limits.Gate {
	t.Helper()
	ctx := context.Background()
	s, err := config.LoadStrategy(f.strategy)
	if err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(ctx, f.database, covered)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	g, err := limits.ReadGate(ctx, db.Reader(), s, mode, covered.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	return g
}

func TestPaperDepositAsksThenRecordsPaperCash(t *testing.T) {
	f := writeExamples(t, nil, nil)

	out, err := runDeposit(f, covered, "no\n", "10000.00")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Paper deposit of 10000.00. The paper account's cash goes from 0.00 to 10000.00",
		"This is paper money.", "Type yes to record it:", "Nothing was recorded."} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	if cash, _, _ := readCash(t, f); cash != "" {
		t.Fatalf("an unconfirmed deposit recorded cash %s", cash)
	}

	if out, err = runDeposit(f, covered, "yes\n", "10000.00"); err != nil || !strings.Contains(out, "Recorded: the paper account's cash is 10000.00.") {
		t.Fatalf("deposit: %v\n%s", err, out)
	}
	if cash, src, un := readCash(t, f); cash != "10000.00" || src != "paper" || un != "10000.00" {
		t.Errorf("cash %s from %s, unassigned %s; want 10000.00 from paper, all unassigned", cash, src, un)
	}

	// The strategies can now be given their capital from it.
	if out, err = runBooks(f, "yes\n", fundCommand); err != nil || !strings.Contains(out, "Moved.") {
		t.Fatalf("fund-books after a deposit: %v\n%s", err, out)
	}
	b, _ := readBooks(t, f)
	if b.CashOf("example-trend").String() != "1000.00" || b.CashOf("example-pullback").String() != "500.00" ||
		b.CashOf(holdings.Unassigned).String() != "8500.00" {
		t.Errorf("cash: trend %s, pullback %s, unassigned %s", b.CashOf("example-trend"), b.CashOf("example-pullback"),
			b.CashOf(holdings.Unassigned))
	}

	// A second deposit adds to the cash, keeps the strategies' books and
	// lands in the unassigned book.
	if _, err = runDeposit(f, covered.Add(time.Minute), "yes\n", "250.50"); err != nil {
		t.Fatal(err)
	}
	if cash, src, un := readCash(t, f); cash != "10250.50" || src != "paper" || un != "8750.50" {
		t.Errorf("after a second deposit: cash %s from %s, unassigned %s; want 10250.50 from paper, 8750.50 unassigned", cash, src, un)
	}
	if b, _ := readBooks(t, f); b.CashOf("example-trend").String() != "1000.00" {
		t.Errorf("a deposit changed example-trend's cash to %s", b.CashOf("example-trend"))
	}
}

func TestPaperDepositIsRefusedInLiveMode(t *testing.T) {
	f := writeExamples(t, func(s string) string { return replaceOnce(t, s, "mode: paper\n", "mode: live\n") }, nil)
	_, err := runDeposit(f, covered, "yes\n", "10000.00")
	if err == nil || !strings.Contains(err.Error(), "works only in paper mode") {
		t.Fatalf("paper-deposit in live mode = %v, want a refusal", err)
	}
	if cash, _, _ := readCash(t, f); cash != "" {
		t.Fatalf("live mode recorded cash %s", cash)
	}
}

func TestPaperDepositIsRefusedAfterABrokerImport(t *testing.T) {
	f := writeExamples(t, nil, nil)
	importBooks(t, f, "1200.00")
	_, err := runDeposit(f, covered, "yes\n", "10000.00")
	if err == nil || !strings.Contains(err.Error(), "read from the broker") {
		t.Fatalf("paper-deposit after an import = %v, want a refusal", err)
	}
	if cash, src, _ := readCash(t, f); cash != "1200.00" || src != "import" {
		t.Fatalf("cash %s from %s, want the import's 1200.00 untouched", cash, src)
	}
}

func TestPaperDepositRefusesABadAmount(t *testing.T) {
	f := writeExamples(t, nil, nil)
	for _, args := range [][]string{{}, {"0"}, {"-5.00"}, {"12.345"}, {"ten"}, {"1.00", "2.00"}} {
		if _, err := runDeposit(f, covered, "yes\n", args...); err == nil {
			t.Errorf("paper-deposit %q was accepted", args)
		}
	}
	if cash, _, _ := readCash(t, f); cash != "" {
		t.Fatalf("a bad amount recorded cash %s", cash)
	}
}

// TestAPaperDepositKeepsTheLiveGateShut: paper money never reaches live
// trading. The gate stays shut while a deposit is newer than every broker
// reading, even after fills, and opens on that count only once an import
// comes after it.
func TestAPaperDepositKeepsTheLiveGateShut(t *testing.T) {
	f := writeExamples(t, nil, nil)
	if g := readGate(t, f, config.ModeLive); g.PaperMoney {
		t.Fatal("an empty account counts as paper money")
	}
	if _, err := runDeposit(f, covered, "yes\n", "10000.00"); err != nil {
		t.Fatal(err)
	}
	g := readGate(t, f, config.ModeLive)
	if !g.PaperMoney || g.Open() || !strings.Contains(strings.Join(g.Reasons(), " "), "deposited for paper trading") {
		t.Fatalf("after a deposit: paper money %v, open %v, reasons %q", g.PaperMoney, g.Open(), g.Reasons())
	}

	ctx := context.Background()
	db, err := store.Open(ctx, f.database, covered)
	if err != nil {
		t.Fatal(err)
	}
	record := func(src holdings.Source, at time.Time, cash string) {
		t.Helper()
		if _, _, err := holdings.Record(ctx, db, holdings.Snapshot{Source: src, AsOf: at, Cash: money.MustParseMoney(cash)}); err != nil {
			t.Fatal(err)
		}
	}
	record(holdings.SourceFills, covered.Add(time.Minute), "9900.00")
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if g := readGate(t, f, config.ModeLive); !g.PaperMoney {
		t.Fatal("a fill after the deposit opened the gate's paper-money condition")
	}

	db, err = store.Open(ctx, f.database, covered)
	if err != nil {
		t.Fatal(err)
	}
	record(holdings.SourceImport, covered.Add(2*time.Minute), "3000.00")
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if g := readGate(t, f, config.ModeLive); g.PaperMoney {
		t.Fatal("an import after the deposit still counts as paper money")
	}
}
