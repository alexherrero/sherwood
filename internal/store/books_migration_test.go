package store

import (
	"context"
	"io/fs"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
)

// Every symbol and amount here is made up.

// migrationsBefore returns the embedded migrations older than name.
func migrationsBefore(t *testing.T, name string) fstest.MapFS {
	t.Helper()
	sub, err := fs.Sub(embeddedMigrations, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	out := fstest.MapFS{}
	entries, err := fs.ReadDir(sub, ".")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.Name() >= name {
			continue
		}
		data, err := fs.ReadFile(sub, e.Name())
		if err != nil {
			t.Fatal(err)
		}
		out[e.Name()] = &fstest.MapFile{Data: data}
	}
	return out
}

// TestStrategyBooksMigrationMakesEverythingUnassigned is task 007's migration
// check: the current holdings and cash become the unassigned book, and the
// account totals do not change.
func TestStrategyBooksMigrationMakesEverythingUnassigned(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "sherwood.db")
	old := mustOpen(t, path, migrationsBefore(t, "0009"))
	for _, q := range []string{
		`INSERT INTO holding_snapshots (source, as_of, holding_count, over_limit) VALUES ('import', '2026-11-16T14:00:00.000000000Z', 1, 0)`,
		`INSERT INTO snapshot_holdings VALUES (1, 'OLDA', '5', '9.00', '2026-03-02')`,
		`INSERT INTO holding_snapshots (source, as_of, holding_count, over_limit) VALUES ('fills', '2026-11-17T14:00:00.000000000Z', 2, 0)`,
		`INSERT INTO snapshot_holdings VALUES (2, 'AAAA', '10', '12.50', '2026-03-02')`,
		`INSERT INTO snapshot_holdings VALUES (2, 'BBBB', '0.5', '300.123456', '2026-04-01')`,
		`INSERT INTO cash_snapshots (source, as_of, amount) VALUES ('import', '2026-11-16T14:00:00.000000000Z', '100.00')`,
		`INSERT INTO cash_snapshots (source, as_of, amount) VALUES ('fills', '2026-11-17T14:00:00.000000000Z', '-5.25')`,
	} {
		if _, err := old.Writer().ExecContext(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}

	s, err := Open(ctx, path, t1)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	var got []string
	rows, err := s.Reader().QueryContext(ctx,
		`SELECT snapshot_id, strategy, symbol, quantity, average_cost, opened_on FROM book_holdings WHERE revision = 0 ORDER BY symbol`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var id int
		var strategy, sym, qty, cost, opened string
		if err := rows.Scan(&id, &strategy, &sym, &qty, &cost, &opened); err != nil {
			t.Fatal(err)
		}
		got = append(got, strings.Join([]string{strategy, sym, qty, cost, opened}, " ")+" @"+strconv.Itoa(id))
	}
	_ = rows.Close()
	want := []string{"unassigned AAAA 10 12.50 2026-03-02 @2", "unassigned BBBB 0.5 300.123456 2026-04-01 @2"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("book_holdings = %q, want %q", got, want)
	}
	var cashID int
	var strategy, amount string
	if err := s.Reader().QueryRowContext(ctx, `SELECT cash_id, strategy, amount FROM book_cash`).Scan(&cashID, &strategy, &amount); err != nil {
		t.Fatal(err)
	}
	if cashID != 2 || strategy != "unassigned" || amount != "-5.25" {
		t.Errorf("book_cash = %d %q %q, want 2 unassigned -5.25", cashID, strategy, amount)
	}
	// A later revision may be added to the newest snapshot, and then no
	// older one.
	for _, q := range []string{
		`INSERT INTO book_holdings VALUES (2, 1, 'steady', 'AAAA', '10', '12.50', '2026-03-02')`,
		`INSERT INTO book_holdings VALUES (2, 1, 'unassigned', 'BBBB', '0.5', '300.123456', '2026-04-01')`,
	} {
		if _, err := s.Writer().ExecContext(ctx, q); err != nil {
			t.Errorf("%s: %v", q, err)
		}
	}
	if _, err := s.Writer().ExecContext(ctx, `INSERT INTO book_holdings VALUES (2, 0, 'other', 'AAAA', '1', '12.50', '2026-03-02')`); err == nil {
		t.Error("a row was added to an older revision")
	}
	// The account-wide records are untouched.
	var n int
	if err := s.Reader().QueryRowContext(ctx, `SELECT count(*) FROM snapshot_holdings`).Scan(&n); err != nil || n != 3 {
		t.Errorf("snapshot_holdings has %d rows (%v), want 3", n, err)
	}
	// A book row may go only into the newest snapshot, and never be changed.
	for _, q := range []string{
		`INSERT INTO book_holdings VALUES (1, 0, 'steady', 'OLDA', '1', '9.00', '2026-03-02')`,
		`UPDATE book_holdings SET quantity = '11'`,
		`DELETE FROM book_cash`,
		`INSERT INTO book_holdings VALUES (2, 1, '', 'CCCC', '1', '9.00', '2026-03-02')`,
		`INSERT INTO book_holdings VALUES (2, -1, 'steady', 'CCCC', '1', '9.00', '2026-03-02')`,
	} {
		if _, err := s.Writer().ExecContext(ctx, q); err == nil {
			t.Errorf("%s: no error", q)
		}
	}
}
