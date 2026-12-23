package execution

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/alexherrero/sherwood/internal/broker"
	"github.com/alexherrero/sherwood/internal/broker/brokertest"
	"github.com/alexherrero/sherwood/internal/clock"
	"github.com/alexherrero/sherwood/internal/logging/loggingtest"
	"github.com/alexherrero/sherwood/internal/money"
	"github.com/alexherrero/sherwood/internal/orders"
	"github.com/alexherrero/sherwood/internal/risk"
	"github.com/alexherrero/sherwood/internal/signals"
)

// scheduled makes test-trend's approved order made at the run made and
// sent at the run send. Every price is made up.
func (h *harness) scheduled(t *testing.T, k signals.Kind, sym, shares string, price *money.Price, made, send time.Time) orders.Order {
	t.Helper()
	path := []orders.State{orders.AwaitingApproval, orders.Approved}
	if k == signals.KindStopSell {
		path = path[1:]
	}
	return h.scheduledTo(t, k, sym, shares, price, made, send, path)
}

// scheduledWaiting is scheduled for an order you have not decided on.
func (h *harness) scheduledWaiting(t *testing.T, k signals.Kind, sym, shares string, price *money.Price, made, send time.Time) orders.Order {
	t.Helper()
	return h.scheduledTo(t, k, sym, shares, price, made, send, []orders.State{orders.AwaitingApproval})
}

func (h *harness) scheduledTo(t *testing.T, k signals.Kind, sym, shares string, price *money.Price, made, send time.Time,
	path []orders.State) orders.Order {
	t.Helper()
	var o orders.Order
	err := orders.Update(context.Background(), h.store, func(tx *sql.Tx) error {
		var err error
		o, _, err = orders.Create(context.Background(), tx, orders.New{Strategy: "test-trend", Symbol: sym,
			Date: clock.MustHours(clock.Stocks).TradingDateOf(send), Kind: k, Quantity: q(shares), Price: price,
			Reason: "test: made-up reason", StrategyHash: h.strategy.Hash, Run: &made, SendAt: &send},
			orders.Proposer, h.clock.Now())
		for _, to := range path {
			if err != nil {
				return err
			}
			o, err = orders.Move(context.Background(), tx, o.ID, orders.Change{To: to, Actor: orders.Operator,
				Reason: "test", At: h.clock.Now()})
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return o
}

func et(day time.Time, hour, minute int) time.Time {
	return time.Date(day.Year(), day.Month(), day.Day(), hour, minute, 0, 0, clock.Eastern)
}

func placed(f *brokertest.Fake) map[string]broker.Order {
	out := map[string]broker.Order{}
	for _, c := range f.Calls() {
		if c.Method == brokertest.Place {
			out[c.Order.Symbol+" "+string(c.Order.Type)] = c.Order
		}
	}
	return out
}

// An approved order goes out at its strategy's next run, as an
// extended-hours limit order outside the regular session; the 09:35 send
// leaves it alone; what is left open is called off at the run after; and
// what was never sent expires.
func TestOrdersGoOutAtTheirRun(t *testing.T) {
	h := newHarness(t, passAll{})
	h.hold(t, map[string]string{"AAA": "5"})
	ctx := context.Background()
	morning, evening, next := et(session, 10, 0), et(session, 16, 0), et(session.AddDate(0, 0, 1), 10, 0)
	h.clock.Set(et(session, 9, 0))
	sell := h.scheduled(t, signals.KindTrim, "AAA", "2", p("9.90"), morning, evening)
	buy := h.scheduled(t, signals.KindBuy, "BBB", "2", p("20.20"), morning, evening)
	missed := h.scheduled(t, signals.KindBuy, "BBB", "1", p("20.20"), et(prev, 16, 0), morning)

	// The 09:35 send takes none of them.
	if res := h.send(t); len(res.Sent) != 0 {
		t.Fatalf("the 09:35 send sent %d scheduled orders", len(res.Sent))
	}

	// At 16:00 the two go out, after the close: extended hours.
	h.clock.Set(evening)
	log, _ := loggingtest.New(t)
	if exp, err := ExpireUnsentRun(ctx, h.store, h.sw, h.clock, log, "test-trend", evening); err != nil || len(exp) != 1 || exp[0].ID != missed.ID {
		t.Fatalf("ExpireUnsentRun = %v, %v; want the 10:00 order", exp, err)
	}
	res, err := h.ex.SendRun(ctx, "test-trend", evening, map[string]money.Price{"AAA": *p("10.00"), "BBB": *p("20.00")})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Sent) != 2 {
		t.Fatalf("sent %d, want 2", len(res.Sent))
	}
	got := placed(h.fake)
	for _, k := range []string{"AAA limit_sell", "BBB day_limit_buy"} {
		if o, ok := got[k]; !ok || !o.ExtendedHours {
			t.Errorf("%s: placed %v, extended %v; want an extended-hours order", k, ok, o.ExtendedHours)
		}
	}
	if h.get(t, sell.ID).State != orders.Accepted || h.get(t, buy.ID).State != orders.Accepted {
		t.Error("the run's orders are not resting at the broker")
	}

	// At the next run, what is still open is called off.
	h.clock.Set(next)
	called, err := h.ex.CancelLeftovers(ctx, "test-trend", next)
	if err != nil || len(called) != 2 {
		t.Fatalf("CancelLeftovers = %d, %v; want 2", len(called), err)
	}
	if h.get(t, buy.ID).State != orders.Cancelled {
		t.Errorf("the buy is %s", h.get(t, buy.ID).State)
	}

	// An order sent in the regular session is not marked extended.
	regular := h.scheduled(t, signals.KindBuy, "BBB", "1", p("20.20"), evening, next)
	if _, err := h.ex.SendRun(ctx, "test-trend", next, map[string]money.Price{"AAA": *p("10.00"), "BBB": *p("20.00")}); err != nil {
		t.Fatal(err)
	}
	for _, c := range h.fake.Calls() {
		if c.Method == brokertest.Place && c.Order.Ref == regular.Key && c.Order.ExtendedHours {
			t.Error("a regular-session order was marked extended")
		}
	}
}

// The real risk check refuses a run's buy in the daily pause and lets a
// resting stop go, and its market-open rule reads the hours table.
func TestARunsOrdersPassTheRiskCheckOnTheMarketHours(t *testing.T) {
	h := newHarness(t, risk.Standard{})
	h.hold(t, map[string]string{"AAA": "5"})
	ctx := context.Background()
	pause := et(session, 20, 30)
	h.clock.Set(et(session, 16, 0))
	buy := h.scheduled(t, signals.KindBuy, "BBB", "2", p("20.20"), et(session, 16, 0), pause)
	stop := h.scheduled(t, signals.KindStopSell, "AAA", "5", p("9.00"), et(session, 16, 0), pause)
	h.clock.Set(pause)
	res, err := h.ex.SendRun(ctx, "test-trend", pause, map[string]money.Price{"AAA": *p("10.00"), "BBB": *p("20.00")})
	if err != nil {
		t.Fatal(err)
	}
	if got := h.get(t, buy.ID); got.State != orders.Blocked {
		t.Errorf("a buy in the daily pause is %s", got.State)
	}
	if got := h.get(t, stop.ID); got.State != orders.Accepted {
		t.Errorf("the stop is %s; sent %d", got.State, len(res.Sent))
	}
	if o := placed(h.fake)["AAA stop"]; o.ExtendedHours {
		t.Error("a stop was marked extended")
	}
}
