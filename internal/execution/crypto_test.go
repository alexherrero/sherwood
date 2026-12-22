package execution

import (
	"context"
	"database/sql"
	"os"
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
	"github.com/alexherrero/sherwood/internal/logging/loggingtest"
	"github.com/alexherrero/sherwood/internal/money"
	"github.com/alexherrero/sherwood/internal/orders"
	"github.com/alexherrero/sherwood/internal/prices"
	"github.com/alexherrero/sherwood/internal/prices/pricestest"
	"github.com/alexherrero/sherwood/internal/risk"
	"github.com/alexherrero/sherwood/internal/signals"
)

// Every symbol, price and amount here is made up.

// coinStrategy is testStrategy with a second strategy, test-coin, that
// holds BTC on its own runs, is kept on paper, and may lose 20.00 a day.
func coinStrategy(t *testing.T) *config.Strategy {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "strategy.example.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	head, _, _ := strings.Cut(string(b), "\nwatchlist:\n")
	s, err := config.ParseStrategy([]byte(head + `
watchlist:
  - AAA
sectors:
  AAA: sector-a
strategies:
  - name: test-trend
    capital: "500.00"
    stocks: [AAA]
    limits:
      max_holdings: 20
    rules:
      - type: breakout
        settings:
          days: 2
          exit_days: 2
      - type: trailing_stop
        settings:
          distance: 0.10
      - type: size_fixed_amount
        settings:
          amount: "50.00"
  - name: test-coin
    capital: "500.00"
    stocks: [CRYPTO:BTC]
    runs: ["09:25", "15:55"]
    days: every_day
    paper_only: true
    limits:
      max_holdings: 5
      max_stock_share: 1
      max_order_value: "1000.00"
      daily_loss_limit: "20.00"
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
`))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// coinHarness is the execution harness over coinStrategy. With live set,
// the fake broker is the live one and paper is the paper broker test-coin
// is kept on.
func coinHarness(t *testing.T, live bool) (*harness, *brokertest.Fake) {
	t.Helper()
	h := newHarness(t, risk.Standard{})
	h.strategy = coinStrategy(t)
	log, _ := loggingtest.New(t)
	paper := &brokertest.Fake{Acct: broker.Account{Cash: money.MustParseMoney("10000.00"), Value: money.MustParseMoney("10000.00")}}
	cfg := Config{Store: h.store, Clock: h.clock, Calendar: clock.NYSE(), Adapter: h.fake, Checker: risk.Standard{},
		Switch: h.sw, Strategy: h.strategy, Logger: log, Live: live}
	if live {
		cfg.Paper = paper
	}
	var err error
	if h.ex, err = New(cfg); err != nil {
		t.Fatal(err)
	}
	return h, paper
}

// coinClose checks and stores BTC's daily bar for the UTC day date.
func (h *harness) coinClose(t *testing.T, date time.Time, close string) {
	t.Helper()
	primary, check := pricestest.New("primary"), pricestest.New("cross")
	b := pricestest.Bar("CRYPTO:BTC", date.Format(clock.DateLayout), close, close, close, close, 10)
	primary.Add(b)
	check.Add(b)
	log, _ := loggingtest.New(t)
	f := &prices.Fetcher{Primary: primary, Check: check, Clock: clock.NewFake(date.AddDate(0, 0, 2)),
		Calendar: clock.NYSE(), Store: h.store, Log: log, HistoryDays: 1}
	if _, err := f.FetchCryptoDay(context.Background(), date, prices.Stocks{Watched: []string{"CRYPTO:BTC"}},
		h.strategy.Limits.PriceCrossCheckTolerance); err != nil {
		t.Fatal(err)
	}
}

// holdCoin records BTC and AAA held, each strategy owning its own, and
// 10000.00 cash, test-trend's.
func (h *harness) holdCoin(t *testing.T, btc string) {
	t.Helper()
	if _, _, err := holdings.Record(context.Background(), h.store, holdings.Snapshot{Source: holdings.SourceImport,
		AsOf: prevShut, Cash: money.MustParseMoney("10000.00"), Holdings: []holdings.Holding{
			{Symbol: "AAA", Quantity: q("10"), AverageCost: money.MustParseMoney("10.00"), Opened: prev},
			{Symbol: "CRYPTO:BTC", Quantity: q(btc), AverageCost: money.MustParseMoney("50000.00"), Opened: prev},
		}}); err != nil {
		t.Fatal(err)
	}
	h.assign(t, "test-coin", "CRYPTO:BTC", btc)
	holdingstest.Own(t, h.store, "test-trend")
}

// runOrder is test-coin's approved order made at the 09:25 run on date and
// sent at its 15:55 run.
func (h *harness) runOrder(t *testing.T, k signals.Kind, qty string, price *money.Price, date time.Time) orders.Order {
	t.Helper()
	made := date.Add(9*time.Hour + 25*time.Minute)
	send := date.Add(15*time.Hour + 55*time.Minute)
	var o orders.Order
	err := orders.Update(context.Background(), h.store, func(tx *sql.Tx) error {
		var err error
		o, _, err = orders.Create(context.Background(), tx, orders.New{Strategy: "test-coin", Symbol: "CRYPTO:BTC",
			Date: date, Kind: k, Quantity: q(qty), Price: price, Reason: "test: made-up reason",
			StrategyHash: h.strategy.Hash, Run: &made, SendAt: &send}, orders.Proposer, made)
		path := []orders.State{orders.AwaitingApproval, orders.Approved}
		if k == signals.KindStopSell {
			path = path[1:]
		}
		for _, to := range path {
			if err != nil {
				return err
			}
			o, err = orders.Move(context.Background(), tx, o.ID, orders.Change{To: to, Actor: orders.Operator,
				Reason: "test", At: made})
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return o
}

// A crypto holding one increment short at the broker is a reconciliation
// difference, and trading halts with cause reconciliation.
func TestACoinOneIncrementShortAtTheBrokerHalts(t *testing.T) {
	h, _ := coinHarness(t, false)
	h.holdCoin(t, "0.00234567")
	h.agree(map[string]string{"AAA": "10", "CRYPTO:BTC": "0.00234566"})
	res := h.reconcile(t)
	want := "CRYPTO:BTC: sherwood holds 0.00234567 shares, the broker 0.00234566."
	if len(res.Differences) != 1 || res.Differences[0] != want {
		t.Fatalf("differences %q, want %q", res.Differences, want)
	}
	if st := h.halted(t); !st.Has(halt.Reconciliation) {
		t.Errorf("halts %+v, want reconciliation", st.Active)
	}
}

// A coin's fall past the strategy's daily loss limit stops its buys at its
// next run: test-coin's 0.002 BTC fell from the last UTC daily close of
// 50000.00 to a run price of 39000.00, a 22.00 loss past its 20.00 limit.
// Its protective sell still goes, at the same run.
func TestACoinsDropPastTheDailyLossLimitStopsItsBuys(t *testing.T) {
	h, paper := coinHarness(t, true)
	sat := time.Date(2026, 3, 7, 0, 0, 0, 0, clock.Eastern)
	h.coinClose(t, sat.AddDate(0, 0, -2), "50000.00")
	h.coinClose(t, sat.AddDate(0, 0, -1), "50000.00")
	h.holdCoin(t, "0.002")
	buy := h.runOrder(t, signals.KindAdd, "0.001", p("39400.00"), sat)
	stop := h.runOrder(t, signals.KindStopSell, "0.002", p("38610.00"), sat)
	if stop.Type != orders.LimitSell {
		t.Fatalf("a coin's protective sell is a %s", stop.Type)
	}
	at := sat.Add(15*time.Hour + 55*time.Minute)
	h.clock.Set(at)
	res, err := h.ex.SendRun(context.Background(), "test-coin", at, map[string]money.Price{"CRYPTO:BTC": *p("39000.00")})
	if err != nil {
		t.Fatal(err)
	}
	got := h.get(t, buy.ID)
	if got.State != orders.Blocked || !strings.Contains(got.Verdict, "Refused: "+risk.CheckDailyLoss+". test-coin's shares lost $22.00") {
		t.Errorf("the add is %s: %s", got.State, got.Verdict)
	}
	if len(res.Sent) != 1 || res.Sent[0].ID != stop.ID || h.get(t, stop.ID).State != orders.Accepted {
		t.Errorf("sent %+v, want the protective sell", res.Sent)
	}
	if paper.Count(brokertest.PlaceCrypto) != 1 {
		t.Errorf("the paper broker had %d crypto places", paper.Count(brokertest.PlaceCrypto))
	}
}

// In live mode a paper_only strategy's orders, cancels and look-ups go to the
// paper broker and never to the live one, and reconciliation leaves out what
// its paper fills changed: the live broker holds no BTC and has the cash it
// had before them.
func TestALiveAccountKeepsAPaperOnlyStrategyOnPaper(t *testing.T) {
	h, paper := coinHarness(t, true)
	sat := time.Date(2026, 3, 7, 0, 0, 0, 0, clock.Eastern)
	h.coinClose(t, sat.AddDate(0, 0, -2), "50000.00")
	h.coinClose(t, sat.AddDate(0, 0, -1), "50000.00")
	// The account as read from the live broker: AAA and cash, test-trend's;
	// test-coin is given 500.00 of it.
	if _, _, err := holdings.Record(context.Background(), h.store, holdings.Snapshot{Source: holdings.SourceImport,
		AsOf: prevShut, Cash: money.MustParseMoney("10000.00"), Holdings: []holdings.Holding{
			{Symbol: "AAA", Quantity: q("10"), AverageCost: money.MustParseMoney("10.00"), Opened: prev}}}); err != nil {
		t.Fatal(err)
	}
	holdingstest.Own(t, h.store, "test-trend")

	// A paper buy of test-coin's on Friday, as the paper broker records it:
	// 0.002 BTC at 50000.00 for 100.00, with a 0.95 fee.
	fri := sat.AddDate(0, 0, -1)
	bought := h.runOrder(t, signals.KindBuy, "0.002", p("50500.00"), fri)
	filledAt := fri.Add(16 * time.Hour)
	err := orders.Update(context.Background(), h.store, func(tx *sql.Tx) error {
		for _, to := range []orders.State{orders.Submitted, orders.Accepted} {
			if _, err := orders.Move(context.Background(), tx, bought.ID, orders.Change{To: to, Actor: orders.Execution,
				Reason: "test", At: filledAt}); err != nil {
				return err
			}
		}
		fee := money.MustParseMoney("0.95")
		if _, _, err := orders.RecordFill(context.Background(), tx, bought.ID, orders.NewFill{Date: fri,
			Quantity: q("0.002"), Price: money.MustParsePrice("50000.00"), Reason: "test: a made-up paper fill",
			Actor: orders.Broker, At: filledAt, Fee: &fee}); err != nil {
			return err
		}
		bk, err := holdings.ReadBook(context.Background(), tx)
		if err != nil {
			return err
		}
		if err := bk.MoveCash("test-trend", "test-coin", money.MustParseMoney("500.00")); err != nil {
			return err
		}
		bk.Buy("test-coin", "CRYPTO:BTC", q("0.002"), money.MustParsePrice("50000.00"), fri)
		bk.Charge("test-coin", fee)
		_, _, err = bk.Write(context.Background(), tx, holdings.SourceFills, filledAt)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}

	// Saturday 15:55: its trim goes to the paper broker.
	sell := h.runOrder(t, signals.KindTrim, "0.001", p("49500.00"), sat)
	at := sat.Add(15*time.Hour + 55*time.Minute)
	h.clock.Set(at)
	res, err := h.ex.SendRun(context.Background(), "test-coin", at, map[string]money.Price{"CRYPTO:BTC": *p("50000.00")})
	if err != nil || len(res.Sent) != 1 {
		t.Fatalf("SendRun = %+v, %v; blocked %+v", res, err, res.Blocked)
	}
	// It is left open, and called off at the next run.
	next := at.Add(17*time.Hour + 30*time.Minute)
	h.clock.Set(next)
	if _, err := h.ex.CancelLeftovers(context.Background(), "test-coin", next); err != nil {
		t.Fatal(err)
	}
	if n := paper.Count(brokertest.PlaceCrypto) + paper.Count(brokertest.CancelCrypto); n != 2 {
		t.Errorf("the paper broker had %d crypto calls, want a place and a cancel: %+v", n, paper.Calls())
	}
	for _, c := range h.fake.Calls() {
		switch c.Method {
		case brokertest.Place, brokertest.Cancel, brokertest.Lookup,
			brokertest.PlaceCrypto, brokertest.CancelCrypto, brokertest.LookupCrypto:
			t.Errorf("the live broker had a %s call", c.Method)
		}
	}
	if got := h.get(t, sell.ID); got.State != orders.Cancelled {
		t.Errorf("the trim is %s", got.State)
	}

	// The live broker still has the account as it was read.
	h.agree(map[string]string{"AAA": "10"})
	h.clock.Set(next.Add(time.Hour))
	rec, err := h.ex.Reconcile(context.Background())
	if err != nil || len(rec.Differences) != 0 || h.halted(t).On() {
		t.Fatalf("reconciliation %+v, %v; halts %+v", rec, err, h.halted(t).Active)
	}
	if h.fake.Count(brokertest.Lookup)+h.fake.Count(brokertest.LookupCrypto) != 0 {
		t.Error("reconciliation looked a paper_only order up at the live broker")
	}
}

// Live mode with a paper_only strategy and no paper broker is refused, so
// such a strategy's order can never reach the live broker.
func TestLiveModeNeedsAPaperBrokerForAPaperOnlyStrategy(t *testing.T) {
	h, _ := coinHarness(t, false)
	log, _ := loggingtest.New(t)
	_, err := New(Config{Store: h.store, Clock: h.clock, Calendar: clock.NYSE(), Adapter: h.fake, Checker: risk.Standard{},
		Switch: h.sw, Strategy: h.strategy, Logger: log, Live: true})
	if err == nil || !strings.Contains(err.Error(), "paper_only") {
		t.Errorf("New = %v, want a refusal naming paper_only", err)
	}
}

// Coins that a sell already sent covers are not sold again: a second
// sell passes the risk check only for the coins left.
func TestCoinsAlreadyBeingSoldAreNotSoldAgain(t *testing.T) {
	sat := time.Date(2026, 3, 7, 0, 0, 0, 0, clock.Eastern)
	at := sat.Add(15*time.Hour + 55*time.Minute)
	for _, tc := range []struct {
		stop string
		want orders.State
	}{{"0.002", orders.Blocked}, {"0.0015", orders.Accepted}} {
		h, _ := coinHarness(t, true)
		h.coinClose(t, sat.AddDate(0, 0, -1), "50000.00")
		h.holdCoin(t, "0.002")
		h.clock.Set(at)
		price := map[string]money.Price{"CRYPTO:BTC": *p("49000.00")}
		first := h.runOrder(t, signals.KindTrim, "0.0005", p("48510.00"), sat)
		if _, err := h.ex.SendRun(context.Background(), "test-coin", at, price); err != nil {
			t.Fatal(err)
		}
		if got := h.get(t, first.ID).State; got != orders.Accepted {
			t.Fatalf("the first sell is %s", got)
		}
		stop := h.runOrder(t, signals.KindStopSell, tc.stop, p("48510.00"), sat)
		if _, err := h.ex.SendRun(context.Background(), "test-coin", at, price); err != nil {
			t.Fatal(err)
		}
		if got := h.get(t, stop.ID); got.State != tc.want {
			t.Errorf("a stop's sell of %s of 0.002 with 0.0005 being sold is %s, want %s: %s", tc.stop, got.State, tc.want, got.Verdict)
		}
	}
}

// A stop found hit at Friday's last run and filled on Saturday counts on
// Saturday: the coin is not bought back that day.
func TestACoinItsStopSoldOvernightIsNotBoughtBackThatDay(t *testing.T) {
	h, _ := coinHarness(t, true)
	sat := time.Date(2026, 3, 7, 0, 0, 0, 0, clock.Eastern)
	at := sat.Add(15*time.Hour + 55*time.Minute)
	h.coinClose(t, sat.AddDate(0, 0, -1), "50000.00")
	h.holdCoin(t, "0.002")
	stop := h.runOrder(t, signals.KindStopSell, "0.002", p("38610.00"), sat.AddDate(0, 0, -1))
	morning := sat.Add(9*time.Hour + 25*time.Minute)
	if err := orders.Update(context.Background(), h.store, func(tx *sql.Tx) error {
		for _, to := range []orders.State{orders.Submitted, orders.Accepted} {
			if _, err := orders.Move(context.Background(), tx, stop.ID, orders.Change{To: to, Actor: orders.Execution,
				Reason: "test", At: sat.Add(-8 * time.Hour)}); err != nil {
				return err
			}
		}
		_, _, err := orders.RecordFill(context.Background(), tx, stop.ID, orders.NewFill{Date: sat, Quantity: q("0.002"),
			Price: *p("39000.00"), Reason: "test", Actor: orders.Broker, At: morning})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	buy := h.runOrder(t, signals.KindBuy, "0.001", p("50400.00"), sat)
	h.clock.Set(at)
	if _, err := h.ex.SendRun(context.Background(), "test-coin", at, map[string]money.Price{"CRYPTO:BTC": *p("50000.00")}); err != nil {
		t.Fatal(err)
	}
	if got := h.get(t, buy.ID); got.State != orders.Blocked || !strings.Contains(got.Verdict, "Refused: "+risk.CheckSameDay) {
		t.Errorf("the buy is %s: %s", got.State, got.Verdict)
	}
}

// A coin bought today is measured from the price paid, not from yesterday's
// close: BTC closed at 50000.00, fell, and was bought at 39000.00.
func TestACoinBoughtTodayDoesNotCountItsFallBefore(t *testing.T) {
	sat := time.Date(2026, 3, 7, 0, 0, 0, 0, clock.Eastern)
	at := sat.Add(15*time.Hour + 55*time.Minute)
	for _, tc := range []struct {
		name string
		// filled is when the buy filled; Friday's UTC day closed at 19:00 ET.
		filled time.Time
		want   orders.State
	}{
		{"bought since the close", sat.Add(-5 * time.Hour), orders.Accepted},
		{"bought before the close", sat.Add(-5*time.Hour - time.Second), orders.Blocked},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, _ := coinHarness(t, true)
			h.coinClose(t, sat.AddDate(0, 0, -1), "50000.00")
			h.holdCoin(t, "0.002")
			bought := h.runOrder(t, signals.KindBuy, "0.002", p("39400.00"), sat.AddDate(0, 0, -1))
			if err := orders.Update(context.Background(), h.store, func(tx *sql.Tx) error {
				for _, to := range []orders.State{orders.Submitted, orders.Accepted} {
					if _, err := orders.Move(context.Background(), tx, bought.ID, orders.Change{To: to, Actor: orders.Execution,
						Reason: "test", At: tc.filled}); err != nil {
						return err
					}
				}
				_, _, err := orders.RecordFill(context.Background(), tx, bought.ID, orders.NewFill{Date: sat, Quantity: q("0.002"),
					Price: *p("39000.00"), Reason: "test", Actor: orders.Broker, At: tc.filled})
				return err
			}); err != nil {
				t.Fatal(err)
			}
			sell := h.runOrder(t, signals.KindSell, "0.002", p("38610.00"), sat)
			h.clock.Set(at)
			if _, err := h.ex.SendRun(context.Background(), "test-coin", at, map[string]money.Price{"CRYPTO:BTC": *p("39000.00")}); err != nil {
				t.Fatal(err)
			}
			if got := h.get(t, sell.ID); got.State != tc.want {
				t.Errorf("the sell is %s, want %s: %s", got.State, tc.want, got.Verdict)
			}
		})
	}
}
