package main

import (
	"context"
	"database/sql"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alexherrero/sherwood/internal/broker"
	"github.com/alexherrero/sherwood/internal/broker/brokertest"
	"github.com/alexherrero/sherwood/internal/clock"
	"github.com/alexherrero/sherwood/internal/config"
	"github.com/alexherrero/sherwood/internal/halt"
	"github.com/alexherrero/sherwood/internal/holdings"
	"github.com/alexherrero/sherwood/internal/holdings/holdingstest"
	"github.com/alexherrero/sherwood/internal/limits"
	"github.com/alexherrero/sherwood/internal/logging/loggingtest"
	"github.com/alexherrero/sherwood/internal/money"
	"github.com/alexherrero/sherwood/internal/notify/notifytest"
	"github.com/alexherrero/sherwood/internal/orders"
	"github.com/alexherrero/sherwood/internal/prices"
	"github.com/alexherrero/sherwood/internal/prices/pricestest"
	"github.com/alexherrero/sherwood/internal/scheduler"
	"github.com/alexherrero/sherwood/internal/signals"
	"github.com/alexherrero/sherwood/internal/store"
)

// These tests restart sherwood between an order's approval and its 09:35
// send. Every amount is made up, and the live broker is always the fake.

// modeHarness is one database that sherwood is started on again and again.
// Monday 23 November 2026 is the evening before, and the 24th the session.
type modeHarness struct {
	store *store.Store
	clock *clock.Fake
	// fake is the live broker, whichever start built it.
	fake *brokertest.Fake
	out  *loggingtest.Output
	// sched and tr are the newest start's.
	sched *scheduler.Scheduler
	tr    trading
}

// newModeHarness has traded for five weeks in mode from, with 10 BBB and
// 1000.00 in test-breakout's book, and is at 18:00 ET on the evening before.
func newModeHarness(t *testing.T, from config.Mode, strategy *config.Strategy) *modeHarness {
	t.Helper()
	ctx := context.Background()
	evening := at(t, "2026-11-23", 18, 0)
	began := evening.AddDate(0, 0, -35)
	s, err := store.Open(ctx, filepath.Join(t.TempDir(), "sherwood.db"), began)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	h := &modeHarness{store: s, clock: clock.NewFake(began), fake: &brokertest.Fake{Track: true,
		Positions: []broker.Position{{Symbol: "BBB", Quantity: money.MustParseQuantity("10"), AverageCost: money.MustParseMoney("10.00")}},
		Acct:      broker.Account{Cash: money.MustParseMoney("1000.00"), Value: money.MustParseMoney("1100.00")}}}
	if _, _, err := holdings.Record(ctx, s, holdings.Snapshot{Source: holdings.SourceImport, AsOf: began,
		Holdings: []holdings.Holding{{Symbol: "BBB", Quantity: money.MustParseQuantity("10"),
			AverageCost: money.MustParseMoney("10.00"), Opened: day(t, "2026-10-01")}},
		Cash: money.MustParseMoney("1000.00")}); err != nil {
		t.Fatal(err)
	}
	holdingstest.Own(t, s, "test-breakout")
	h.start(t, config.ModePaper, strategy)
	h.clock.Set(evening.Add(-time.Hour))
	h.start(t, from, strategy)
	h.confirm(t, from, strategy)

	log, _ := loggingtest.New(t)
	primary, check := pricestest.New("primary"), pricestest.New("cross")
	h.clock.Set(evening)
	f := &prices.Fetcher{Primary: primary, Check: check, Clock: h.clock, Calendar: clock.NYSE(), Store: s, Log: log, HistoryDays: 5}
	for _, date := range []string{"2026-11-20", "2026-11-23"} {
		for _, sym := range acSymbols {
			b := pricestest.Bar(sym, date, "10.00", "10.00", "10.00", "10.00", 1000)
			primary.Add(b)
			check.Add(b)
		}
	}
	for _, date := range []string{"2026-11-20", "2026-11-23"} {
		if d, err := f.FetchDay(ctx, day(t, date), prices.Stocks{Watched: acSymbols}, strategy.Limits.PriceCrossCheckTolerance); err != nil || !d.Usable {
			t.Fatalf("FetchDay(%s) = %+v, %v", date, d, err)
		}
	}
	return h
}

// start starts sherwood as run does: it records the file and the mode, then
// registers trading.
func (h *modeHarness) start(t *testing.T, mode config.Mode, strategy *config.Strategy) {
	t.Helper()
	ctx := context.Background()
	log, out := loggingtest.New(t)
	h.out = out
	if err := recordStart(ctx, h.store, strategy, mode, h.clock.Now(), log); err != nil {
		t.Fatal(err)
	}
	sw, err := halt.New(halt.Config{Store: h.store, Clock: h.clock, Notifier: &notifytest.Fake{}, Logger: log})
	if err != nil {
		t.Fatal(err)
	}
	h.sched, err = scheduler.New(scheduler.Config{Store: h.store, Clock: h.clock, Calendar: clock.NYSE(), Logger: log, CatchUpDays: 1})
	if err != nil {
		t.Fatal(err)
	}
	h.tr, err = registerTrading(ctx, env{clock: h.clock}, h.sched, mode, strategy, h.store, sw, log,
		func() (liveAdapter, error) { return h.fake, nil }, "")
	if err != nil {
		t.Fatal(err)
	}
}

// confirm confirms live mode in the app, a minute later, and starts again.
// In paper mode it does nothing.
func (h *modeHarness) confirm(t *testing.T, mode config.Mode, strategy *config.Strategy) {
	t.Helper()
	if mode != config.ModeLive {
		return
	}
	h.clock.Set(h.clock.Now().Add(time.Minute))
	if _, err := limits.ConfirmLive(context.Background(), h.store, strategy, mode, h.clock.Now()); err != nil {
		t.Fatal(err)
	}
	h.clock.Set(h.clock.Now().Add(time.Minute))
	h.start(t, mode, strategy)
	if !h.tr.live {
		t.Fatalf("live trading is not on:\n%s", h.out.String())
	}
}

// switchTo is the evening's change: a start with the new file and mode, the
// confirmation, and the second start it takes.
func (h *modeHarness) switchTo(t *testing.T, mode config.Mode, strategy *config.Strategy) {
	t.Helper()
	h.clock.Set(h.clock.Now().Add(time.Minute))
	h.start(t, mode, strategy)
	h.confirm(t, mode, strategy)
}

// order makes an order for the 24th and moves it along path, as you.
func (h *modeHarness) order(t *testing.T, strategy *config.Strategy, k signals.Kind, sym, shares, price string, path ...orders.State) orders.Order {
	t.Helper()
	ctx := context.Background()
	n := orders.New{Strategy: "test-breakout", Symbol: sym, Date: day(t, "2026-11-24"), Kind: k,
		Quantity: money.MustParseQuantity(shares), Reason: "test: made up", StrategyHash: strategy.Hash}
	if price != "" {
		v := money.MustParsePrice(price)
		n.Price = &v
	}
	var o orders.Order
	err := orders.Update(ctx, h.store, func(tx *sql.Tx) error {
		var err error
		o, _, err = orders.Create(ctx, tx, n, orders.Proposer, h.clock.Now())
		for _, to := range path {
			if err != nil {
				return err
			}
			o, err = orders.Move(ctx, tx, o.ID, orders.Change{To: to, Actor: orders.Operator, Reason: "test", At: h.clock.Now()})
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return o
}

func (h *modeHarness) get(t *testing.T, o orders.Order) orders.Order {
	t.Helper()
	got, err := orders.Get(context.Background(), h.store.Reader(), o.ID)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

// sendDay runs the morning of the 24th, the 09:35 send with it.
func (h *modeHarness) sendDay(t *testing.T) {
	t.Helper()
	for _, m := range []int{0, 35} {
		h.clock.Set(at(t, "2026-11-24", 9, m))
		if err := h.sched.RunDue(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
}

// placed is the references the live broker was sent, joined.
func (h *modeHarness) placed() string {
	var refs []string
	for _, c := range h.fake.Calls() {
		if c.Method == brokertest.Place {
			refs = append(refs, string(c.Order.Type)+" "+c.Order.Symbol+" "+c.Order.Quantity.String())
		}
	}
	return strings.Join(refs, ", ")
}

// One restart into live mode cannot send a paper order: the confirmation must
// be newer than the restart, so live trading is off until a second one.
func TestOneRestartIntoLiveModeSendsNothing(t *testing.T) {
	s := acStrategy(t)
	h := newModeHarness(t, config.ModePaper, s)
	h.order(t, s, signals.KindBuy, "AAA", "5", "10.05", orders.AwaitingApproval, orders.Approved)
	h.start(t, config.ModeLive, s)
	if h.tr.live {
		t.Fatal("live trading is on after one restart")
	}
	h.sendDay(t)
	if got := h.placed(); got != "" {
		t.Errorf("the live broker was sent %s", got)
	}
}

// An order made before the two restarts that turn live trading on, or before
// any other change of where its strategy trades, is declined and reaches no
// broker the morning after.
func TestAnOrderMadeForOtherTradingIsDeclinedAtStartUp(t *testing.T) {
	both, paperOnly := acStrategy(t), acStrategyWith(t, "    paper_only: true\n")
	for _, c := range []struct {
		name     string
		from, to config.Mode
		was, now *config.Strategy
		why      string
	}{
		{"paper to live", config.ModePaper, config.ModeLive, both, both, "The trading mode changed from paper to live after it was made."},
		{"live to paper", config.ModeLive, config.ModePaper, both, both, "The trading mode changed from live to paper after it was made."},
		{"a paper_only strategy, paper to live", config.ModePaper, config.ModeLive, paperOnly, paperOnly, "The trading mode changed from paper to live after it was made."},
		{"paper_only taken off in live mode", config.ModeLive, config.ModeLive, paperOnly, both, "Whether test-breakout trades on paper only changed after it was made."},
		{"paper_only set in live mode", config.ModeLive, config.ModeLive, both, paperOnly, "Whether test-breakout trades on paper only changed after it was made."},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := newModeHarness(t, c.from, c.was)
			made := []orders.Order{
				h.order(t, c.was, signals.KindBuy, "AAA", "5", "10.05", orders.AwaitingApproval, orders.Approved),
				h.order(t, c.was, signals.KindSell, "BBB", "10", "", orders.AwaitingApproval, orders.Approved),
				h.order(t, c.was, signals.KindBuy, "EEE", "5", "10.05", orders.AwaitingApproval),
			}
			h.switchTo(t, c.to, c.now)
			h.sendDay(t)
			if got := h.placed(); got != "" {
				t.Errorf("the live broker was sent %s, want nothing", got)
			}
			for _, o := range made {
				if got := h.get(t, o); got.State != orders.Declined {
					t.Errorf("the %s of %s is %s, want declined", o.Kind, o.Symbol, got.State)
				}
				hist, err := orders.History(context.Background(), h.store.Reader(), o.ID)
				if err != nil {
					t.Fatal(err)
				}
				last := hist[len(hist)-1]
				if last.Actor != orders.ModeChange || last.Reason != c.why {
					t.Errorf("%s was last moved by %s: %q; want %q", o.Symbol, last.Actor, last.Reason, c.why)
				}
			}
		})
	}
}

// A start that changes neither leaves the orders alone, and they are sent.
func TestAStartInTheSameTradingLeavesTheOrders(t *testing.T) {
	s := acStrategy(t)
	edited := acStrategyWith(t, "    # an edit that leaves paper_only as it was\n")
	if s.Hash == edited.Hash {
		t.Fatal("the edit did not change the file")
	}
	for _, mode := range []config.Mode{config.ModePaper, config.ModeLive} {
		t.Run(string(mode), func(t *testing.T) {
			h := newModeHarness(t, mode, s)
			buy := h.order(t, s, signals.KindBuy, "AAA", "5", "10.05", orders.AwaitingApproval, orders.Approved)
			h.switchTo(t, mode, edited)
			h.sendDay(t)
			if got := h.get(t, buy); got.State != orders.Accepted {
				t.Errorf("the buy is %s, want accepted", got.State)
			}
			want := map[config.Mode]string{config.ModeLive: "day_limit_buy AAA 5"}[mode]
			if got := h.placed(); got != want {
				t.Errorf("the live broker was sent %q, want %q", got, want)
			}
		})
	}
	// In paper mode every strategy is on paper, whatever its paper_only says.
	h := newModeHarness(t, config.ModePaper, s)
	buy := h.order(t, s, signals.KindBuy, "AAA", "5", "10.05", orders.AwaitingApproval, orders.Approved)
	h.switchTo(t, config.ModePaper, acStrategyWith(t, "    paper_only: true\n"))
	if got := h.get(t, buy); got.State != orders.Approved {
		t.Errorf("paper_only set in paper mode left the buy %s, want approved", got.State)
	}
}

// A protective stop stays across the change. It goes out once, for the shares
// the book holds, and one for a stock the book does not hold reaches no broker.
func TestAWaitingStopProtectsOnlyWhatIsHeldAfterTheChange(t *testing.T) {
	s := acStrategy(t)
	h := newModeHarness(t, config.ModePaper, s)
	held := h.order(t, s, signals.KindStopSell, "BBB", "10", "9.00", orders.Approved)
	gone := h.order(t, s, signals.KindStopSell, "AAA", "5", "9.00", orders.Approved)
	h.switchTo(t, config.ModeLive, s)
	h.sendDay(t)
	if got := h.placed(); got != "stop BBB 10" {
		t.Errorf("the live broker was sent %q, want the one stop for BBB", got)
	}
	if got := h.get(t, held); got.State != orders.Accepted {
		t.Errorf("BBB's stop is %s, want accepted", got.State)
	}
	if got := h.get(t, gone); got.State != orders.Cancelled {
		t.Errorf("AAA's stop is %s, want cancelled", got.State)
	}
}
