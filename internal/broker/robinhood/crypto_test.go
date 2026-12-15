package robinhood

import (
	"context"
	"strings"
	"testing"

	"github.com/alexherrero/sherwood/internal/broker"
	"github.com/alexherrero/sherwood/internal/money"
)

// Every id, price and amount here is made up.

func cryptoOrder(key string, typ broker.Type, qty, price string) broker.Order {
	p := money.MustParsePrice(price)
	o := broker.Order{Ref: key, Symbol: "CRYPTO:BTC", Side: broker.Buy, Type: typ,
		Quantity: money.MustParseQuantity(qty), Price: &p, Session: session}
	if typ != broker.DayLimitBuy {
		o.Side = broker.Sell
	}
	return o
}

// A coin's limit order reaches the helper's crypto_place once, as the coin's
// code with exact decimals; cancel and look-up go to their crypto ops.
func TestCryptoCallsReachTheHelpersCryptoOps(t *testing.T) {
	ctx := context.Background()
	r := newRig(t)
	key := strings.Repeat("c", 64)
	rep, err := r.a.PlaceCrypto(ctx, cryptoOrder(key, broker.DayLimitBuy, "0.00012345", "51234.56"))
	if err != nil || rep.Status != broker.StatusAccepted || rep.Ref != key {
		t.Fatalf("PlaceCrypto = %+v, %v", rep, err)
	}
	want := `{"price":"51234.56","quantity":"0.00012345","ref":"` + key + `","side":"buy","symbol":"BTC","type":"day_limit_buy"}`
	if got := mustJSON(r.fh.last()["args"]); got != want {
		t.Errorf("args = %s\nwant   %s", got, want)
	}
	if n := r.fh.count(opCryptoPlace); n != 1 || r.fh.count(opPlace) != 0 {
		t.Errorf("crypto_place sent %d times, place %d", n, r.fh.count(opPlace))
	}
	if rep, err := r.a.LookupCrypto(ctx, key); err != nil || rep.Status != broker.StatusAccepted {
		t.Errorf("LookupCrypto = %+v, %v", rep, err)
	}
	if rep, err := r.a.CancelCrypto(ctx, key); err != nil || rep.Status != broker.StatusCancelled {
		t.Errorf("CancelCrypto = %+v, %v", rep, err)
	}
	if r.fh.count(opCryptoLookup) != 1 || r.fh.count(opCryptoCancel) != 1 || r.fh.count(opLookup)+r.fh.count(opCancel) != 0 {
		t.Error("a coin's cancel or look-up went to the stock ops")
	}
	// The dispatch helpers pick the crypto calls by symbol.
	if rep, err := broker.LookupFor(ctx, r.a, "CRYPTO:BTC", key); err != nil || rep.Status != broker.StatusCancelled {
		t.Errorf("LookupFor = %+v, %v", rep, err)
	}
	if r.fh.count(opCryptoLookup) != 2 {
		t.Error("LookupFor did not use crypto_lookup")
	}
}

// A coin's stop, sell at the open, extended-hours order, off-increment
// quantity or coin off the list is refused without calling the helper.
func TestAMalformedCryptoOrderNeverReachesTheHelper(t *testing.T) {
	ctx := context.Background()
	r := newRig(t)
	key := strings.Repeat("d", 64)
	ext := cryptoOrder(key, broker.LimitSell, "0.001", "51000.00")
	ext.ExtendedHours = true
	doge := cryptoOrder(key, broker.DayLimitBuy, "1", "1.00")
	doge.Symbol = "CRYPTO:DOGE"
	stock := cryptoOrder(key, broker.DayLimitBuy, "1", "1.00")
	stock.Symbol = "ZZA"
	for name, o := range map[string]broker.Order{
		"stop":           cryptoOrder(key, broker.Stop, "0.001", "50000.00"),
		"extended hours": ext,
		"eth past six":   {Ref: key, Symbol: "CRYPTO:ETH", Side: broker.Buy, Type: broker.DayLimitBuy, Quantity: money.MustParseQuantity("0.0000001"), Price: ext.Price, Session: session},
		"off the list":   doge,
		"a stock":        stock,
	} {
		rep, err := r.a.PlaceCrypto(ctx, o)
		if err != nil || rep.Status != broker.StatusRejected {
			t.Errorf("%s: %+v, %v", name, rep, err)
		}
	}
	if len(r.fh.requests) != 0 {
		t.Errorf("the helper was called %d times", len(r.fh.requests))
	}
}
