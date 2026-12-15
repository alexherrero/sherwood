package store

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
)

// TestTheCryptoMigrationKeepsEveryRow checks migration 0016: the tables a
// coin lands in are rebuilt with every row and id kept; they now take a
// CRYPTO: symbol and eight-place quantities, and still refuse anything
// else; fills gains a fee; the append-only triggers still hold; and
// usable_bars takes a coin's bar only when its crypto check agreed.
// Every symbol, strategy, price and amount here is made up.
func TestTheCryptoMigrationKeepsEveryRow(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "sherwood.db")
	old := mustOpen(t, path, migrationsBefore(t, "0016"))
	exec := func(s *Store, q string, args ...any) {
		t.Helper()
		if _, err := s.Writer().ExecContext(ctx, q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	exec(old, `INSERT INTO orders (idempotency_key, strategy, symbol, trading_date, side, kind, order_type, quantity, price,
		state, reason, strategy_hash, created_at, updated_at) VALUES (?, 'alpha', 'AAAA', '2026-11-17', 'buy', 'buy', 'day_limit_buy', '5', '10.10', 'proposed', 'made up', ?, ?, ?)`,
		testKey1, testHash, testTime, testTime)
	exec(old, `INSERT INTO order_history (order_id, from_state, to_state, actor, reason, at) VALUES (1, NULL, 'proposed', 'proposer', 'made', ?)`, testTime)
	exec(old, `INSERT INTO order_history (order_id, from_state, to_state, actor, reason, at) VALUES (1, 'proposed', 'filled', 'broker', 'filled', ?)`, laterAt)
	exec(old, `UPDATE orders SET state = 'filled', updated_at = ? WHERE id = 1`, laterAt)
	exec(old, `INSERT INTO fills (order_id, trading_date, quantity, price, value, reason, filled_at) VALUES (1, '2026-11-17', '5', '10.00', '50.00', 'made up', ?)`, laterAt)
	exec(old, `INSERT INTO holding_snapshots (source, as_of, holding_count, over_limit) VALUES ('fills', ?, 1, 0)`, laterAt)
	exec(old, `INSERT INTO snapshot_holdings (snapshot_id, symbol, quantity, average_cost, opened_on) VALUES (1, 'AAAA', '5', '10', '2026-11-17')`)
	exec(old, `INSERT INTO book_holdings (snapshot_id, revision, strategy, symbol, quantity, average_cost, opened_on) VALUES (1, 0, 'alpha', 'AAAA', '5', '10', '2026-11-17')`)
	exec(old, `INSERT INTO price_bars (symbol, trading_date, source, open, high, low, close, volume, fetched_at) VALUES ('AAAA', '2026-11-17', 'tiingo', '10.00', '11.00', '9.00', '10.50', 100, ?)`, laterAt)
	exec(old, `INSERT INTO price_days (trading_date, primary_source, check_source, tolerance, usable, detail, checked_at) VALUES ('2026-11-17', 'tiingo', 'twelvedata', '0.02', 1, '', ?)`, laterAt)
	exec(old, `INSERT INTO price_checks (trading_date, symbol, held, outcome, halt, detail) VALUES ('2026-11-17', 'AAAA', 1, 'agreed', 0, '')`)
	exec(old, `INSERT INTO signals (idempotency_key, strategy, symbol, trading_date, side, kind, rule_type, reason, strategy_hash, created_at)
		VALUES (?, 'alpha', 'AAAA', '2026-11-17', 'buy', 'buy', 'breakout', 'breakout: made up', ?, ?)`, testKey1, testHash, testTime)
	exec(old, `INSERT INTO run_prices (strategy, trading_date, run_at, symbol, primary_source, primary_price, check_source, check_price, status, detail, held, recorded_at)
		VALUES ('alpha', '2026-11-17', ?, 'AAAA', 'tiingo', '10.00', 'twelvedata', '10.01', 'agreed', 'within 0.1%', 1, ?)`, laterAt, laterAt)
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
	for q, want := range map[string]string{
		`SELECT id || ':' || state || ':' || quantity FROM orders`:                            "1:filled:5",
		`SELECT count(*) FROM order_history`:                                                  "2",
		`SELECT order_id || ':' || quantity || ':' || ifnull(fee, '-') FROM fills`:            "1:5:-",
		`SELECT symbol || ':' || quantity FROM current_holdings`:                              "AAAA:5",
		`SELECT symbol || ':' || quantity FROM book_holdings`:                                 "AAAA:5",
		`SELECT group_concat(symbol || ':' || trading_date || ':' || close) FROM usable_bars`: "AAAA:2026-11-17:10.50",
		`SELECT count(*) FROM signals`:                                                        "1",
		`SELECT count(*) FROM run_prices`:                                                     "1",
	} {
		if got := text(q); got != want {
			t.Errorf("%s = %q, want %q", q, got, want)
		}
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

	// A coin's order, fill with its fee, and holdings in eight places.
	exec(s, `INSERT INTO orders (idempotency_key, strategy, symbol, trading_date, side, kind, order_type, quantity, price,
		state, reason, strategy_hash, created_at, updated_at, send_at) VALUES (?, 'night', 'CRYPTO:BTC', '2026-11-21', 'buy', 'buy', 'day_limit_buy', '0.00123456', '91000.00', 'proposed', 'made up', ?, ?, ?, ?)`,
		testKey2, testHash, testTime, testTime, laterAt)
	exec(s, `INSERT INTO order_history (order_id, from_state, to_state, actor, reason, at) VALUES (2, NULL, 'proposed', 'proposer', 'made', ?)`, testTime)
	exec(s, `INSERT INTO fills (order_id, trading_date, quantity, price, value, reason, filled_at, fee) VALUES (2, '2026-11-21', '0.00123456', '91000.00', '112.34496', 'made up', ?, '1.07')`, laterAt)
	exec(s, `INSERT INTO holding_snapshots (source, as_of, holding_count, over_limit) VALUES ('fills', ?, 2, 0)`, laterAt)
	exec(s, `INSERT INTO snapshot_holdings (snapshot_id, symbol, quantity, average_cost, opened_on) VALUES (2, 'CRYPTO:BTC', '0.00123456', '91000', '2026-11-21')`)
	exec(s, `INSERT INTO book_holdings (snapshot_id, revision, strategy, symbol, quantity, average_cost, opened_on) VALUES (2, 0, 'night', 'CRYPTO:BTC', '0.00123456', '91000', '2026-11-21')`)
	exec(s, `INSERT INTO signals (idempotency_key, strategy, symbol, trading_date, side, kind, rule_type, reason, strategy_hash, created_at)
		VALUES (?, 'night', 'CRYPTO:BTC', '2026-11-21', 'buy', 'buy', 'overnight_hold', 'overnight_hold: made up', ?, ?)`, testKey2, testHash, testTime)
	exec(s, `INSERT INTO run_prices (strategy, trading_date, run_at, symbol, primary_source, primary_price, check_source, check_price, status, detail, held, recorded_at)
		VALUES ('night', '2026-11-21', ?, 'CRYPTO:BTC', 'tiingo', '91000.00', 'twelvedata', '91010.00', 'agreed', 'within 0.1%', 0, ?)`, laterAt, laterAt)

	// A coin's bars on a Saturday and a Sunday: only the agreed day is usable.
	for _, d := range []string{"2026-11-21", "2026-11-22"} {
		for _, src := range []string{"tiingo", "twelvedata"} {
			exec(s, `INSERT INTO price_bars (symbol, trading_date, source, open, high, low, close, volume, fetched_at) VALUES ('CRYPTO:BTC', ?, ?, '90000.00', '92000.00', '89000.00', '91000.00', 0, ?)`, d, src, laterAt)
		}
	}
	exec(s, `INSERT INTO crypto_checks (utc_date, symbol, primary_source, check_source, tolerance, held, outcome, halt, detail, checked_at)
		VALUES ('2026-11-21', 'CRYPTO:BTC', 'tiingo', 'twelvedata', '0.02', 1, 'agreed', 0, '', ?)`, laterAt)
	exec(s, `INSERT INTO crypto_checks (utc_date, symbol, primary_source, check_source, tolerance, held, outcome, halt, detail, checked_at)
		VALUES ('2026-11-22', 'CRYPTO:BTC', 'tiingo', 'twelvedata', '0.02', 1, 'disagreed', 1, 'closes differ by 3%', ?)`, laterAt)
	if got := text(`SELECT group_concat(trading_date) FROM usable_bars WHERE symbol = 'CRYPTO:BTC'`); got != "2026-11-21" {
		t.Errorf("usable coin bars %q, want the agreed Saturday's alone, from the primary source", got)
	}

	for q, want := range map[string]string{
		// A coin off the CRYPTO: shape, and a stock's shape, still refused.
		`INSERT INTO price_bars (symbol, trading_date, source, open, high, low, close, volume, fetched_at) VALUES ('CRYPTO:btc', '2026-11-21', 'stooq', '1.00', '1.00', '1.00', '1.00', 0, '` + laterAt + `')`: "CHECK constraint failed",
		`INSERT INTO price_bars (symbol, trading_date, source, open, high, low, close, volume, fetched_at) VALUES ('CRYPTO:', '2026-11-21', 'stooq', '1.00', '1.00', '1.00', '1.00', 0, '` + laterAt + `')`:    "CHECK constraint failed",
		`INSERT INTO price_bars (symbol, trading_date, source, open, high, low, close, volume, fetched_at) VALUES ('BTC:USD', '2026-11-21', 'stooq', '1.00', '1.00', '1.00', '1.00', 0, '` + laterAt + `')`:    "CHECK constraint failed",
		// Nine places is finer than any coin.
		`INSERT INTO book_holdings (snapshot_id, revision, strategy, symbol, quantity, average_cost, opened_on) VALUES (2, 0, 'night', 'CRYPTO:ETH', '0.000000001', '1', '2026-11-21')`: "CHECK constraint failed",
		// A fee is whole cents.
		`INSERT INTO fills (order_id, trading_date, quantity, price, value, reason, filled_at, fee) VALUES (2, '2026-11-21', '0.001', '91000.00', '91.00', 'x', '` + laterAt + `', '0.865')`:                                                  "CHECK constraint failed",
		`INSERT INTO crypto_checks (utc_date, symbol, primary_source, check_source, tolerance, held, outcome, halt, detail, checked_at) VALUES ('2026-11-23', 'AAAA', 'tiingo', 'twelvedata', '0.02', 0, 'agreed', 0, '', '` + laterAt + `')`: "CHECK constraint failed",
		`UPDATE crypto_checks SET outcome = 'agreed'`:   "append-only",
		`DELETE FROM fills WHERE id = 1`:                "append-only",
		`DELETE FROM orders WHERE id = 1`:               "orders cannot be deleted",
		`UPDATE orders SET price = '1.00' WHERE id = 1`: "only state, risk_verdict and updated_at may change",
		`UPDATE book_holdings SET quantity = '1'`:       "append-only",
		`UPDATE snapshot_holdings SET quantity = '1'`:   "append-only",
		`DELETE FROM signals`:                           "append-only",
		`DELETE FROM run_prices`:                        "append-only",
	} {
		_, err := s.Writer().ExecContext(ctx, q)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: error %v, want %q", q, err, want)
		}
	}
	// The snapshot's row count still caps its holdings.
	exec(s, `INSERT INTO snapshot_holdings (snapshot_id, symbol, quantity, average_cost, opened_on) VALUES (2, 'CCCC', '1', '1', '2026-11-21')`)
	if _, err := s.Writer().ExecContext(ctx, `INSERT INTO snapshot_holdings (snapshot_id, symbol, quantity, average_cost, opened_on) VALUES (2, 'DDDD', '1', '1', '2026-11-21')`); err == nil ||
		!strings.Contains(err.Error(), "exceed the snapshot's holding_count") {
		t.Errorf("a third holding in a two-holding snapshot: %v", err)
	}
}
