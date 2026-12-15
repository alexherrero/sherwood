package prices_test

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/alexherrero/sherwood/internal/prices"
	"github.com/alexherrero/sherwood/internal/prices/pricestest"
)

// A coin's daily bars are stored per UTC day, every day of the week: a
// Saturday's bar is checked and usable, a held coin's disagreement is
// flagged for a halt, and nothing is fetched before the UTC day closes.
// Every price is made up.
func TestFetchCryptoDay(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	sat := at(t, "2026-01-10", 0, 0)
	h.both(
		pricestest.Bar("CRYPTO:BTC", "2026-01-09", "90000.00", "91000.00", "89000.00", "90500.00", 0),
		pricestest.Bar("CRYPTO:BTC", "2026-01-10", "90500.00", "92000.00", "90000.00", "91500.00", 0),
	)
	h.primary.Add(pricestest.Bar("CRYPTO:ETH", "2026-01-10", "3000.00", "3100.00", "2900.00", "3050.00", 0))
	h.check.Add(pricestest.Bar("CRYPTO:ETH", "2026-01-10", "3000.00", "3400.00", "2900.00", "3300.00", 0))
	h.f.HistoryDays = 3

	h.clock.Set(at(t, "2026-01-10", 18, 59)) // 23:59 UTC
	list := prices.Stocks{Held: []string{"CRYPTO:ETH"}, Watched: []string{"CRYPTO:BTC", "CRYPTO:ETH"}}
	if _, err := h.f.FetchCryptoDay(ctx, sat, list, tolerance); !errors.Is(err, prices.ErrTooEarly) {
		t.Fatalf("before 00:00 UTC: %v", err)
	}
	h.clock.Set(at(t, "2026-01-10", 20, 15))
	day, err := h.f.FetchCryptoDay(ctx, sat, list, tolerance)
	if err != nil {
		t.Fatal(err)
	}
	if got := day.HaltSymbols(); !slices.Equal(got, []string{"CRYPTO:ETH"}) {
		t.Errorf("halt symbols %v, want the held coin whose closes differ: %+v", got, day.Checks)
	}
	if got := h.usable(t, "2026-01-10"); !slices.Equal(got, []string{"CRYPTO:BTC 91500.00"}) {
		t.Errorf("usable on the Saturday: %v", got)
	}
	// The primary's history is stored with it, for the rules' look-back.
	hist, err := prices.History(ctx, h.store.Reader(), "primary", "CRYPTO:BTC", sat.AddDate(0, 0, -3), sat)
	if err != nil || len(hist) != 2 {
		t.Errorf("history %+v, %v", hist, err)
	}
	// A check tried again replaces its rows.
	h.check.Add(pricestest.Bar("CRYPTO:ETH", "2026-01-10", "3000.00", "3100.00", "2900.00", "3050.00", 0))
	if day, err = h.f.FetchCryptoDay(ctx, sat, list, tolerance); err != nil || len(day.HaltSymbols()) != 0 {
		t.Fatalf("again: %+v, %v", day, err)
	}
	if got := h.usable(t, "2026-01-10"); len(got) != 2 {
		t.Errorf("usable after the second check: %v", got)
	}
	if _, err := h.f.FetchCryptoDay(ctx, sat, prices.Stocks{Watched: []string{"AAPL"}}, tolerance); err == nil {
		t.Error("a stock was fetched as a coin")
	}
}
