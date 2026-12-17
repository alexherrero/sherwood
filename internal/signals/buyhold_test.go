package signals_test

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/alexherrero/sherwood/internal/config"
	"github.com/alexherrero/sherwood/internal/holdings"
	"github.com/alexherrero/sherwood/internal/prices"
	"github.com/alexherrero/sherwood/internal/research"
	"github.com/alexherrero/sherwood/internal/signals"
	"github.com/alexherrero/sherwood/internal/store"
)

const buyHoldRules = `      - type: buy_and_hold
        settings:
          rebuy_after_days: 3
      - type: min_dividend_yield
        settings:
          min: 0.02
      - type: fixed_stop
        settings:
          distance: 0.50
      - type: size_fixed_amount
        settings:
          amount: "100.00"
`

// buyHoldDay sets up a flat day for all four stocks, holds AAA and DDD,
// and gives BBB and CCC a 4% yield on a long dividend record.
func buyHoldDay(t *testing.T, h *harness) []holdings.Holding {
	t.Helper()
	for _, sym := range []string{"AAA", "BBB", "CCC", "DDD"} {
		h.closes(sym, "10.00", "10.00", "10.00", "10.00", "10.00")
	}
	h.fetch(t, "AAA", "DDD")
	at := store.FormatTime(h.clock.Now())
	for _, sym := range []string{"BBB", "CCC"} {
		for _, d := range []string{"2025-02-10", "2025-05-10", "2025-08-10", "2025-11-10"} {
			if _, err := h.store.Writer().Exec(`INSERT INTO dividends (symbol, ex_date, amount, source, fetched_at)
				VALUES (?, ?, '0.10', 'primary', ?)`, sym, d, at); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := h.store.Writer().Exec(`INSERT INTO research_status (symbol, kind, outcome, detail, checked_at, stored_at, reach_from)
			VALUES (?, 'dividends', 'stored', '', ?, ?, '2001-01-09')`, sym, at, at); err != nil {
			t.Fatal(err)
		}
	}
	return []holdings.Holding{
		holding(t, "AAA", "5", "10.00", "2026-01-05"),
		holding(t, "DDD", "5", "10.00", "2026-01-05"),
	}
}

// listOnly sets the test strategy's list to the given stocks.
func listOnly(t *testing.T, rulesText string, stocks string) string {
	t.Helper()
	return strings.Replace(strategyText(t, rulesText), "stocks: [AAA, BBB, CCC, DDD]", "stocks: ["+stocks+"]", 1)
}

// TestBuyAndHoldWithAFilterFromTheStore checks a whole after-close rules
// run of a buy_and_hold strategy with a dividend filter, reading the
// research data from the store: a listed stock that passes is bought, a
// held one that fails is held and says so, and a holding off the list is
// sold.
func TestBuyAndHoldWithAFilterFromTheStore(t *testing.T) {
	h := newHarness(t)
	held := buyHoldDay(t, h)
	strategy := parse(t, listOnly(t, buyHoldRules, "AAA, BBB, CCC"))
	res, err := h.runner.Run(context.Background(), date(t, tradingDate), strategy, held)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, s := range res.Signals {
		got = append(got, s.Symbol+" "+string(s.Kind)+" "+s.Reason)
	}
	for _, s := range res.Suggestions {
		got = append(got, s.Symbol+" "+string(s.Suggestion)+" "+s.Reason)
	}
	want := []string{
		"BBB buy buy_and_hold: on the strategy's list and not held",
		"CCC buy buy_and_hold: on the strategy's list and not held",
		"DDD sell buy_and_hold: no longer on the strategy's list",
		"AAA hold min_dividend_yield: no longer passes: its dividend records reach back only to 2026-01-05, less than 2 years",
		"DDD sell buy_and_hold: no longer on the strategy's list",
	}
	if !slices.Equal(got, want) {
		t.Errorf("got\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// TestBuyAndHoldWaitsAfterASell checks the last sell date reaches the rule,
// and that a filter holds back a buy the list asks for.
func TestBuyAndHoldWaitsAfterASell(t *testing.T) {
	h := newHarness(t)
	buyHoldDay(t, h)
	strategy := parse(t, listOnly(t, buyHoldRules, "BBB, CCC, DDD"))
	day, bars := loadDay(t, h)
	data, err := research.Load(context.Background(), h.store.Reader(), "primary", []string{"BBB", "CCC", "DDD"})
	if err != nil {
		t.Fatal(err)
	}
	plan, err := signals.Evaluate(signals.Inputs{Date: date(t, tradingDate), Strategy: strategy, Day: day, Bars: bars,
		Extras: signals.Extras{Research: data, LastSold: map[string]map[string]time.Time{
			strategy.Strategies[0].Name: {"CCC": date(t, "2026-01-07")}}}})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, s := range plan.Signals {
		got = append(got, s.Symbol+" "+string(s.Kind))
	}
	// CCC was sold two trading days ago and waits three; DDD has no
	// dividends, so the filter holds its buy back.
	if !slices.Equal(got, []string{"BBB buy"}) {
		t.Errorf("signals = %v", got)
	}
}

func parse(t *testing.T, text string) *config.Strategy {
	t.Helper()
	s, err := config.ParseStrategy([]byte(text))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// loadDay reads the trading date's check and every test stock's bars.
func loadDay(t *testing.T, h *harness) (*prices.Day, map[string][]prices.Bar) {
	t.Helper()
	ctx := context.Background()
	day, err := prices.LoadDay(ctx, h.store.Reader(), date(t, tradingDate))
	if err != nil {
		t.Fatal(err)
	}
	bars := map[string][]prices.Bar{}
	for _, sym := range []string{"AAA", "BBB", "CCC", "DDD"} {
		if bars[sym], err = prices.History(ctx, h.store.Reader(), "primary", sym, date(t, history[0]), date(t, tradingDate)); err != nil {
			t.Fatal(err)
		}
	}
	return day, bars
}

// TestLastSoldReadsEachStrategysLatestSellFill checks the last sells come
// from filled sell orders, by strategy, latest date first.
func TestLastSoldReadsEachStrategysLatestSellFill(t *testing.T) {
	h := newHarness(t)
	at := store.FormatTime(h.clock.Now())
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := h.store.Writer().Exec(q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	order := func(id int, strategy, sym, side, day string) {
		t.Helper()
		key := strings.Repeat(string(rune('a'+id)), 64)
		// A stop sell: an ordinary sell sent at the open carries no price.
		kind := "stop_sell"
		typ := "stop"
		if side == "buy" {
			kind, typ = "buy", "day_limit_buy"
		}
		exec(`INSERT INTO orders (idempotency_key, strategy, symbol, trading_date, side, kind, order_type, quantity, price,
			state, reason, strategy_hash, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?, '1', '10.00', 'proposed', 'made up', ?, ?, ?)`,
			key, strategy, sym, day, side, kind, typ, strings.Repeat("ab", 32), at, at)
		exec(`INSERT INTO order_history (order_id, from_state, to_state, actor, reason, at) VALUES (?, NULL, 'proposed', 'proposer', 'made', ?)`, id, at)
		exec(`INSERT INTO order_history (order_id, from_state, to_state, actor, reason, at) VALUES (?, 'proposed', 'filled', 'broker', 'filled', ?)`, id, at)
		exec(`UPDATE orders SET state = 'filled' WHERE id = ?`, id)
		exec(`INSERT INTO fills (order_id, trading_date, quantity, price, value, reason, filled_at) VALUES (?, ?, '1', '10.00', '10.00', 'made up', ?)`, id, day, at)
	}
	order(1, "alpha", "AAA", "sell", "2026-01-05")
	order(2, "alpha", "AAA", "sell", "2026-01-07")
	order(3, "alpha", "BBB", "buy", "2026-01-08")
	order(4, "beta", "AAA", "sell", "2026-01-06")
	got, err := signals.LastSold(context.Background(), h.store.Reader())
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got["alpha"]["AAA"] != date(t, "2026-01-07") || got["beta"]["AAA"] != date(t, "2026-01-06") ||
		!got["alpha"]["BBB"].IsZero() {
		t.Errorf("last sold = %v", got)
	}
}
