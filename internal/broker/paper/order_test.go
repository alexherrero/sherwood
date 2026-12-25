package paper

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/alexherrero/sherwood/internal/clock"
	"github.com/alexherrero/sherwood/internal/holdings"
	"github.com/alexherrero/sherwood/internal/money"
	"github.com/alexherrero/sherwood/internal/orders"
	"github.com/alexherrero/sherwood/internal/prices"
	"github.com/alexherrero/sherwood/internal/prices/pricestest"
	"github.com/alexherrero/sherwood/internal/signals"
)

// Stocks closed at 13:00 on Christmas Eve and the coin filled at 16:00. The
// evening settlement still records the stocks' fills, on top of the coin's,
// however late it comes. Every price is made up.
func TestStocksSettleAfterACoinFilledLaterThanTheirClose(t *testing.T) {
	eve := time.Date(2026, 12, 24, 0, 0, 0, 0, clock.Eastern)
	bought := time.Date(2026, 12, 24, 16, 0, 0, 0, clock.Eastern)
	sold := time.Date(2026, 12, 25, 9, 30, 0, 0, clock.Eastern)
	for name, tc := range map[string]struct {
		settled time.Time
		sell    bool // the coin was sold on Christmas Day before the settlement
		stamp   time.Time
		cash    string
	}{
		// 1000 − 0.01 × 50000.00 − its 4.75 fee − 5 × 19.50 = 397.75
		"the same evening": {time.Date(2026, 12, 24, 18, 0, 0, 0, clock.Eastern), false, bought, "397.75"},
		// and 0.01 × 51000.00 − its 4.85 fee more = 902.90
		"the next day": {time.Date(2026, 12, 25, 10, 0, 0, 0, clock.Eastern), true, sold, "902.90"},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			h := newHarness(t)
			h.hold(t, "1000.00", nil)
			stock := h.accepted(t, signals.KindBuy, "BBB", "5", p("20.00"), eve)
			run := func(k signals.Kind, limit, price string, at time.Time) {
				t.Helper()
				h.sentAt(t, k, "CRYPTO:BTC", "0.01", p(limit), at.Add(-10*time.Minute), at.Add(-5*time.Minute))
				h.clock.Set(at)
				if res, err := h.pb.SettleRun(ctx, "example-test", at, map[string]money.Price{"CRYPTO:BTC": *p(price)}); err != nil || len(res.Fills) != 1 {
					t.Fatalf("the coin's run: %+v, %v", res, err)
				}
			}
			run(signals.KindBuy, "50500.00", "50000.00", bought)
			if tc.sell {
				run(signals.KindTrim, "50500.00", "51000.00", sold)
			}
			h.clock.Set(tc.settled)
			res, err := h.pb.Settle(ctx, eve, []prices.Bar{pricestest.Bar("BBB", "2026-12-24", "19.50", "20.00", "19.00", "19.80", 1000)})
			if err != nil || len(res.Fills) != 1 || res.Fills[0].Order.ID != stock.ID {
				t.Fatalf("settlement %+v, %v", res, err)
			}
			if f := res.Fills[0].Fill; !f.Date.Equal(eve) || f.Price.String() != "19.50" {
				t.Errorf("fill %+v, want 19.50 on the day itself", f)
			}
			set, err := holdings.Current(ctx, h.store.Reader())
			if err != nil {
				t.Fatal(err)
			}
			_, coin := set.Find("CRYPTO:BTC")
			if _, ok := set.Find("BBB"); !ok || coin == tc.sell || !set.AsOf.Equal(tc.stamp) {
				t.Errorf("holdings %+v as of %s, want BBB, the coin %t, as of %s", set.Holdings, set.AsOf, !tc.sell, tc.stamp)
			}
			if c, err := holdings.LatestCash(ctx, h.store.Reader()); err != nil || c.Amount.String() != tc.cash || !c.AsOf.Equal(tc.stamp) {
				t.Errorf("cash %s as of %s, %v, want %s as of %s", c.Amount, c.AsOf, err, tc.cash, tc.stamp)
			}
		})
	}
}

// Holdings read from the broker after the close may already count the day's
// fills, so they are not recorded on top, nor once sherwood has written a
// record of its own since.
func TestSettleRefusesHoldingsImportedAfterTheClose(t *testing.T) {
	for _, coin := range []bool{false, true} {
		ctx := context.Background()
		h := newHarness(t)
		h.hold(t, "1000.00", nil)
		buy := h.accepted(t, signals.KindBuy, "BBB", "5", p("20.00"), session)
		if _, _, err := holdings.Record(ctx, h.store, holdings.Snapshot{Source: holdings.SourceImport,
			AsOf: session.Add(16*time.Hour + time.Minute), Cash: money.MustParseMoney("902.50"),
			Holdings: []holdings.Holding{{Symbol: "BBB", Quantity: q("5"), AverageCost: money.MustParseMoney("19.50"), Opened: session}}}); err != nil {
			t.Fatal(err)
		}
		if coin {
			run := session.Add(16*time.Hour + 10*time.Minute)
			h.sentAt(t, signals.KindBuy, "CRYPTO:BTC", "0.001", p("50500.00"), run.Add(-5*time.Minute), run.Add(-time.Minute))
			h.clock.Set(run)
			if res, err := h.pb.SettleRun(ctx, "example-test", run, map[string]money.Price{"CRYPTO:BTC": *p("50000.00")}); err != nil || len(res.Fills) != 1 {
				t.Fatalf("the coin's run: %+v, %v", res, err)
			}
		}
		if _, err := h.pb.Settle(ctx, session, []prices.Bar{bar("BBB", "19.50", "20.00", "19.00", "19.80")}); !errors.Is(err, ErrSettle) {
			t.Errorf("coin since %t: err = %v, want ErrSettle", coin, err)
		}
		if got := h.order(t, buy.ID).State; got != orders.Accepted {
			t.Errorf("coin since %t: the order is %s, want it left as it was", coin, got)
		}
	}
}
