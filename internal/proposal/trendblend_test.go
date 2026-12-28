package proposal

import (
	"context"
	"database/sql"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/shopspring/decimal"

	"github.com/alexherrero/sherwood/internal/clock"
	"github.com/alexherrero/sherwood/internal/config"
	"github.com/alexherrero/sherwood/internal/halt"
	"github.com/alexherrero/sherwood/internal/holdings"
	"github.com/alexherrero/sherwood/internal/holdings/holdingstest"
	"github.com/alexherrero/sherwood/internal/logging/loggingtest"
	"github.com/alexherrero/sherwood/internal/money"
	"github.com/alexherrero/sherwood/internal/notify/notifytest"
	"github.com/alexherrero/sherwood/internal/orders"
	"github.com/alexherrero/sherwood/internal/prices"
	"github.com/alexherrero/sherwood/internal/prices/pricestest"
	"github.com/alexherrero/sherwood/internal/risk"
	"github.com/alexherrero/sherwood/internal/signals"
	"github.com/alexherrero/sherwood/internal/store"
)

const blendFile = `version: 1
limits: {max_stock_share: 0.10, max_order_value: "50.00", max_orders_per_day: 5, daily_loss_limit: "500.00", max_loss_from_peak: 0.20,
  max_limit_distance: 0.05, buy_limit_margin: 0.01, fractional_shares: true, price_cross_check_tolerance: 0.02, min_paper_weeks: 4}
watchlist: []
strategies:
  - name: test-blend
    capital: "1000.00"
    stocks: [AAA]
    limits: {max_holdings: 1, max_order_value: "900.00", max_stock_share: 0.60}
    rules:
      - type: trend_blend
        settings: {max_share: 0.50, volatility: 0.40, step: 0.05}
`

// blendDay runs the rules on 251 trading days of a made-up fund that climbs
// ten cents a day to 100.00, with shares held out of a book worth 1000.00.
func blendDay(t *testing.T, shares string, others ...holdings.Holding) (*Proposer, *store.Store, Day, *signals.Result) {
	t.Helper()
	ctx := context.Background()
	now := at(t, signalDate, 16, 30)
	s, err := store.Open(ctx, filepath.Join(t.TempDir(), "test.db"), now)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	strategy, err := config.ParseStrategy([]byte(blendFile))
	if err != nil {
		t.Fatal(err)
	}
	log, _ := loggingtest.New(t)
	fake := clock.NewFake(now)
	primary, cross := pricestest.New("primary"), pricestest.New("cross")
	for i, d := 0, date(t, signalDate); i < 251; d = d.AddDate(0, 0, -1) {
		if _, err := clock.NYSE().Session(d); err != nil {
			continue
		}
		c := decimal.New(int64(10000-10*i), -2).StringFixed(2)
		b := pricestest.Bar("AAA", d.Format(clock.DateLayout), c, c, c, c, 1000)
		primary.Add(b)
		cross.Add(b)
		i++
	}
	f := &prices.Fetcher{Primary: primary, Check: cross, Clock: fake, Calendar: clock.NYSE(), Store: s, Log: log,
		HistoryDays: signals.DefaultHistoryDays}
	for _, d := range []string{history[len(history)-2], signalDate} {
		if _, err := f.FetchDay(ctx, date(t, d), prices.Stocks{Watched: []string{"AAA"}}, config.MustDecimal("0.02")); err != nil {
			t.Fatal(err)
		}
	}
	snap := holdings.Snapshot{Source: holdings.SourceImport, AsOf: at(t, signalDate, 10, 0), Cash: money.MustParseMoney("1000.00")}
	if shares != "0" {
		q := money.MustParseQuantity(shares)
		snap.Holdings = []holdings.Holding{{Symbol: "AAA", Quantity: q, AverageCost: money.MustParseMoney("90.00"),
			Opened: date(t, "2026-01-05")}}
		snap.Cash = snap.Cash.Sub(money.MustParsePrice("100.00").Mul(q))
	}
	for _, h := range others {
		snap.Holdings = append(snap.Holdings, h)
		snap.Cash = snap.Cash.Sub(h.Cost())
	}
	if _, _, err := holdings.Record(ctx, s, snap); err != nil {
		t.Fatal(err)
	}
	set, cash := holdingstest.Own(t, s, "test-blend")
	books, err := holdings.BooksOf(ctx, s.Reader(), &set, &cash)
	if err != nil {
		t.Fatal(err)
	}
	res, err := (&signals.Runner{Store: s, Clock: fake, Log: log}).RunBooks(ctx, date(t, signalDate), strategy, books)
	if err != nil {
		t.Fatal(err)
	}
	alerts := &notifytest.Fake{}
	sw, err := halt.New(halt.Config{Store: s, Clock: fake, Notifier: alerts, Logger: log})
	if err != nil {
		t.Fatal(err)
	}
	p, err := New(Config{Store: s, Clock: fake, Calendar: clock.NYSE(), Strategy: strategy, Checker: risk.Standard{},
		Switch: sw, Notifier: alerts, BrokerHealthy: func(context.Context) bool { return true }, Mode: config.ModePaper, Logger: log})
	if err != nil {
		t.Fatal(err)
	}
	return p, s, Day{Date: date(t, signalDate), Holdings: set, Cash: &cash}, res
}

// Every trend points up, so the target is half of the 1000.00 book. The order
// is the gap to it, and passes the risk check.
func TestATrendBlendOrderIsTheGapToItsTarget(t *testing.T) {
	for name, c := range map[string]struct {
		held, reason string
		want         []string
	}{
		"nothing held buys": {"0", "closing the gap of 500.00 at 101.00 a share buys 4.950495 shares; limit 101.00 is the close of 100.00 plus 1%",
			[]string{sessionDate + " AAA buy day_limit_buy awaiting_approval 4.950495 101.00"}},
		"some held adds": {"2", "closing the gap of 300.00 at 101.00 a share buys 2.970297 shares",
			[]string{sessionDate + " AAA add day_limit_buy awaiting_approval 2.970297 101.00"}},
		"too much held trims to the target, not by half": {"8", "closing the gap of 300.00 at 100.00 a share sells 3 shares",
			[]string{sessionDate + " AAA trim sell_at_open awaiting_approval 3 -"}},
		"near the target does nothing": {"5.2", "", nil},
	} {
		t.Run(name, func(t *testing.T) {
			p, s, day, _ := blendDay(t, c.held)
			res, err := p.Propose(context.Background(), day)
			if err != nil {
				t.Fatal(err)
			}
			list, err := orders.InState(context.Background(), s.Reader(), orders.States...)
			if err != nil {
				t.Fatal(err)
			}
			if got := orderText(list); !reflect.DeepEqual(got, c.want) {
				t.Fatalf("orders %q, want %q (skipped %q)", got, c.want, res.Skipped)
			}
			for _, o := range list {
				if !strings.Contains(o.Reason, c.reason) {
					t.Errorf("reason %q lacks %q", o.Reason, c.reason)
				}
			}
		})
	}
}

// An order is never sized from a book the signal was not made from.
func TestATrendBlendSignalFromAnotherBookMakesNoOrder(t *testing.T) {
	p, _, day, res := blendDay(t, "0")
	if len(res.Signals) != 1 {
		t.Fatalf("signals %+v", res.Signals)
	}
	in, err := p.read(context.Background(), day.Date, day)
	if err != nil {
		t.Fatal(err)
	}
	pl, why, err := p.plan(context.Background(), res.Signals[0], in, date(t, sessionDate))
	if err != nil || why != "" || pl.order.Quantity.IsZero() {
		t.Fatalf("the signal's own book: %q, %v", why, err)
	}
	changed := res.Signals[0]
	changed.Reason = strings.Replace(changed.Reason, "holds 0%", "holds 9%", 1)
	if _, why, err = p.plan(context.Background(), changed, in, date(t, sessionDate)); err != nil || !strings.Contains(why, "have changed since the signal") {
		t.Errorf("a signal from another book: %q, %v", why, err)
	}
}

// A sent order without a final result may already have filled at the broker,
// so the rule waits instead of buying the same gap twice.
func TestATrendBlendWaitsForAnEarlierOrder(t *testing.T) {
	ctx := context.Background()
	limit := money.MustParsePrice("101.00")
	for state, waits := range map[orders.State]bool{orders.Submitted: true, orders.Accepted: true, orders.Unknown: true, orders.Expired: false} {
		t.Run(string(state), func(t *testing.T) {
			p, s, day, _ := blendDay(t, "0")
			err := orders.Update(ctx, s, func(tx *sql.Tx) error {
				o, _, err := orders.Create(ctx, tx, orders.New{Strategy: "test-blend", Symbol: "AAA", Date: date(t, signalDate),
					Kind: signals.KindBuy, Quantity: money.MustParseQuantity("4.9"), Price: &limit, Reason: "trend_blend: made up",
					StrategyHash: strings.Repeat("a", 64)}, orders.Proposer, at(t, signalDate, 9, 0))
				if err != nil {
					return err
				}
				path := []orders.State{orders.AwaitingApproval, orders.Approved, orders.Submitted}
				if state != orders.Submitted {
					path = append(path, state)
				}
				if state == orders.Expired {
					path = []orders.State{orders.AwaitingApproval, orders.Approved, orders.Submitted, orders.Accepted, orders.Expired}
				}
				for _, to := range path {
					if o, err = orders.Move(ctx, tx, o.ID, orders.Change{To: to, Actor: orders.Execution, Reason: "test", At: at(t, signalDate, 9, 35)}); err != nil {
						return err
					}
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			res, err := p.Propose(ctx, day)
			if err != nil {
				t.Fatal(err)
			}
			if got := res.Waiting == 0 && len(res.Skipped) == 1 && strings.Contains(res.Skipped[0], "no final result yet"); got != waits {
				t.Errorf("waited %v, want %v: %+v", got, waits, res)
			}
		})
	}
}

// A book holding something without a checked close has no value to size from.
// Here that is a stock that has left the list, which is sold.
func TestATrendBlendWithAnUnpricedHoldingBuysNothing(t *testing.T) {
	_, _, _, res := blendDay(t, "0", holdings.Holding{Symbol: "ZZZ", Quantity: money.MustParseQuantity("1"),
		AverageCost: money.MustParseMoney("100.00"), Opened: date(t, "2026-01-05")})
	if len(res.Signals) != 0 {
		t.Errorf("signals %+v, want none", res.Signals)
	}
}
