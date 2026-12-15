package store

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
)

// Every symbol, strategy and amount here is made up.

const (
	testKey1 = "1111111111111111111111111111111111111111111111111111111111111111"
	testKey2 = "2222222222222222222222222222222222222222222222222222222222222222"
	testKey3 = "3333333333333333333333333333333333333333333333333333333333333333"
	testHash = "abababababababababababababababababababababababababababababababab"
	testTime = "2026-11-16T14:00:00.000000000Z"
	laterAt  = "2026-11-16T15:00:00.000000000Z"
)

// TestTheRunSchedulesMigrationKeepsEveryOrder checks migration 0015: orders
// is rebuilt with send_at and the limit_sell type, and every order, its
// history and its fills survive with their ids; the order rules and the
// append-only triggers still hold; and run_prices takes a run's prices.
func TestTheRunSchedulesMigrationKeepsEveryOrder(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "sherwood.db")
	old := mustOpen(t, path, migrationsBefore(t, "0015"))
	exec := func(s *Store, q string, args ...any) {
		t.Helper()
		if _, err := s.Writer().ExecContext(ctx, q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	insertOrder := `INSERT INTO orders (idempotency_key, strategy, symbol, trading_date, side, kind, order_type, quantity, price,
		state, reason, strategy_hash, created_at, updated_at) VALUES (?, 'alpha', 'AAAA', '2026-11-17', ?, ?, ?, '5', ?, 'proposed', 'made up', ?, ?, ?)`
	exec(old, insertOrder, testKey1, "buy", "buy", "day_limit_buy", "10.10", testHash, testTime, testTime)
	exec(old, insertOrder, testKey2, "sell", "sell", "sell_at_open", nil, testHash, testTime, testTime)
	exec(old, `INSERT INTO order_history (order_id, from_state, to_state, actor, reason, at) VALUES (1, NULL, 'proposed', 'proposer', 'made', ?)`, testTime)
	exec(old, `INSERT INTO order_history (order_id, from_state, to_state, actor, reason, at) VALUES (2, NULL, 'proposed', 'proposer', 'made', ?)`, testTime)
	exec(old, `INSERT INTO order_history (order_id, from_state, to_state, actor, reason, at) VALUES (1, 'proposed', 'filled', 'broker', 'filled', ?)`, laterAt)
	exec(old, `UPDATE orders SET state = 'filled', updated_at = ? WHERE id = 1`, laterAt)
	exec(old, `INSERT INTO fills (order_id, trading_date, quantity, price, value, reason, filled_at) VALUES (1, '2026-11-17', '5', '10.00', '50.00', 'made up', ?)`, laterAt)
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
	if got := text(`SELECT group_concat(id || ':' || order_type || ':' || state || ':' || ifnull(send_at, '-'), ' ') FROM (SELECT * FROM orders ORDER BY id)`); got != "1:day_limit_buy:filled:- 2:sell_at_open:proposed:-" {
		t.Errorf("orders %q, want both kept with their ids and no send time", got)
	}
	if got := text(`SELECT count(*) FROM order_history`) + " " + text(`SELECT count(*) FROM fills`); got != "3 1" {
		t.Errorf("history and fills rows %q, want 3 1", got)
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

	// A scheduled trim is a limit sell with a price and a send time.
	exec(s, `INSERT INTO orders (idempotency_key, strategy, symbol, trading_date, side, kind, order_type, quantity, price,
		state, reason, strategy_hash, created_at, updated_at, send_at) VALUES (?, 'alpha', 'AAAA', '2026-11-17', 'sell', 'trim', 'limit_sell', '2', '9.90', 'proposed', 'made up', ?, ?, ?, ?)`,
		testKey3, testHash, testTime, testTime, laterAt)
	exec(s, `INSERT INTO order_history (order_id, from_state, to_state, actor, reason, at) VALUES (3, NULL, 'proposed', 'proposer', 'made', ?)`, testTime)
	for q, want := range map[string]string{
		// The order rules still hold, with the new type.
		`INSERT INTO orders (idempotency_key, strategy, symbol, trading_date, side, kind, order_type, quantity, price, state, reason, strategy_hash, created_at, updated_at)
		 VALUES ('4444444444444444444444444444444444444444444444444444444444444444', 'alpha', 'AAAA', '2026-11-17', 'sell', 'trim', 'limit_sell', '2', '9.90', 'proposed', 'x', '` + testHash + `', '` + testTime + `', '` + testTime + `')`: "CHECK constraint failed",
		`INSERT INTO orders (idempotency_key, strategy, symbol, trading_date, side, kind, order_type, quantity, price, state, reason, strategy_hash, created_at, updated_at, send_at)
		 VALUES ('5555555555555555555555555555555555555555555555555555555555555555', 'alpha', 'AAAA', '2026-11-17', 'sell', 'trim', 'limit_sell', '2', NULL, 'proposed', 'x', '` + testHash + `', '` + testTime + `', '` + testTime + `', '` + laterAt + `')`: "CHECK constraint failed",
		`INSERT INTO orders (idempotency_key, strategy, symbol, trading_date, side, kind, order_type, quantity, price, state, reason, strategy_hash, created_at, updated_at)
		 VALUES ('6666666666666666666666666666666666666666666666666666666666666666', 'alpha', 'AAAA', '2026-11-17', 'buy', 'buy', 'day_limit_buy', '2', '1.00', 'approved', 'x', '` + testHash + `', '` + testTime + `', '` + testTime + `')`: "orders must start in proposed",
		`UPDATE orders SET send_at = NULL WHERE id = 3`:     "only state, risk_verdict and updated_at may change",
		`UPDATE orders SET price = '1.00' WHERE id = 1`:     "only state, risk_verdict and updated_at may change",
		`UPDATE orders SET state = 'approved' WHERE id = 2`: "state must match the newest order_history row",
		`DELETE FROM orders WHERE id = 1`:                   "orders cannot be deleted",
		`DELETE FROM order_history WHERE id = 1`:            "append-only",
		`DELETE FROM fills WHERE id = 1`:                    "append-only",
	} {
		_, err := s.Writer().ExecContext(ctx, q)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: error %v, want %q", q, err, want)
		}
	}

	exec(s, `INSERT INTO run_prices (strategy, trading_date, run_at, symbol, primary_source, primary_price, check_source, check_price, status, detail, held, recorded_at)
		VALUES ('alpha', '2026-11-17', ?, 'AAAA', 'tiingo', '10.00', 'twelvedata', '10.01', 'agreed', 'within 0.1%', 1, ?)`, laterAt, laterAt)
	for q, want := range map[string]string{
		`UPDATE run_prices SET status = 'missing'`: "append-only",
		`DELETE FROM run_prices`:                   "append-only",
		`INSERT INTO run_prices (strategy, trading_date, run_at, symbol, primary_source, primary_price, check_source, check_price, status, detail, held, recorded_at)
		 VALUES ('alpha', '2026-11-17', '` + laterAt + `', 'BBBB', 'tiingo', NULL, 'twelvedata', '10.01', 'agreed', '', 0, '` + laterAt + `')`: "CHECK constraint failed",
	} {
		_, err := s.Writer().ExecContext(ctx, q)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: error %v, want %q", q, err, want)
		}
	}
}
