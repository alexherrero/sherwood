package paper

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/alexherrero/sherwood/internal/broker"
	"github.com/alexherrero/sherwood/internal/clock"
	"github.com/alexherrero/sherwood/internal/holdings"
	"github.com/alexherrero/sherwood/internal/money"
	"github.com/alexherrero/sherwood/internal/orders"
	"github.com/alexherrero/sherwood/internal/signals"
)

// A coin's orders fill by the run rules, in fractional quantities, on a
// weekend as on any day, and each fill is charged the broker's crypto fee
// at the tier of the strategy's own trailing 30-day volume: the second fill
// here comes after the first has carried the strategy past $10,000, so it
// is charged the next tier's rate. Every price is made up.
func TestACoinFillsAtTheNextRunWithItsFee(t *testing.T) {
	h := newHarness(t)
	h.hold(t, "20000.00", nil)
	ctx := context.Background()
	sat := time.Date(2026, 3, 7, 15, 55, 0, 0, clock.Eastern) // a Saturday
	send := sat.Add(5 * time.Minute)
	next := time.Date(2026, 3, 8, 9, 25, 0, 0, clock.Eastern)

	buy := h.sentAt(t, signals.KindBuy, "CRYPTO:BTC", "0.2", p("51000.00"), sat, send)
	if buy.Type != orders.DayLimitBuy {
		t.Fatalf("the buy is a %s", buy.Type)
	}
	h.clock.Set(next)
	res, err := h.pb.SettleRun(ctx, "example-test", next, map[string]money.Price{"CRYPTO:BTC": *p("50500.00")})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Fills) != 1 {
		t.Fatalf("fills %+v", res)
	}
	f := res.Fills[0].Fill
	// 0.2 × 50500.00 = 10100.00, at the first tier's standard 0.95%: 95.95.
	if f.Price.String() != "50500.00" || f.Quantity.String() != "0.2" || f.Fee == nil || f.Fee.String() != "95.95" ||
		!strings.Contains(f.Reason, "tier $0-10K") || f.Date.Format(clock.DateLayout) != "2026-03-08" {
		t.Errorf("first fill %+v (fee %v)", f, f.Fee)
	}
	books, err := holdings.CurrentBooks(ctx, h.store.Reader())
	if err != nil {
		t.Fatal(err)
	}
	if c := books.CashOf("example-test"); c.String() != "-10195.95" {
		t.Errorf("the strategy's cash after the buy and its fee is %s", c)
	}

	// A trim of a fraction at the next run: the trailing volume is now
	// $10,100, so the fee is the $10K-50K tier's 0.75%.
	sell := h.sentAt(t, signals.KindTrim, "CRYPTO:BTC", "0.00123456", p("50000.00"), next, next.Add(5*time.Minute))
	later := next.Add(6 * time.Hour)
	h.clock.Set(later)
	res, err = h.pb.SettleRun(ctx, "example-test", later, map[string]money.Price{"CRYPTO:BTC": *p("50100.00")})
	if err != nil || len(res.Fills) != 1 || res.Fills[0].Order.ID != sell.ID {
		t.Fatalf("second settlement %+v, %v", res, err)
	}
	// 0.00123456 × 50100.00 = 61.851456; 0.75% of it is 0.46388592, so 0.46.
	if f := res.Fills[0].Fill; f.Quantity.String() != "0.00123456" || f.Fee.String() != "0.46" ||
		!strings.Contains(f.Reason, "tier $10K-50K") {
		t.Errorf("second fill %+v (fee %v)", f, f.Fee)
	}
	set, err := holdings.Current(ctx, h.store.Reader())
	if err != nil || len(set.Holdings) != 1 || set.Holdings[0].Quantity.String() != "0.19876544" {
		t.Errorf("holdings %+v, %v", set.Holdings, err)
	}
	fills, err := orders.Fills(ctx, h.store.Reader(), sell.ID)
	if err != nil || len(fills) != 1 || fills[0].Fee == nil || fills[0].Fee.String() != "0.46" {
		t.Errorf("the stored fill %+v, %v", fills, err)
	}
}

// The paper broker takes a coin's limit order through PlaceCrypto on any
// day, and refuses a stop, a coin's order through Place, and an
// off-increment quantity.
func TestPlaceCrypto(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	sunday := time.Date(2026, 3, 8, 0, 0, 0, 0, clock.Eastern)
	o := broker.Order{Ref: strings.Repeat("a", 64), Symbol: "CRYPTO:ETH", Side: broker.Buy, Type: broker.DayLimitBuy,
		Quantity: q("0.123456"), Price: p("3000.00"), Session: sunday}
	if r, err := h.pb.PlaceCrypto(ctx, o); err != nil || r.Status != broker.StatusAccepted {
		t.Errorf("a Sunday's limit buy: %+v, %v", r, err)
	}
	if r, _ := h.pb.Place(ctx, o); r.Status != broker.StatusRejected {
		t.Error("a coin's order went through Place")
	}
	bad := o
	bad.Quantity = q("0.1234567")
	stop := o
	stop.Side, stop.Type = broker.Sell, broker.Stop
	for name, b := range map[string]broker.Order{"finer than ETH's increment": bad, "a stop": stop} {
		if r, _ := h.pb.PlaceCrypto(ctx, b); r.Status != broker.StatusRejected {
			t.Errorf("%s accepted", name)
		}
	}
}
