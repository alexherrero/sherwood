package store

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
)

// Every symbol and amount here is made up.

// TestTheAccountCeilingMigrationKeepsEverySnapshot is task 008's migration
// check: holding_snapshots is rebuilt with the account's ceiling of 500, and
// every snapshot, its holdings and its books survive with their ids, a
// snapshot of 21 holdings is no longer flagged, and the table stays
// append-only.
func TestTheAccountCeilingMigrationKeepsEverySnapshot(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "sherwood.db")
	old := mustOpen(t, path, migrationsBefore(t, "0010"))
	exec := func(s *Store, q string) {
		t.Helper()
		if _, err := s.Writer().ExecContext(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	exec(old, `INSERT INTO holding_snapshots (source, as_of, holding_count, over_limit) VALUES ('import', '2026-11-16T14:00:00.000000000Z', 1, 0)`)
	exec(old, `INSERT INTO snapshot_holdings VALUES (1, 'AAAA', '5', '9.00', '2026-03-02')`)
	exec(old, `INSERT INTO book_holdings VALUES (1, 0, 'unassigned', 'AAAA', '5', '9.00', '2026-03-02')`)
	exec(old, `INSERT INTO holding_snapshots (source, as_of, holding_count, over_limit) VALUES ('import', '2026-11-17T14:00:00.000000000Z', 21, 1)`)
	for i := range 21 {
		sym := "S" + string(rune('A'+i))
		exec(old, `INSERT INTO snapshot_holdings VALUES (2, '`+sym+`', '1', '10.00', '2026-03-02')`)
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
	if got := text(`SELECT group_concat(id || ':' || holding_count || ':' || over_limit, ' ') FROM (SELECT * FROM holding_snapshots ORDER BY id)`); got != "1:1:0 2:21:0" {
		t.Errorf("snapshots %q, want both kept and the 21-holding one no longer over the limit", got)
	}
	if got := text(`SELECT count(*) FROM snapshot_holdings`) + " " + text(`SELECT count(*) FROM book_holdings`); got != "22 1" {
		t.Errorf("holdings and book rows %q, want 22 1", got)
	}
	if got := text(`SELECT count(*) FROM current_holdings`); got != "21" {
		t.Errorf("current holdings %s, want 21", got)
	}
	var fk int
	rows, err := s.Reader().QueryContext(ctx, `PRAGMA foreign_key_check`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		fk++
	}
	_ = rows.Close()
	if fk != 0 {
		t.Errorf("%d foreign key problems after the rebuild", fk)
	}
	for q, want := range map[string]string{
		`UPDATE holding_snapshots SET holding_count = 3 WHERE id = 1`: "append-only",
		`DELETE FROM holding_snapshots WHERE id = 1`:                  "append-only",
		`INSERT INTO holding_snapshots (source, as_of, holding_count, over_limit) VALUES ('import', '2026-11-18T14:00:00.000000000Z', 501, 0)`: "CHECK constraint failed",
		`INSERT INTO holding_snapshots (source, as_of, holding_count, over_limit) VALUES ('import', '2026-11-01T14:00:00.000000000Z', 1, 0)`:   "as_of order",
		`INSERT INTO snapshot_holdings VALUES (1, 'ZZZZ', '1', '1.00', '2026-03-02')`:                                                          "only to the newest snapshot",
		`INSERT INTO book_holdings VALUES (1, 1, 'unassigned', 'AAAA', '5', '9.00', '2026-03-02')`:                                             "newest snapshot",
	} {
		if _, err := s.Writer().ExecContext(ctx, q); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: err = %v, want %q", q, err, want)
		}
	}
	exec(s, `INSERT INTO holding_snapshots (source, as_of, holding_count, over_limit) VALUES ('import', '2026-11-18T14:00:00.000000000Z', 501, 1)`)
}
