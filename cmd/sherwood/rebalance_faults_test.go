package main

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/alexherrero/sherwood/internal/clock"
	"github.com/alexherrero/sherwood/internal/config"
	"github.com/alexherrero/sherwood/internal/holdings"
	"github.com/alexherrero/sherwood/internal/logging/loggingtest"
	"github.com/alexherrero/sherwood/internal/money"
	"github.com/alexherrero/sherwood/internal/orders"
	"github.com/alexherrero/sherwood/internal/prices"
	"github.com/alexherrero/sherwood/internal/prices/pricestest"
	"github.com/alexherrero/sherwood/internal/proposal"
	"github.com/alexherrero/sherwood/internal/rebalance"
	"github.com/alexherrero/sherwood/internal/scheduler"
)

// What can go wrong while a rebalance is under way: late fills, partial
// fills, retries, stops, whole shares, and a file or a mind that changes.
// Every strategy, symbol, price and amount here is made up.

func (h *rbHarness) ohlc(sym, date, o, hi, lo, c string) {
	b := pricestest.Bar(sym, date, o, hi, lo, c, 1000)
	h.primary.Add(b)
	h.check.Add(b)
}

// live-like: no paper broker settles before the run.
func (h *rbHarness) unsettledEvening(date string) {
	h.t.Helper()
	log, _ := loggingtest.New(h.t)
	h.clock.Set(at(h.t, date, 16, 30))
	a := &afterClose{store: h.store, clock: h.clock, calendar: clock.NYSE(), log: log, strategy: h.strategy, mode: config.ModePaper,
		halts: h.halts, alerts: h.alerts, primary: h.primary, check: h.check}
	if err := a.run(context.Background(), scheduler.Run{Job: "after-close", TradingDate: day(h.t, date)}, 0); err != nil {
		h.t.Fatal(err)
	}
}

func (h *rbHarness) toTopUp() {
	h.evening("2026-11-16")
	h.start("2026-11-16")
	h.evening("2026-11-17")
	h.morning("2026-11-18")
	h.evening("2026-11-18")
	h.morning("2026-11-19")
	h.evening("2026-11-19")
}

func (h *rbHarness) refile(text string) {
	h.t.Helper()
	f, err := config.ParseStrategy([]byte(text))
	if err != nil {
		h.t.Fatal(err)
	}
	*h.strategy = *f
}

// A sell sent today whose fill is not recorded yet is not asked for again:
// that would sell the same shares twice.
func TestARebalanceWaitsForSellsWithNoFinalResult(t *testing.T) {
	h := newRB(t)
	h.evening("2026-11-16")
	h.start("2026-11-16")
	h.evening("2026-11-17")
	h.morning("2026-11-18")
	h.unsettledEvening("2026-11-18")
	// The reconciliation at the end of the run finds them filled.
	bars, err := prices.UsableBars(context.Background(), h.store.Reader(), day(t, "2026-11-18"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.paper.Settle(context.Background(), day(t, "2026-11-18"), bars); err != nil {
		t.Fatal(err)
	}
	h.morning("2026-11-19")
	h.evening("2026-11-19")
	h.evening("2026-11-20")
	h.eq("held", h.held("test-over"), "AAA 27.5, BBB 27.5, CCC 27.5, DDD 27.5")
}

// Real money never moves into a strategy that has since been kept on paper.
func TestARebalanceEndsWhenAStrategyGoesToPaper(t *testing.T) {
	h := newRB(t)
	ctx := context.Background()
	h.evening("2026-11-16")
	price := money.MustParsePrice("10.10")
	var id int64
	h.tx(func(tx *sql.Tx) error {
		o, _, err := orders.Create(ctx, tx, orders.New{Strategy: "test-over", Symbol: "AAA", Date: day(t, "2026-11-17"),
			Kind: "add", Quantity: money.MustParseQuantity("5"), Price: &price, Reason: "made up", StrategyHash: h.strategy.Hash, Hand: "x"},
			orders.Operator, h.clock.Now())
		if err != nil {
			return err
		}
		id = o.ID
		_, err = orders.Move(ctx, tx, o.ID, orders.Change{To: orders.AwaitingApproval, Actor: orders.Risk, Reason: "made up", At: h.clock.Now()})
		return err
	})
	p, err := rebalance.Make(ctx, h.store.Reader(), h.strategy, config.ModeLive, h.clock.Now())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rebalance.Start(ctx, h.store, h.strategy, p, h.clock.Now()); err != nil {
		t.Fatal(err)
	}
	h.tx(func(tx *sql.Tx) error {
		_, err := orders.Move(ctx, tx, id, orders.Change{To: orders.Declined, Actor: orders.Operator, Reason: "no", At: h.clock.Now()})
		return err
	})
	file := *h.strategy
	file.Strategies = append([]config.StrategyDef(nil), h.strategy.Strategies...)
	file.Strategies[1].PaperOnly = true
	st, err := rebalance.Continue(ctx, h.store, &file, config.ModeLive, h.clock.Now())
	if err != nil {
		t.Fatal(err)
	}
	if len(st.Moves) != 0 || st.Open() {
		t.Errorf("live money moved into a paper_only strategy: %+v, outcome %q", st.Moves, st.Outcome)
	}
}

func TestATopUpCarriesOnAfterAPartialFill(t *testing.T) {
	h := newRB(t)
	h.toTopUp()
	h.morning("2026-11-20")
	h.clock.Set(at(t, "2026-11-20", 16, 0))
	ctx := context.Background()
	h.tx(func(tx *sql.Tx) error {
		var id int64
		if err := tx.QueryRow(`SELECT id FROM orders WHERE kind='add'`).Scan(&id); err != nil {
			return err
		}
		q, px := money.MustParseQuantity("1"), money.MustParsePrice("10.00")
		if _, _, err := orders.RecordFill(ctx, tx, id, orders.NewFill{Date: day(t, "2026-11-20"), Quantity: q, Price: px, Actor: orders.Broker, Reason: "partial", At: h.clock.Now()}); err != nil {
			return err
		}
		bk, err := holdings.ReadBook(ctx, tx)
		if err != nil {
			return err
		}
		bk.Buy("test-hold", "HHH", q, px, day(t, "2026-11-20"))
		if _, _, err := bk.Write(ctx, tx, holdings.SourceFills, h.clock.Now()); err != nil {
			return err
		}
		_, err = orders.Move(ctx, tx, id, orders.Change{To: orders.Cancelled, Actor: orders.Broker, Reason: "day order ended", At: h.clock.Now()})
		return err
	})
	h.evening("2026-11-20")
	h.eq("the rest is asked for", h.made("2026-11-23"), "test-hold HHH add 56.732673 awaiting_approval")
	h.eq("outcome", h.outcome(), "open")
}

func TestATopUpOverTheLargestOrderTakesSeveralEvenings(t *testing.T) {
	h := newRB(t)
	h.refile(strings.Replace(rbFile(t), "max_holdings: 1\n", "max_holdings: 1\n      max_order_value: \"130.00\"\n", 1))
	h.toTopUp()
	h.morning("2026-11-20")
	h.evening("2026-11-20")
	h.eq("the next 130.00", h.made("2026-11-23"), "test-hold HHH add 12.871287 awaiting_approval")
	for _, d := range []string{"2026-11-23", "2026-11-24", "2026-11-25", "2026-11-27"} {
		h.morning(d)
		h.evening(d)
	}
	h.eq("after its 7 days", h.outcome(), "7 days passed before every strategy had topped up what it holds")
}

// You stop it after the evening run has read it and before the orders are
// made.
func TestARebalanceStoppedDuringTheRunMakesNoOrders(t *testing.T) {
	h := newRB(t)
	ctx, q := context.Background(), h.store.Reader()
	h.evening("2026-11-16")
	h.evening("2026-11-17")
	h.start("2026-11-17")
	st, err := rebalance.Current(ctx, q)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := rebalance.Stop(ctx, h.store, h.clock.Now()); err != nil {
		t.Fatal(err)
	}
	log, _ := loggingtest.New(t)
	prop, err := (&afterClose{store: h.store, clock: h.clock, calendar: clock.NYSE(), strategy: h.strategy, mode: config.ModePaper,
		halts: h.halts, alerts: h.alerts}).proposer(log)
	if err != nil {
		t.Fatal(err)
	}
	set, err := holdings.Current(ctx, q)
	if err != nil {
		t.Fatal(err)
	}
	cash, err := holdings.LatestCash(ctx, q)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := prop.Propose(ctx, proposal.Day{Date: day(t, "2026-11-17"), Holdings: set, Cash: &cash, Rebalance: &st}); err != nil {
		t.Fatal(err)
	}
	h.eq("orders after the stop", h.made("2026-11-18"), "")
	// The run then has nothing to end, which is no failure.
	if _, err := rebalance.Finish(ctx, h.store, h.strategy, st.ID, h.clock.Now()); !errors.Is(err, rebalance.ErrNone) {
		t.Errorf("Finish = %v, want ErrNone", err)
	}
	h.eq("outcome", h.outcome(), rebalance.Stopped)
}

func TestATopUpNeverBuysWhatAStopSells(t *testing.T) {
	h := newRB(t)
	text := strings.Replace(rbFile(t), "capital: \"1000.00\"", "capital: \"3000.00\"", 1)
	text = strings.Replace(text, "          share: 0.98\n", "          share: 0.98\n      - type: trailing_stop\n        settings:\n          distance: 0.05\n", 1)
	h.refile(text)
	h.ohlc("HHH", "2026-11-17", "10.00", "10.00", "9.40", "9.40")
	h.ohlc("HHH", "2026-11-18", "9.40", "9.45", "9.30", "9.40")
	h.evening("2026-11-16")
	h.start("2026-11-16")
	h.evening("2026-11-17")
	h.morning("2026-11-18")
	h.evening("2026-11-18")
	h.eq("HHH fills on one day", strings.Join(h.strings(t, `SELECT o.side||' '||f.trading_date||' '||f.quantity FROM fills f JOIN orders o ON o.id=f.order_id WHERE o.symbol='HHH'`), "; "), "sell 2026-11-18 49")
}

func TestARetryAsksForNothingTwice(t *testing.T) {
	h := newRB(t)
	h.evening("2026-11-16")
	h.start("2026-11-16")
	h.evening("2026-11-17")
	h.morning("2026-11-18")
	h.evening("2026-11-18")
	was := h.made("2026-11-19")
	h.unsettledEvening("2026-11-18")
	h.eq("retry", h.made("2026-11-19"), was)
	h.morning("2026-11-19")
	h.evening("2026-11-19")
	was = h.made("2026-11-20")
	h.unsettledEvening("2026-11-19")
	h.eq("retry top-up", h.made("2026-11-20"), was)
	h.eq("open", h.outcome(), "open")
}

// The first attempt's closing reconciliation records a fill, then fails. The
// retry sees the money it brought in.
func TestARetrySizesTheTopUpFromTheNewestBooks(t *testing.T) {
	h := newRB(t)
	ctx := context.Background()
	h.evening("2026-11-16")
	h.start("2026-11-16")
	h.evening("2026-11-17")
	h.morning("2026-11-18")
	h.evening("2026-11-18")
	h.morning("2026-11-19")
	h.clock.Set(at(t, "2026-11-19", 16, 31))
	h.tx(func(tx *sql.Tx) error {
		var id int64
		if err := tx.QueryRow(`SELECT id FROM orders WHERE symbol='DDD' AND kind='trim'`).Scan(&id); err != nil {
			return err
		}
		q, px := money.MustParseQuantity("12.5"), money.MustParsePrice("10.00")
		c := money.MustParseMoney("10.00")
		if _, _, err := orders.RecordFill(ctx, tx, id, orders.NewFill{Date: day(t, "2026-11-19"), Quantity: q, Price: px, Actor: orders.Reconciliation, Reason: "found filled", At: h.clock.Now(), Cost: &c}); err != nil {
			return err
		}
		bk, err := holdings.ReadBook(ctx, tx)
		if err != nil {
			return err
		}
		if err := bk.Sell("test-over", "DDD", q, px); err != nil {
			return err
		}
		_, _, err = bk.Write(ctx, tx, holdings.SourceFills, h.clock.Now())
		return err
	})
	log, _ := loggingtest.New(t)
	h.clock.Set(at(t, "2026-11-19", 18, 0))
	a := &afterClose{store: h.store, clock: h.clock, calendar: clock.NYSE(), log: log, strategy: h.strategy, mode: config.ModePaper,
		halts: h.halts, alerts: h.alerts, primary: h.primary, check: h.check}
	if err := a.run(ctx, scheduler.Run{Job: "after-close-retry-1", TradingDate: day(t, "2026-11-19")}, 1); err != nil {
		t.Fatal(err)
	}
	h.eq("top-up", h.made("2026-11-20"), "test-hold HHH add 57.732673 awaiting_approval")
	h.morning("2026-11-20")
	h.evening("2026-11-20")
}

// With whole shares, a sell that fills above its close can leave less to move
// than one share brings in. The selling is then over, and the top-up goes on.
func TestARebalanceInWholeSharesDoesNotStall(t *testing.T) {
	h := newRB(t)
	h.strategy.Limits.FractionalShares = false
	h.ohlc("AAA", "2026-11-18", "10.50", "10.50", "10.00", "10.00")
	h.evening("2026-11-16")
	h.start("2026-11-16")
	for _, d := range []string{"2026-11-17", "2026-11-18", "2026-11-19", "2026-11-20", "2026-11-23"} {
		h.morning(d)
		h.evening(d)
	}
	h.eq("the top-up", h.made("2026-11-23"), "test-hold HHH add 55 filled")
	h.eq("outcome", h.outcome(), "it moved 576.00 of the 580.00 planned; the rest could not be sold within the strategies' limits, or in 14 days")
}

// A share that costs more than the largest order can never be sold, so the
// rebalance ends and says so.
func TestARebalanceEndsWhenAShareIsOverTheLargestOrder(t *testing.T) {
	h := newRB(t)
	h.refile(strings.Replace(rbFile(t), "max_holdings: 20\n", "max_holdings: 20\n      max_order_value: \"5.00\"\n", 1))
	h.strategy.Limits.FractionalShares = false
	h.evening("2026-11-16")
	h.start("2026-11-16")
	h.evening("2026-11-17")
	h.eq("no sells", h.made("2026-11-18"), "")
	for _, d := range []string{"2026-11-18", "2026-11-19"} {
		h.morning(d)
		h.evening(d)
	}
	h.eq("the free cash is used", h.made("2026-11-19"), "test-hold HHH add 9 filled")
	h.eq("outcome", h.outcome(), "it moved 100.00 of the 580.00 planned; the rest could not be sold within the strategies' limits, or in 14 days")
}

// A stop that sells a stock the rebalance was selling too leaves no halt and
// no second sell.
func TestAStopDuringARebalance(t *testing.T) {
	h := newRB(t)
	h.evening("2026-11-16")
	h.start("2026-11-16")
	h.ohlc("AAA", "2026-11-17", "10.00", "10.00", "8.50", "8.50")
	h.ohlc("AAA", "2026-11-18", "8.50", "8.50", "8.00", "8.00")
	h.ohlc("BBB", "2026-11-18", "10.00", "10.00", "8.00", "8.00")
	for _, d := range []string{"2026-11-17", "2026-11-18", "2026-11-19", "2026-11-20"} {
		h.morning(d)
		h.evening(d)
	}
	h.eq("shares", h.held("test-over")+"; "+h.held("test-hold"), "CCC 38.5, DDD 40; HHH 106.732673")
	h.eq("outcome", h.outcome(), "finished")
	h.eq("halts", strings.Join(h.strings(t, `SELECT cause FROM halts`), "|"), "")
}

// attempt is one try at the evening run, which may come after another.
func (h *rbHarness) attempt(date string, hour int) error {
	log, _ := loggingtest.New(h.t)
	h.clock.Set(at(h.t, date, hour, 0))
	a := &afterClose{store: h.store, clock: h.clock, calendar: clock.NYSE(), log: log, strategy: h.strategy, mode: config.ModePaper,
		halts: h.halts, alerts: h.alerts, primary: h.primary, check: h.check, paper: h.paper, exec: h.exec}
	return a.run(context.Background(), scheduler.Run{Job: "after-close-retry-1", TradingDate: day(h.t, date)}, 1)
}

// The strategy's own buy asks for more than its cash, so the risk check
// refuses it every evening. That must not end the rebalance with the money idle.
func TestABlockedBuyDoesNotKeepCashFromTheTopUp(t *testing.T) {
	h := newRB(t)
	text := strings.Replace(rbFile(t), "stocks: [HHH]", "stocks: [HHH, III]", 1)
	text = strings.Replace(text, "max_holdings: 1\n", "max_holdings: 2\n", 1)
	text = strings.Replace(text, "share: 0.98", "share: 0.60", 1)
	h.refile(text)
	for d := day(t, "2026-11-02"); d.Month() == time.November; d = d.AddDate(0, 0, 1) {
		if open, _ := clock.NYSE().IsTradingDay(d); open {
			h.bar("III", d.Format(clock.DateLayout), "10.00")
		}
	}
	h.toTopUp()
	for _, d := range []string{"2026-11-20", "2026-11-23"} {
		h.morning(d)
		h.evening(d)
	}
	if got := h.made("2026-11-20"); !strings.Contains(got, "test-hold III buy 65.346534 blocked") || !strings.Contains(got, "test-hold HHH add 16.346534 filled") {
		t.Errorf("orders %q, want III's buy blocked and HHH topped up", got)
	}
	h.eq("outcome", h.outcome(), "finished")
}

// Two held stocks, the strategy's own cash beside the rebalance's, and a
// second attempt on the same evening.
func TestARetrySpendsNoMoreThanTheRebalanceBrought(t *testing.T) {
	h := newRB(t)
	text := strings.Replace(rbFile(t), "stocks: [HHH]", "stocks: [HHH, III]", 1)
	text = strings.Replace(text, "max_holdings: 1\n", "max_holdings: 2\n", 1)
	text = strings.Replace(text, "share: 0.98", "share: 0.49", 1)
	h.refile(text)
	ctx := context.Background()
	for d := day(t, "2026-11-02"); d.Month() == time.November; d = d.AddDate(0, 0, 1) {
		if open, _ := clock.NYSE().IsTradingDay(d); open {
			h.bar("III", d.Format(clock.DateLayout), "10.00")
		}
	}
	// test-hold: 10 HHH, 10 III and 300.00 of its own cash, 500.00 in all.
	h.clock.Set(at(t, "2026-11-16", 9, 30))
	h.tx(func(tx *sql.Tx) error {
		bk, err := holdings.ReadBook(ctx, tx)
		if err != nil {
			return err
		}
		if err := bk.Sell("test-hold", "HHH", money.MustParseQuantity("39"), money.MustParsePrice("10.00")); err != nil {
			return err
		}
		bk.Buy("test-hold", "III", money.MustParseQuantity("10"), money.MustParsePrice("10.00"), day(t, "2026-11-16"))
		_, _, err = bk.Write(ctx, tx, holdings.SourceFills, h.clock.Now())
		return err
	})
	h.strategy.Strategies[0].Capital = money.MustParseMoney("3000.00") // 50.00 moves
	h.evening("2026-11-16")
	p, _ := h.start("2026-11-16")
	brought := p.Lines[1].Amount
	sum := func() money.Money {
		var total money.Money
		for _, s := range h.strings(t, `SELECT quantity||' '||price FROM orders WHERE kind='add'`) {
			q, px, _ := strings.Cut(s, " ")
			total = total.Add(money.MustParsePrice(px).Mul(money.MustParseQuantity(q)))
		}
		return total
	}
	if err := h.attempt("2026-11-17", 17); err != nil {
		t.Fatal(err)
	}
	if err := h.attempt("2026-11-17", 18); err != nil {
		t.Fatal(err)
	}
	if sum().Cmp(brought) > 0 {
		t.Errorf("top-ups of %s, but the rebalance brought %s", sum(), brought)
	}
}

// A resting stop fills in the last minutes of the day and the price comes
// back. The fill is recorded only after the top-up is proposed.
func TestATopUpIsNotSentForAStockTheStopHasSold(t *testing.T) {
	h := newRB(t)
	text := strings.Replace(rbFile(t), "capital: \"1000.00\"", "capital: \"3000.00\"", 1)
	text = strings.Replace(text, "          share: 0.98\n", "          share: 0.98\n      - type: trailing_stop\n        settings:\n          distance: 0.05\n", 1)
	h.refile(text)
	h.ohlc("HHH", "2026-11-17", "10.00", "10.00", "9.40", "9.90")
	h.ohlc("HHH", "2026-11-18", "9.90", "9.90", "9.90", "9.90")
	h.evening("2026-11-16")
	h.start("2026-11-16")
	h.morning("2026-11-17") // places the resting stop
	h.unsettledEvening("2026-11-17")
	bars, err := prices.UsableBars(context.Background(), h.store.Reader(), day(t, "2026-11-17"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.paper.Settle(context.Background(), day(t, "2026-11-17"), bars); err != nil {
		t.Fatal(err)
	}
	h.morning("2026-11-18")
	h.eq("the top-up", h.made("2026-11-18"), "test-hold HHH add 4.42 blocked")
	h.evening("2026-11-18")
	h.eq("held after the stop sold it all", h.held("test-hold"), "")
}

// Sells made and approved on paper must not go out with real money when you
// switch to live before the morning. Starting sherwood ends the rebalance and
// declines them, and you cannot take that decline back.
func TestStartingInLiveModeDeclinesAPaperRebalancesOrders(t *testing.T) {
	h := newRB(t)
	ctx := context.Background()
	h.evening("2026-11-16")
	h.start("2026-11-16")
	h.evening("2026-11-17")
	h.tx(func(tx *sql.Tx) error {
		_, err := orders.Move(ctx, tx, orderOf(t, tx, "AAA"), orders.Change{To: orders.Approved, Actor: orders.Operator, Reason: "yes", At: h.clock.Now()})
		return err
	})
	if why, err := rebalance.Fit(ctx, h.store, h.strategy, config.ModePaper, h.clock.Now()); err != nil || why != "" {
		t.Fatalf("Fit in paper mode = %q, %v; want it left alone", why, err)
	}
	why, err := rebalance.Fit(ctx, h.store, h.strategy, config.ModeLive, h.clock.Now())
	if err != nil || why != "the trading mode changed from paper to live" {
		t.Fatalf("Fit in live mode = %q, %v", why, err)
	}
	h.eq("its orders", h.made("2026-11-18"), "test-over AAA trim 12.5 declined\ntest-over BBB trim 12.5 declined\ntest-over CCC trim 12.5 declined")
	h.eq("who declined them", strings.Join(h.strings(t, `SELECT DISTINCT actor FROM order_history WHERE to_state = 'declined'`), "|"), "proposer")
	h.eq("outcome", h.outcome(), why)
	if why, err := rebalance.Fit(ctx, h.store, h.strategy, config.ModeLive, h.clock.Now()); err != nil || why != "" {
		t.Errorf("Fit with none under way = %q, %v", why, err)
	}
}

func orderOf(t *testing.T, tx *sql.Tx, symbol string) int64 {
	t.Helper()
	var id int64
	if err := tx.QueryRow(`SELECT id FROM orders WHERE symbol = ? AND kind = 'trim'`, symbol).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}
