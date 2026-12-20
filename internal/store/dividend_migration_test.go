package store

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
)

// Every symbol and amount here is made up.

// TestTheDividendMigrationKeepsEveryReading checks migration 0014:
// holding_snapshots and cash_snapshots are rebuilt to allow the paper
// source, and every snapshot, cash reading, holding and book row survives
// with its id, the tables stay append-only and in order, and the book
// triggers still guard the newest reading.
func TestTheDividendMigrationKeepsEveryReading(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "sherwood.db")
	old := mustOpen(t, path, migrationsBefore(t, "0018"))
	exec := func(s *Store, q string) {
		t.Helper()
		if _, err := s.Writer().ExecContext(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	exec(old, `INSERT INTO holding_snapshots (source, as_of, holding_count, over_limit) VALUES ('import', '2026-11-16T14:00:00.000000000Z', 1, 0)`)
	exec(old, `INSERT INTO snapshot_holdings VALUES (1, 'AAAA', '5', '9.00', '2026-03-02')`)
	exec(old, `INSERT INTO book_holdings VALUES (1, 0, 'unassigned', 'AAAA', '5', '9.00', '2026-03-02')`)
	exec(old, `INSERT INTO cash_snapshots (source, as_of, amount) VALUES ('import', '2026-11-16T14:00:00.000000000Z', '100.00')`)
	exec(old, `INSERT INTO cash_snapshots (source, as_of, amount) VALUES ('fills', '2026-11-17T14:00:00.000000000Z', '55.00')`)
	exec(old, `INSERT INTO book_cash VALUES (2, 0, 'unassigned', '55.00')`)
	if _, err := old.Writer().ExecContext(ctx, `INSERT INTO cash_snapshots (source, as_of, amount) VALUES ('dividend', '2026-11-18T14:00:00.000000000Z', '1.00')`); err == nil {
		t.Fatal("before 0018 a dividend cash reading was accepted")
	}
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}

	s, err := Open(ctx, path, t1)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	text := func(q string) string {
		t.Helper()
		var out string
		if err := s.Reader().QueryRowContext(ctx, q).Scan(&out); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
		return out
	}
	if got := text(`SELECT group_concat(id || ':' || source || ':' || amount, ' ') FROM (SELECT * FROM cash_snapshots ORDER BY id)`); got != "1:import:100.00 2:fills:55.00" {
		t.Errorf("cash readings %q, want both kept with their ids", got)
	}
	if got := text(`SELECT group_concat(id || ':' || source || ':' || holding_count, ' ') FROM holding_snapshots`); got != "1:import:1" {
		t.Errorf("holding snapshots %q, want 1:import:1", got)
	}
	if got := text(`SELECT count(*) FROM snapshot_holdings`) + " " + text(`SELECT count(*) FROM book_holdings`) + " " + text(`SELECT count(*) FROM book_cash`); got != "1 1 1" {
		t.Errorf("holdings, book holdings and book cash rows %q, want 1 1 1", got)
	}
	if got := text(`SELECT amount FROM current_cash`) + " " + text(`SELECT symbol FROM current_holdings`); got != "55.00 AAAA" {
		t.Errorf("current cash and holdings %q, want 55.00 AAAA", got)
	}
	rows, err := s.Reader().QueryContext(ctx, `PRAGMA foreign_key_check`)
	if err != nil {
		t.Fatal(err)
	}
	fk := 0
	for rows.Next() {
		fk++
	}
	_ = rows.Close()
	if fk != 0 {
		t.Errorf("%d foreign key problems after the rebuild", fk)
	}
	for q, want := range map[string]string{
		`UPDATE cash_snapshots SET amount = '1.00' WHERE id = 1`:                                                                           "append-only",
		`DELETE FROM cash_snapshots WHERE id = 1`:                                                                                          "append-only",
		`DELETE FROM holding_snapshots WHERE id = 1`:                                                                                       "append-only",
		`INSERT INTO cash_snapshots (source, as_of, amount) VALUES ('other', '2026-11-18T14:00:00.000000000Z', '1.00')`:                    "CHECK constraint failed",
		`INSERT INTO cash_snapshots (source, as_of, amount) VALUES ('dividend', '2026-11-01T14:00:00.000000000Z', '1.00')`:                 "as_of order",
		`INSERT INTO book_cash VALUES (1, 0, 'unassigned', '1.00')`:                                                                        "newest cash reading",
		`INSERT INTO holding_snapshots (source, as_of, holding_count, over_limit) VALUES ('nope', '2026-11-18T14:00:00.000000000Z', 0, 0)`: "CHECK constraint failed",
	} {
		if _, err := s.Writer().ExecContext(ctx, q); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: err = %v, want %q", q, err, want)
		}
	}
	exec(s, `INSERT INTO cash_snapshots (source, as_of, amount) VALUES ('dividend', '2026-11-18T14:00:00.000000000Z', '56.25')`)
	exec(s, `INSERT INTO holding_snapshots (source, as_of, holding_count, over_limit) VALUES ('dividend', '2026-11-18T14:00:00.000000000Z', 0, 0)`)
	exec(s, `INSERT INTO book_cash VALUES (3, 0, 'unassigned', '56.25')`)
	exec(s, `INSERT INTO dividend_payments (broker_id, symbol, amount, shares, record_date, paid_at, cash_id, unassigned_because)
		VALUES ('b-1', 'AAAA', '1.25', '5', '2026-11-10', '2026-11-18T14:00:00.000000000Z', 3, '')`)
	exec(s, `INSERT INTO dividend_shares VALUES (1, 'unassigned', '5', '1.25')`)
	for q, want := range map[string]string{
		`INSERT INTO dividend_payments (broker_id, symbol, amount, shares, record_date, paid_at, cash_id, unassigned_because)
			VALUES ('b-1', 'AAAA', '1.25', '5', '2026-11-10', '2026-11-18T14:00:00.000000000Z', 2, '')`: "UNIQUE constraint failed",
		`INSERT INTO dividend_payments (broker_id, symbol, amount, shares, record_date, paid_at, cash_id, unassigned_because)
			VALUES ('b-2', 'AAAA', '0.00', '5', '2026-11-10', '2026-11-18T14:00:00.000000000Z', 2, '')`: "CHECK constraint failed",
		`UPDATE dividend_payments SET amount = '2.00'`:          "append-only",
		`DELETE FROM dividend_payments`:                         "append-only",
		`UPDATE dividend_shares SET amount = '2.00'`:            "append-only",
		`DELETE FROM dividend_shares`:                           "append-only",
		`INSERT INTO dividend_shares VALUES (9, 'x', '1', '1')`: "FOREIGN KEY constraint failed",
	} {
		if _, err := s.Writer().ExecContext(ctx, q); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: err = %v, want %q", q, err, want)
		}
	}
}
