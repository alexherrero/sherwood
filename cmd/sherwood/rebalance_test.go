package main

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alexherrero/sherwood/internal/books"
	"github.com/alexherrero/sherwood/internal/broker/paper"
	"github.com/alexherrero/sherwood/internal/clock"
	"github.com/alexherrero/sherwood/internal/config"
	"github.com/alexherrero/sherwood/internal/execution"
	"github.com/alexherrero/sherwood/internal/halt"
	"github.com/alexherrero/sherwood/internal/holdings"
	"github.com/alexherrero/sherwood/internal/limits"
	"github.com/alexherrero/sherwood/internal/logging/loggingtest"
	"github.com/alexherrero/sherwood/internal/money"
	"github.com/alexherrero/sherwood/internal/notify/notifytest"
	"github.com/alexherrero/sherwood/internal/orders"
	"github.com/alexherrero/sherwood/internal/prices/pricestest"
	"github.com/alexherrero/sherwood/internal/rebalance"
	"github.com/alexherrero/sherwood/internal/risk"
	"github.com/alexherrero/sherwood/internal/scheduler"
	"github.com/alexherrero/sherwood/internal/store"
)

// Every strategy, symbol, price and amount here is made up. test-over holds
// four stocks and has outgrown its half; test-hold buys and holds one stock.

func rbStrategy(t *testing.T) *config.Strategy {
	t.Helper()
	s, err := config.ParseStrategy([]byte(rbFile(t)))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func rbFile(t *testing.T) string {
	t.Helper()
	head, _, ok := strings.Cut(readRepoFile(t, "strategy.example.yaml"), "\nwatchlist:\n")
	if !ok {
		t.Fatal("the example file has no watchlist block")
	}
	for _, c := range [][2]string{{"fractional_shares: false", "fractional_shares: true"}, {`max_order_value: "100.00"`, `max_order_value: "5000.00"`},
		{"max_stock_share: 0.10", "max_stock_share: 1"}, {"  max_sector_share: 0.30", "  # no sector limit"}} {
		if !strings.Contains(head, c[0]) {
			t.Fatalf("the example file has no %q", c[0])
		}
		head = strings.Replace(head, c[0], c[1], 1)
	}
	return head + `
strategies:
  - name: test-over
    capital: "1000.00"
    stocks: [AAA, BBB, CCC, DDD]
    limits:
      max_holdings: 20
    rules:
      - type: breakout
        settings:
          days: 2
          exit_days: 2
      - type: fixed_stop
        settings:
          distance: 0.10
      - type: size_fixed_amount
        settings:
          amount: "100.00"
  - name: test-hold
    capital: "1000.00"
    stocks: [HHH]
    limits:
      max_holdings: 1
    rules:
      - type: buy_and_hold
        settings:
          rebuy_after_days: 60
      - type: size_share_of_capital
        settings:
          share: 0.98
`
}

type rbHarness struct {
	*acHarness
	t        *testing.T
	exec     *execution.Executor
	database string
}

// newRB has both strategies funded and holding: test-over 40 shares each of
// four stocks and 100.00 of cash, 1700.00 in all; test-hold 49 of HHH and
// 10.00, 500.00 in all. Every stock is a flat 10.00 through November 2026.
func newRB(t *testing.T) *rbHarness {
	t.Helper()
	ctx, now := context.Background(), at(t, "2026-11-16", 9, 0)
	database := filepath.Join(t.TempDir(), "sherwood.db")
	s, err := store.Open(ctx, database, now)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	log, out := loggingtest.New(t)
	h := &rbHarness{t: t, database: database, acHarness: &acHarness{store: s, clock: clock.NewFake(now), primary: pricestest.New("primary"),
		check: pricestest.New("cross"), logs: out, alerts: &notifytest.Fake{}, strategy: rbStrategy(t)}}
	if h.halts, err = halt.New(halt.Config{Store: s, Clock: h.clock, Notifier: h.alerts, Logger: log}); err != nil {
		t.Fatal(err)
	}
	for d := day(t, "2026-11-02"); d.Month() == time.November; d = d.AddDate(0, 0, 1) {
		if open, err := clock.NYSE().IsTradingDay(d); err != nil || !open {
			continue
		}
		for _, sym := range []string{"AAA", "BBB", "CCC", "DDD", "HHH"} {
			h.bar(sym, d.Format(clock.DateLayout), "10.00")
		}
	}
	if h.sched, err = scheduler.New(scheduler.Config{Store: s, Clock: h.clock, Calendar: clock.NYSE(), Logger: log, CatchUpDays: 1}); err != nil {
		t.Fatal(err)
	}
	if h.paper, err = paper.New(paper.Config{Store: s, Clock: h.clock, Calendar: clock.NYSE(), Policy: money.PolicyFor(true)}); err != nil {
		t.Fatal(err)
	}
	if h.exec, err = execution.New(execution.Config{Store: s, Clock: h.clock, Calendar: clock.NYSE(), Adapter: h.paper,
		Checker: risk.Standard{}, Switch: h.halts, Strategy: h.strategy, Logger: log}); err != nil {
		t.Fatal(err)
	}
	a := &afterClose{store: s, clock: h.clock, calendar: clock.NYSE(), log: log, strategy: h.strategy, mode: config.ModePaper,
		halts: h.halts, alerts: h.alerts, paper: h.paper, exec: h.exec, primary: h.primary, check: h.check}
	if err := a.register(h.sched); err != nil {
		t.Fatal(err)
	}

	q := func(sym, n string) holdings.Holding {
		return holdings.Holding{Symbol: sym, Quantity: money.MustParseQuantity(n), AverageCost: money.MustParseMoney("10.00"), Opened: day(t, "2026-11-10")}
	}
	if _, _, err := holdings.Record(ctx, s, holdings.Snapshot{Source: holdings.SourceImport, AsOf: now.Add(-time.Hour),
		Holdings: []holdings.Holding{q("AAA", "40"), q("BBB", "40"), q("CCC", "40"), q("DDD", "40"), q("HHH", "49")},
		Cash:     money.MustParseMoney("110.00")}); err != nil {
		t.Fatal(err)
	}
	h.tx(func(tx *sql.Tx) error {
		bk, err := holdings.ReadBook(ctx, tx)
		if err != nil {
			return err
		}
		for _, sym := range []string{"AAA", "BBB", "CCC", "DDD"} {
			err = errors.Join(err, bk.Assign("test-over", sym, money.MustParseQuantity("40")))
		}
		err = errors.Join(err, bk.Assign("test-hold", "HHH", money.MustParseQuantity("49")),
			bk.MoveCash(holdings.Unassigned, "test-over", money.MustParseMoney("100.00")),
			bk.MoveCash(holdings.Unassigned, "test-hold", money.MustParseMoney("10.00")), bk.WriteMoves(ctx, tx))
		for _, def := range h.strategy.Strategies {
			err = errors.Join(err, limits.RecordChange(ctx, tx, now, books.Setting{Strategy: def.Name, Kind: books.KindCapital}.Name(),
				"", "1000.00", limits.NAS))
		}
		return err
	})
	return h
}

func (h *rbHarness) bar(sym, date, price string) {
	b := pricestest.Bar(sym, date, price, price, price, price, 1000)
	h.primary.Add(b)
	h.check.Add(b)
}

func (h *rbHarness) tx(f func(*sql.Tx) error) {
	h.t.Helper()
	tx, err := h.store.Writer().Begin()
	if err != nil {
		h.t.Fatal(err)
	}
	if err := errors.Join(f(tx), tx.Commit()); err != nil {
		h.t.Fatal(err)
	}
}

// evening runs the date's after-close work.
func (h *rbHarness) evening(date string) { h.t.Helper(); h.runAt(h.t, at(h.t, date, 16, 30)) }

// morning sends the date's orders.
func (h *rbHarness) morning(date string) {
	h.t.Helper()
	h.clock.Set(at(h.t, date, 9, 35))
	if _, err := h.exec.Send(context.Background(), day(h.t, date)); err != nil {
		h.t.Fatal(err)
	}
}

func (h *rbHarness) start(date string) (rebalance.Plan, rebalance.Status) {
	h.t.Helper()
	h.clock.Set(at(h.t, date, 20, 0))
	p, err := rebalance.Make(context.Background(), h.store.Reader(), h.strategy, config.ModePaper, h.clock.Now())
	if err != nil {
		h.t.Fatal(err)
	}
	st, err := rebalance.Start(context.Background(), h.store, h.strategy, p, h.clock.Now())
	if err != nil {
		h.t.Fatal(err)
	}
	return p, st
}

func (h *rbHarness) cash(strategy string) string {
	h.t.Helper()
	b, err := holdings.CurrentBooks(context.Background(), h.store.Reader())
	if err != nil {
		h.t.Fatal(err)
	}
	return b.CashOf(strategy).String()
}

// held is the strategy's shares of each stock it holds.
func (h *rbHarness) held(strategy string) string {
	h.t.Helper()
	b, err := holdings.CurrentBooks(context.Background(), h.store.Reader())
	if err != nil {
		h.t.Fatal(err)
	}
	var out []string
	for _, x := range b.Holdings(strategy) {
		out = append(out, x.Symbol+" "+x.Quantity.String())
	}
	return strings.Join(out, ", ")
}

// made lists the orders that are not protective stops: strategy, symbol, kind,
// shares and state.
func (h *rbHarness) made(date string) string {
	h.t.Helper()
	return strings.Join(h.strings(h.t, `SELECT strategy || ' ' || symbol || ' ' || kind || ' ' || quantity || ' ' || state
		FROM orders WHERE trading_date = ? AND kind <> 'stop_sell' ORDER BY id`, date), "\n")
}

func (h *rbHarness) outcome() string {
	h.t.Helper()
	return strings.Join(h.strings(h.t, `SELECT coalesce(outcome, 'open') FROM rebalances ORDER BY id`), "|")
}

// eq compares one step's result.
func (h *rbHarness) eq(what, got, want string) {
	h.t.Helper()
	if got != want {
		h.t.Errorf("%s:\n got %q\nwant %q", what, got, want)
	}
}

// A whole rebalance: free cash first, then a part of every holding within the
// daily order limit, each evening's proceeds moved across, then one top-up of
// what the buy-and-hold strategy owns.
func TestARebalanceRunsToItsEnd(t *testing.T) {
	h := newRB(t)
	h.evening("2026-11-16")
	p, _ := h.start("2026-11-16")
	// 2200.00 in all, so 1100.00 each. test-over gives 600.00: its 100.00 of
	// cash, and 500.00 from 12.5 of each of its four stocks.
	over, hold := p.Lines[0], p.Lines[1]
	h.eq("amounts", over.Amount.String()+" "+over.Now.String()+" "+hold.Amount.String(), "-600.00 100.00 600.00")
	for _, s := range over.Sells {
		h.eq("sell of "+s.Symbol, s.Shares.String(), "12.5")
	}
	h.eq("cash at the start", h.cash("test-over")+" "+h.cash("test-hold"), "0.00 110.00")

	h.evening("2026-11-17")
	h.eq("the first evening's sells", h.made("2026-11-18"), "test-over AAA trim 12.5 awaiting_approval\n"+
		"test-over BBB trim 12.5 awaiting_approval\ntest-over CCC trim 12.5 awaiting_approval")
	h.morning("2026-11-18")
	h.evening("2026-11-18")
	h.eq("the first sells", h.made("2026-11-18"), "test-over AAA trim 12.5 filled\ntest-over BBB trim 12.5 filled\ntest-over CCC trim 12.5 filled")
	h.eq("cash after them", h.cash("test-over")+" "+h.cash("test-hold"), "0.00 485.00")
	h.eq("the second evening's sells", h.made("2026-11-19"), "test-over DDD trim 12.5 awaiting_approval")
	h.eq("under way", h.outcome(), "open")
	h.morning("2026-11-19")
	h.evening("2026-11-19")
	h.eq("cash once all is sold", h.cash("test-over")+" "+h.cash("test-hold"), "0.00 610.00")
	// 98% of 1100.00 at a limit of 10.10 is 106.732673 shares, 57.732673 more.
	h.eq("the top-up", h.made("2026-11-20"), "test-hold HHH add 57.732673 awaiting_approval")
	h.morning("2026-11-20")
	h.evening("2026-11-20")
	h.eq("shares at the end", h.held("test-over")+"; "+h.held("test-hold"), "AAA 27.5, BBB 27.5, CCC 27.5, DDD 27.5; HHH 106.732673")
	h.eq("outcome", h.outcome(), "finished")
	h.evening("2026-11-23")
	h.eq("nothing more is ordered", h.made("2026-11-24"), "")

	// The capital given is as it was, so fund-books has nothing to undo.
	ctx, q := context.Background(), h.store.Reader()
	given, err := books.ReadGiven(ctx, q, h.strategy)
	if err != nil {
		t.Fatal(err)
	}
	b, err := holdings.CurrentBooks(ctx, q)
	if err != nil {
		t.Fatal(err)
	}
	moves, err := books.Plan(b, h.strategy, given)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range moves {
		if m.Moved() {
			t.Errorf("fund-books would move %s's cash from %s to %s", m.Strategy, m.Before, m.After)
		}
	}
	// Giving 600.00 of 1700.00 away is no loss, and taking it is no gain.
	h.eq("pauses", strings.Join(h.strings(t, `SELECT strategy FROM strategy_pauses`), "|"), "")
	h.eq("peak", strings.Join(h.strings(t, `SELECT CAST(round(CAST(value AS REAL), 2) AS TEXT) FROM book_peaks WHERE strategy = 'test-over'`), "|"), "1100.0")
	capital, err := books.ReadCapitalMoves(ctx, q)
	if err != nil {
		t.Fatal(err)
	}
	h.eq("money put in by the rebalance", capital.Into("test-over", nil).String()+" "+capital.Into("test-hold", nil).String()+" "+
		capital.Into(holdings.Unassigned, func(m books.CapitalMove) bool { return !m.First }).String(), "-600.00 600.00 0.00")
}

// An order you decline is asked for again the next evening, and stopping ends
// it: what has moved stays, and what is not sent is declined.
func TestDeclinedRebalanceSellsComeBackUntilYouStop(t *testing.T) {
	h := newRB(t)
	ctx := context.Background()
	h.evening("2026-11-16")
	h.start("2026-11-16")
	h.evening("2026-11-17")
	// Nobody sends them, so they expire at the close.
	h.evening("2026-11-18")
	if got := h.made("2026-11-18"); strings.Count(got, "declined") != 3 {
		t.Errorf("the unsent sells: %q, want three declined", got)
	}
	if got := h.made("2026-11-19"); strings.Count(got, "trim 12.5 awaiting_approval") != 3 {
		t.Errorf("the next evening's sells: %q, want three again", got)
	}
	st, n, err := rebalance.Stop(ctx, h.store, h.clock.Now())
	if err != nil || n != 3 || st.Open() {
		t.Fatalf("Stop = %+v, %d declined, %v", st, n, err)
	}
	h.eq("outcome", h.outcome(), rebalance.Stopped)
	h.evening("2026-11-19")
	h.eq("cash stays where it is", h.cash("test-over")+" "+h.cash("test-hold"), "0.00 110.00")
	h.eq("no more sells", h.made("2026-11-20"), "")
	if _, err := rebalance.Current(ctx, h.store.Reader()); !errors.Is(err, rebalance.ErrNone) {
		t.Errorf("Current = %v, want ErrNone", err)
	}
}

// Cash a buy may still spend is not free to give away, and the buy still
// fills.
func TestARebalanceLeavesCashForBuysAlreadyOrdered(t *testing.T) {
	h := newRB(t)
	// A buy of 5 shares at 10.10 waits for tomorrow: 50.50 of the 100.00.
	h.evening("2026-11-16")
	price := money.MustParsePrice("10.10")
	h.tx(func(tx *sql.Tx) error {
		o, _, err := orders.Create(context.Background(), tx, orders.New{Strategy: "test-over", Symbol: "AAA", Date: day(t, "2026-11-17"),
			Kind: "add", Quantity: money.MustParseQuantity("5"), Price: &price, Reason: "made up", StrategyHash: h.strategy.Hash, Hand: "x"},
			orders.Operator, h.clock.Now())
		if err != nil {
			return err
		}
		_, err = orders.Move(context.Background(), tx, o.ID, orders.Change{To: orders.AwaitingApproval, Actor: orders.Risk, Reason: "made up", At: h.clock.Now()})
		return err
	})
	p, _ := h.start("2026-11-16")
	h.eq("free cash moved", p.Lines[0].Now.String(), "49.50")
	h.eq("cash kept for the buy", h.cash("test-over"), "50.50")
}

// A rebalance that outlives its days ends with what it has moved.
func TestARebalanceRunsOutOfTime(t *testing.T) {
	h := newRB(t)
	h.evening("2026-11-16")
	h.start("2026-11-16")
	st, err := rebalance.Continue(context.Background(), h.store, h.strategy, config.ModePaper, h.clock.Now().AddDate(0, 0, rebalance.SellDays))
	if err != nil || st.MovedAt.IsZero() || !st.Open() {
		t.Fatalf("after %d days: %+v, %v; want the selling over and the top-up left", rebalance.SellDays, st, err)
	}
	st, err = rebalance.Continue(context.Background(), h.store, h.strategy, config.ModePaper,
		h.clock.Now().AddDate(0, 0, rebalance.SellDays+rebalance.TopUpDays))
	if err != nil || st.Open() {
		t.Fatalf("after the top-up's days: %+v, %v; want it ended", st, err)
	}
}

// A rebalance started on paper never carries on with real money.
func TestARebalanceEndsWhenTheModeChanges(t *testing.T) {
	h := newRB(t)
	h.evening("2026-11-16")
	h.start("2026-11-16")
	st, err := rebalance.Continue(context.Background(), h.store, h.strategy, config.ModeLive, h.clock.Now())
	if err != nil || st.Outcome != "the trading mode changed from paper to live" || len(st.Moves) != 0 {
		t.Errorf("in live mode: %+v, %v; want it ended and nothing moved", st, err)
	}
}

// command runs "sherwood rebalance" on the harness's database.
func (h *rbHarness) command(stdin string, args ...string) string {
	h.t.Helper()
	f := writeExamples(h.t, func(s string) string {
		_, rest, _ := strings.Cut(s, "database_path: ")
		old, _, _ := strings.Cut(rest, "\n")
		return strings.Replace(s, old, h.database, 1)
	}, func(string) string { return rbFile(h.t) })
	var out bytes.Buffer
	err := run(context.Background(), env{args: append(append([]string{rebalanceCommand}, args...), "-settings", f.settings, "-strategy", f.strategy),
		getenv: func(string) string { return "" }, stdin: strings.NewReader(stdin), stdout: &out, stderr: &bytes.Buffer{},
		clock: h.clock, helperCommand: []string{"/nonexistent/helper"}})
	if err != nil {
		h.t.Fatal(err)
	}
	return out.String()
}

// The command shows the plan and moves nothing without a yes; while a
// rebalance is under way it says how far it has got; -stop ends it.
func TestTheRebalanceCommand(t *testing.T) {
	h := newRB(t)
	h.evening("2026-11-16")
	has := func(out string, want ...string) {
		t.Helper()
		for _, w := range want {
			if !strings.Contains(out, w) {
				t.Errorf("output lacks %q:\n%s", w, out)
			}
		}
	}
	has(h.command("no\n"), "The strategies are worth 2200.00 together",
		"test-over: worth 1700.00 (77.3%), its share is 1100.00. Gives 600.00: 100.00 of free cash now, the rest by selling:",
		"  12.5 of 40 AAA, about 125.00", "test-hold: worth 500.00 (22.7%), its share is 1100.00. Takes 600.00.", "Nothing was moved.")
	h.eq("nothing started", h.outcome(), "")
	has(h.command("yes\n"), "Started. Moved 100.00 of free cash now", "No order was sent")
	has(h.command(""), "100.00 of 600.00 has moved.", "test-over: has given 100.00 of 600.00. Still to sell: 12.5 AAA, 12.5 BBB, 12.5 CCC, 12.5 DDD.")
	has(h.command("no\n", "-stop"), "It carries on.")
	has(h.command("yes\n", "-stop"), "Stopped. Orders declined: 0.")
	has(h.command("", "-stop"), "nothing to stop")
}

// A plan is refused, with the reason, when a book cannot be valued or has not
// been given its capital, and unequal capital gives unequal shares.
func TestARebalancePlanNeedsPricesAndCapital(t *testing.T) {
	h := newRB(t)
	ctx, q := context.Background(), h.store.Reader()
	refused := func(file *config.Strategy, now time.Time, want string) {
		t.Helper()
		if _, err := rebalance.Make(ctx, q, file, config.ModePaper, now); !errors.Is(err, rebalance.ErrRefused) || !strings.Contains(err.Error(), want) {
			t.Errorf("Make = %v, want a refusal saying %q", err, want)
		}
	}
	refused(h.strategy, h.clock.Now(), "no checked price in the last 7 days")
	h.evening("2026-11-16")
	refused(h.strategy, h.clock.Now().AddDate(0, 0, 9), "no checked price in the last 7 days")

	uneven := *h.strategy
	uneven.Strategies = append([]config.StrategyDef(nil), h.strategy.Strategies...)
	uneven.Strategies[0].Capital = money.MustParseMoney("3000.00")
	p, err := rebalance.Make(ctx, q, &uneven, config.ModePaper, h.clock.Now())
	if err != nil {
		t.Fatal(err)
	}
	h.eq("targets at 3 to 1", p.Lines[0].Target.String()+" "+p.Lines[1].Target.String(), "1650.00 550.00")
	h.eq("amounts at 3 to 1", p.Lines[0].Amount.String()+" "+p.Lines[1].Amount.String(), "-50.00 50.00")
	h.eq("free cash covers it", p.Lines[0].Now.String(), "50.00")
	if len(p.Lines[0].Sells) != 0 {
		t.Errorf("sells %+v, want none", p.Lines[0].Sells)
	}

	fresh := uneven
	fresh.Strategies = append(fresh.Strategies, config.StrategyDef{Name: "test-new", Capital: money.MustParseMoney("10.00")})
	refused(&fresh, h.clock.Now(), "test-new has not been given its capital yet")

	// In live mode a strategy kept on paper has no real money to move.
	fresh.Strategies[2].PaperOnly = true
	p, err = rebalance.Make(ctx, q, &fresh, config.ModeLive, h.clock.Now())
	if err != nil || len(p.Lines) != 2 || strings.Join(p.LeftOut, "|") != "test-new" {
		t.Errorf("live plan %+v, %v; want test-new left out", p, err)
	}

	// A plan the books have moved on from is not carried out.
	p, err = rebalance.Make(ctx, q, h.strategy, config.ModePaper, h.clock.Now())
	if err != nil {
		t.Fatal(err)
	}
	h.tx(func(tx *sql.Tx) error {
		return books.Transfer(ctx, tx, []books.Shift{{Strategy: "test-over", Amount: money.MustParseMoney("-20.00")},
			{Strategy: "test-hold", Amount: money.MustParseMoney("20.00")}}, h.clock.Now())
	})
	if _, err := rebalance.Start(ctx, h.store, h.strategy, p, h.clock.Now()); !errors.Is(err, rebalance.ErrChanged) {
		t.Errorf("Start = %v, want ErrChanged", err)
	}
}

// Only one rebalance runs at a time, and a transfer that makes or loses money
// is refused.
func TestOnlyOneRebalanceAndNoMoneyMade(t *testing.T) {
	h := newRB(t)
	h.evening("2026-11-16")
	p, _ := h.start("2026-11-16")
	if _, err := rebalance.Start(context.Background(), h.store, h.strategy, p, h.clock.Now()); !errors.Is(err, rebalance.ErrOpen) {
		t.Errorf("a second Start = %v, want ErrOpen", err)
	}
	h.tx(func(tx *sql.Tx) error {
		if err := books.Transfer(context.Background(), tx, []books.Shift{{Strategy: "test-hold", Amount: money.MustParseMoney("5.00")}},
			h.clock.Now()); !errors.Is(err, books.ErrUneven) {
			t.Errorf("an uneven transfer = %v, want ErrUneven", err)
		}
		return nil
	})
}
