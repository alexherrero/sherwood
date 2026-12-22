package risk

import (
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/alexherrero/sherwood/internal/clock"
	"github.com/alexherrero/sherwood/internal/config"
	"github.com/alexherrero/sherwood/internal/money"
)

// Every symbol, price and amount below is made up. Tuesday 17 November 2026
// is a regular trading day; Saturday 21 November is not.

var (
	tradingDay = time.Date(2026, time.November, 17, 0, 0, 0, 0, clock.Eastern)
	saturday   = time.Date(2026, time.November, 21, 0, 0, 0, 0, clock.Eastern)
)

func at(day time.Time, hour, minute int) time.Time {
	return time.Date(day.Year(), day.Month(), day.Day(), hour, minute, 0, 0, clock.Eastern)
}

func m(s string) money.Money      { return money.MustParseMoney(s) }
func p(s string) money.Price      { return money.MustParsePrice(s) }
func q(s string) money.Quantity   { return money.MustParseQuantity(s) }
func dec(s string) config.Decimal { return config.MustDecimal(s) }

func ptr(d config.Decimal) *config.Decimal { return &d }

// snapshot is a portfolio worth $1000.00 with $500.00 cash, 2 AAA (tech, at
// $20.00) and 3 BBB (energy, at $50.00), on the trading day at 10:00 ET with
// nothing else sent today. The strategy "test" owns every share, and its book
// is worth $1000.00 too: $810.00 of its cash and the shares. The closes of the
// day before were the same, so no strategy lost money over the last day.
func snapshot() Snapshot {
	held := map[string]money.Quantity{"AAA": q("2"), "BBB": q("3")}
	return Snapshot{
		Books: map[string]Book{"test": {Held: held, Cash: m("810.00"), Limits: config.StrategyLimits{
			MaxHoldings: 5, MaxOrderValue: m("100.00"), MaxStockShare: dec("0.10"), MaxOrdersPerDay: 3,
			MaxLossFromPeak: dec("0.20"), DailyLossLimit: m("50.00"), MaxSectorShare: ptr(dec("0.30"))}}},
		Now:      at(tradingDay, 10, 0),
		Calendar: clock.NYSE(),
		Limits: config.Limits{
			MaxStockShare:    dec("0.10"),
			MaxOrderValue:    m("100.00"),
			MaxOrdersPerDay:  3,
			DailyLossLimit:   m("50.00"),
			MaxSectorShare:   ptr(dec("0.30")),
			MaxLimitDistance: dec("0.05"),
			BuyLimitMargin:   dec("0.01"),
		},
		Sectors:       map[string]string{"AAA": "tech", "BBB": "energy", "CCC": "tech", "DDD": "health"},
		Watchlist:     []string{"CCC", "DDD"},
		Held:          held,
		Cash:          m("500.00"),
		LastCloses:    map[string]money.Price{"AAA": p("20.00"), "BBB": p("50.00"), "CCC": p("10.00"), "DDD": p("30.00")},
		PriorCloses:   map[string]money.Price{"AAA": p("20.00"), "BBB": p("50.00"), "CCC": p("10.00"), "DDD": p("30.00")},
		SwitchOff:     true,
		BrokerHealthy: true,
	}
}

func lot(quantity, price string) Lot { return Lot{Quantity: q(quantity), Price: p(price)} }

// coinHeld gives the strategy "test" held of a made-up BTC, bought of it since
// the prior close. It is at $40.00 now and, unless s says otherwise, closed at
// $100.00 the day before.
func coinHeld(s *Snapshot, held string, bought ...Lot) {
	b := s.Books["test"]
	b.Held = map[string]money.Quantity{"CRYPTO:BTC": q(held)}
	b.Bought = map[string][]Lot{"CRYPTO:BTC": bought}
	s.Books["test"] = b
	s.LastCloses["CRYPTO:BTC"] = p("40.00")
	if _, ok := s.PriorCloses["CRYPTO:BTC"]; !ok {
		s.PriorCloses["CRYPTO:BTC"] = p("100.00")
	}
}

// buy is 5 CCC at a $10.10 limit: $50.50.
func buy() Order {
	return Order{Strategy: "test", Symbol: "CCC", Kind: Buy, Quantity: q("5"), Price: p("10.10"), Session: tradingDay}
}

// sell is 1 BBB at the open, valued at its $50.00 close.
func sell() Order {
	return Order{Strategy: "test", Symbol: "BBB", Kind: Sell, Quantity: q("1"), Session: tradingDay}
}

// protective is a stop at $18.00 for the 2 AAA held: $36.00.
func protective() Order {
	return Order{Strategy: "test", Symbol: "AAA", Kind: ProtectiveSell, Quantity: q("2"), Price: p("18.00"), Session: tradingDay}
}

// limitsOf changes the test strategy's limits.
func limitsOf(s *Snapshot, f func(*config.StrategyLimits)) {
	b := s.Books["test"]
	f(&b.Limits)
	s.Books["test"] = b
}

func names(v Verdict) []string {
	var out []string
	for _, r := range v.Results {
		out = append(out, r.Check)
	}
	return out
}

func find(t *testing.T, v Verdict, check string) Result {
	t.Helper()
	for _, r := range v.Results {
		if r.Check == check {
			return r
		}
	}
	t.Fatalf("verdict has no %q check:\n%s", check, v)
	return Result{}
}

func TestBaseOrdersPassEveryCheck(t *testing.T) {
	for _, o := range []Order{buy(), sell(), protective()} {
		v := Check(o, snapshot())
		if !v.Passed() {
			t.Errorf("%s refused:\n%s", o.Kind, v)
		}
		if v.Reason() != "" {
			t.Errorf("%s: Reason = %q on a pass", o.Kind, v.Reason())
		}
	}
}

func TestEachKindRunsItsOwnList(t *testing.T) {
	want := map[Kind][]string{
		Buy: {CheckStockShare, CheckOrderValue, CheckOrderCount, CheckDailyLoss, CheckHoldings, CheckSectorShare,
			CheckCash, CheckWatchlist, CheckLimitPrice, CheckSameDay, CheckPaused, CheckSwitch, CheckMarketOpen},
		Sell:           {CheckOrderValue, CheckOrderCount, CheckDailyLoss, CheckSharesHeld, CheckSameDay, CheckSwitch, CheckMarketOpen},
		ProtectiveSell: {CheckSharesHeld, CheckMarketOpen},
	}
	for _, o := range []Order{buy(), sell(), protective()} {
		if got := names(Check(o, snapshot())); !slices.Equal(got, want[o.Kind]) {
			t.Errorf("%s checks = %v, want %v", o.Kind, got, want[o.Kind])
		}
	}
}

// TestEachLimit gives every check at least one passing and one refusing case.
func TestEachLimit(t *testing.T) {
	cases := []struct {
		name   string
		order  func() Order
		change func(*Order, *Snapshot)
		check  string
		pass   bool
		detail string
	}{
		// One stock's share of the portfolio.
		{"stock share under the limit", buy, nil, CheckStockShare, true, "CCC would be 5.1% of test's book; the limit is 10%"},
		{"stock share exactly at the limit", buy, func(o *Order, _ *Snapshot) {
			o.Quantity, o.Price = q("10"), p("10.00")
		}, CheckStockShare, true, "10%"},
		{"stock share over the limit with shares held", buy, func(_ *Order, s *Snapshot) {
			s.Held["CCC"] = q("8")
		}, CheckStockShare, false, "CCC would be 12.1% of test's book ($130.50 of $1080.00), over the 10% limit"},
		{"stock share counts today's open buys", buy, func(_ *Order, s *Snapshot) {
			s.DayOrders = []DayOrder{{Strategy: "test", Symbol: "CCC", Kind: Buy, Value: m("60.00"), Open: true}}
		}, CheckStockShare, false, "over the 10% limit"},
		{"stock share ignores another strategy's open buys", buy, func(_ *Order, s *Snapshot) {
			s.DayOrders = []DayOrder{{Strategy: "other", Symbol: "CCC", Kind: Buy, Value: m("60.00"), Open: true}}
		}, CheckStockShare, true, "CCC would be 5.1% of test's book"},
		{"stock share with an empty book", buy, func(_ *Order, s *Snapshot) {
			s.Books["test"] = Book{Limits: s.Books["test"].Limits}
		}, CheckStockShare, false, "test's book has no value yet"},
		{"stock share of a strategy not in the file", buy, func(o *Order, _ *Snapshot) { o.Strategy = "made-up-gone" },
			CheckStockShare, false, `The strategy file has no strategy "made-up-gone"`},

		// Value of one order.
		{"order value under the limit", buy, nil, CheckOrderValue, true, "worth $50.50; the limit is $100.00"},
		{"order value over the limit", buy, func(o *Order, _ *Snapshot) {
			o.Symbol, o.Quantity, o.Price = "DDD", q("4"), p("30.30")
		}, CheckOrderValue, false, "worth $121.20, over the $100.00 limit"},
		{"order value is the strategy's own limit", buy, func(_ *Order, s *Snapshot) {
			limitsOf(s, func(l *config.StrategyLimits) { l.MaxOrderValue = m("50.00") })
		}, CheckOrderValue, false, "worth $50.50, over the $50.00 limit for one of test's orders"},
		{"sell valued at the last close", sell, func(o *Order, _ *Snapshot) { o.Quantity = q("3") },
			CheckOrderValue, false, "worth $150.00, over the $100.00 limit"},
		{"sell with no close", sell, func(_ *Order, s *Snapshot) { delete(s.LastCloses, "BBB") },
			CheckOrderValue, false, "no last close for BBB"},

		// Orders in one day.
		{"third order of three", buy, func(_ *Order, s *Snapshot) {
			s.DayOrders = []DayOrder{{Strategy: "test", Symbol: "AAA", Kind: Buy, Value: m("1")}, {Strategy: "test", Symbol: "DDD", Kind: Buy, Value: m("1")}}
		}, CheckOrderCount, true, "order 3 of at most 3"},
		{"fourth order of three", sell, func(_ *Order, s *Snapshot) {
			s.DayOrders = []DayOrder{{Strategy: "test", Symbol: "AAA", Kind: Sell}, {Strategy: "test", Symbol: "DDD", Kind: Buy}, {Strategy: "test", Symbol: "CCC", Kind: Buy}}
		}, CheckOrderCount, false, "3 orders were already sent or approved today; the limit is 3 a day"},
		{"protective sells do not count", buy, func(_ *Order, s *Snapshot) {
			s.DayOrders = []DayOrder{{Strategy: "test", Symbol: "AAA", Kind: ProtectiveSell}, {Strategy: "test", Symbol: "BBB", Kind: ProtectiveSell},
				{Strategy: "test", Symbol: "EEE", Kind: ProtectiveSell}, {Strategy: "test", Symbol: "DDD", Kind: Buy}}
		}, CheckOrderCount, true, "order 2 of at most 3"},
		{"another strategy's orders do not count", buy, func(_ *Order, s *Snapshot) {
			s.DayOrders = []DayOrder{{Strategy: "other", Symbol: "AAA", Kind: Sell}, {Strategy: "other", Symbol: "DDD", Kind: Buy},
				{Strategy: "other", Symbol: "EEE", Kind: Buy}}
		}, CheckOrderCount, true, "order 1 of at most 3"},

		// Daily loss limit.
		// Task 013: each strategy's loss over the last trading day, on its own
		// shares only.
		{"loss under the limit", buy, func(_ *Order, s *Snapshot) { s.PriorCloses["AAA"] = p("40.00") },
			CheckDailyLoss, true, "test's shares lost $40.00 over the last trading day, under its $50.00 limit"},
		{"loss reaching the limit", buy, func(_ *Order, s *Snapshot) { s.PriorCloses["AAA"] = p("45.00") },
			CheckDailyLoss, false, "test's shares lost $50.00 over the last trading day, which reaches its $50.00 daily loss limit, so its trading has stopped for this session"},
		{"a gain", sell, func(_ *Order, s *Snapshot) { s.PriorCloses["AAA"] = p("10.00") },
			CheckDailyLoss, true, "did not lose money over the last trading day"},
		{"no close the day before", sell, func(_ *Order, s *Snapshot) { delete(s.PriorCloses, "BBB") },
			CheckDailyLoss, false, "There are not two closes for BBB to measure test's loss"},
		{"the strategy's own limit", buy, func(_ *Order, s *Snapshot) {
			s.PriorCloses["AAA"] = p("25.00")
			limitsOf(s, func(l *config.StrategyLimits) { l.DailyLossLimit = m("10.00") })
		}, CheckDailyLoss, false, "test's shares lost $10.00 over the last trading day, which reaches its $10.00 daily loss limit"},
		{"one strategy stopped while another trades", buy, func(o *Order, s *Snapshot) {
			s.PriorCloses["AAA"] = p("26.00")
			s.Books["other"] = Book{Held: map[string]money.Quantity{"AAA": q("10")}, Cash: m("500.00"),
				Limits: config.StrategyLimits{MaxHoldings: 5, MaxOrderValue: m("100.00"), MaxStockShare: dec("1"), MaxOrdersPerDay: 3,
					DailyLossLimit: m("50.00")}}
			o.Strategy = "other"
		}, CheckDailyLoss, false, "other's shares lost $60.00 over the last trading day, which reaches its $50.00 daily loss limit"},
		{"the other strategy's loss leaves this one trading", buy, func(_ *Order, s *Snapshot) {
			s.PriorCloses["AAA"] = p("26.00")
			s.Books["other"] = Book{Held: map[string]money.Quantity{"AAA": q("10")}, Limits: config.StrategyLimits{DailyLossLimit: m("50.00")}}
		}, CheckDailyLoss, true, "test's shares lost $12.00 over the last trading day, under its $50.00 limit"},
		{"shares no strategy owns do not count", buy, func(_ *Order, s *Snapshot) {
			s.Held = maps.Clone(s.Held) // the account's shares only, not test's book
			s.Held["EEE"] = q("100")
			s.LastCloses["EEE"], s.PriorCloses["EEE"] = p("10.00"), p("90.00")
		}, CheckDailyLoss, true, "test's shares did not lose money"},

		// A coin bought since the prior close counts from the price paid.
		{"a coin bought after its fall lost nothing", buy, func(_ *Order, s *Snapshot) {
			coinHeld(s, "2", lot("2", "40.00"))
		}, CheckDailyLoss, true, "test's shares did not lose money"},
		{"a coin that fell after it was bought", buy, func(_ *Order, s *Snapshot) {
			s.PriorCloses["CRYPTO:BTC"] = p("30.00") // below the price paid
			coinHeld(s, "2", lot("2", "65.00"))
		}, CheckDailyLoss, false, "test's shares lost $50.00 over the last trading day"},
		{"coins held before and bought since", buy, func(_ *Order, s *Snapshot) {
			coinHeld(s, "1.5", lot("0.5", "44.00")) // 100 - 40, and 22 - 20
			limitsOf(s, func(l *config.StrategyLimits) { l.DailyLossLimit = m("100.00") })
		}, CheckDailyLoss, true, "test's shares lost $62.00 over the last trading day"},
		{"coins bought since and partly sold", buy, func(_ *Order, s *Snapshot) {
			coinHeld(s, "1", lot("3", "50.00"))
		}, CheckDailyLoss, true, "test's shares lost $10.00 over the last trading day"},
		{"a cheap buy sold again does not hide a loss on a dear one", buy, func(_ *Order, s *Snapshot) {
			coinHeld(s, "2", lot("2", "10.00"), lot("2", "65.00"))
		}, CheckDailyLoss, false, "test's shares lost $50.00 over the last trading day"},
		{"part of an earlier buy is left", buy, func(_ *Order, s *Snapshot) {
			coinHeld(s, "3", lot("2", "45.00"), lot("2", "50.00")) // 1 at 45, 2 at 50
		}, CheckDailyLoss, true, "test's shares lost $25.00 over the last trading day"},
		{"a coin with no close the day before", buy, func(_ *Order, s *Snapshot) {
			coinHeld(s, "2", lot("2", "40.00"))
			delete(s.PriorCloses, "CRYPTO:BTC")
		}, CheckDailyLoss, false, "There are not two closes for CRYPTO:BTC"},

		// Number of holdings.
		{"holdings at the limit", buy, func(_ *Order, s *Snapshot) { limitsOf(s, func(l *config.StrategyLimits) { l.MaxHoldings = 3 }) },
			CheckHoldings, true, "3 holdings; the limit is 3"},
		{"holdings over the limit", buy, func(_ *Order, s *Snapshot) { limitsOf(s, func(l *config.StrategyLimits) { l.MaxHoldings = 2 }) },
			CheckHoldings, false, "3 holdings, over the limit of 2"},
		{"adding to a holding keeps the count", buy, func(o *Order, s *Snapshot) {
			limitsOf(s, func(l *config.StrategyLimits) { l.MaxHoldings = 2 })
			o.Symbol, o.Price = "AAA", p("20.20")
		}, CheckHoldings, true, "2 holdings; the limit is 2"},
		{"holdings count today's open buys", buy, func(_ *Order, s *Snapshot) {
			limitsOf(s, func(l *config.StrategyLimits) { l.MaxHoldings = 3 })
			s.DayOrders = []DayOrder{{Strategy: "test", Symbol: "DDD", Kind: Buy, Value: m("30.00"), Open: true}}
		}, CheckHoldings, false, "4 holdings, over the limit of 3"},
		{"holdings never above 50", buy, func(_ *Order, s *Snapshot) {
			limitsOf(s, func(l *config.StrategyLimits) { l.MaxHoldings = 60 })
			for i := range 50 {
				s.Held["X"+strconv.Itoa(i)] = q("1")
			}
		}, CheckHoldings, false, "over the limit of 50"},
		// Task 008: each strategy counts only its own book's holdings.
		{"one strategy at its cap while another still buys", buy, func(o *Order, s *Snapshot) {
			s.Books["full"] = Book{Held: map[string]money.Quantity{"AAA": q("1"), "BBB": q("1")}, Cash: m("100.00"),
				Limits: config.StrategyLimits{MaxHoldings: 2, MaxOrderValue: m("100.00"), MaxStockShare: dec("1"), MaxOrdersPerDay: 3}}
			o.Strategy = "full"
		}, CheckHoldings, false, "After this buy full's book would have 3 holdings, over the limit of 2"},
		{"the other strategy at its cap leaves this one free", buy, func(_ *Order, s *Snapshot) {
			s.Books["full"] = Book{Held: map[string]money.Quantity{"AAA": q("1"), "BBB": q("1")},
				Limits: config.StrategyLimits{MaxHoldings: 2}}
			limitsOf(s, func(l *config.StrategyLimits) { l.MaxHoldings = 3 })
		}, CheckHoldings, true, "test's book would have 3 holdings; the limit is 3"},

		// One sector's share of the strategy's book (task 013).
		{"sector under the limit", buy, nil, CheckSectorShare, true, "the tech sector would be 9.1% of test's book; the limit is 30%"},
		{"sector over the limit", buy, func(_ *Order, s *Snapshot) {
			limitsOf(s, func(l *config.StrategyLimits) { l.MaxSectorShare = ptr(dec("0.08")) })
		}, CheckSectorShare, false, "the tech sector would be 9.1% of test's book ($90.50 of $1000.00), over the 8% limit"},
		{"sector counts the strategy's open buys", buy, func(_ *Order, s *Snapshot) {
			limitsOf(s, func(l *config.StrategyLimits) { l.MaxSectorShare = ptr(dec("0.10")) })
			s.DayOrders = []DayOrder{{Strategy: "test", Symbol: "AAA", Kind: Buy, Value: m("20.00"), Open: true}}
		}, CheckSectorShare, false, "over the 10% limit"},
		{"another strategy's open buys and shares do not count", buy, func(_ *Order, s *Snapshot) {
			limitsOf(s, func(l *config.StrategyLimits) { l.MaxSectorShare = ptr(dec("0.10")) })
			s.DayOrders = []DayOrder{{Strategy: "other", Symbol: "AAA", Kind: Buy, Value: m("200.00"), Open: true}}
			s.Books["other"] = Book{Held: map[string]money.Quantity{"AAA": q("40")}}
			s.Held = maps.Clone(s.Held)
			s.Held["AAA"] = q("42")
		}, CheckSectorShare, true, "the tech sector would be 9.1% of test's book; the limit is 10%"},
		{"a small book reaches its sector limit sooner", buy, func(o *Order, s *Snapshot) {
			s.Books["small"] = Book{Cash: m("100.00"), Limits: config.StrategyLimits{MaxSectorShare: ptr(dec("0.30"))}}
			o.Strategy = "small"
		}, CheckSectorShare, false, "the tech sector would be 50.5% of small's book ($50.50 of $100.00), over the 30% limit"},
		{"stock with no sector", buy, func(_ *Order, s *Snapshot) { delete(s.Sectors, "CCC") },
			CheckSectorShare, false, "gives no sector for CCC"},
		{"no sector limit", buy, func(_ *Order, s *Snapshot) {
			limitsOf(s, func(l *config.StrategyLimits) { l.MaxSectorShare = nil })
			s.Sectors = nil
		}, CheckSectorShare, true, "test has no sector limit"},

		// Cash only.
		{"cash covers the buy exactly", buy, func(_ *Order, s *Snapshot) { s.Cash = m("50.50") },
			CheckCash, true, "costs $50.50; $50.50 of cash is free"},
		{"cash short", buy, func(_ *Order, s *Snapshot) { s.Cash = m("50.49") },
			CheckCash, false, "more than the $50.49 of cash free"},
		{"cash promised to today's open buys", buy, func(_ *Order, s *Snapshot) {
			s.DayOrders = []DayOrder{{Symbol: "DDD", Kind: Buy, Value: m("460.00"), Open: true}}
		}, CheckCash, false, "more than the $40.00 of cash free after today's other buys"},
		{"a settled buy no longer holds cash", buy, func(_ *Order, s *Snapshot) {
			s.DayOrders = []DayOrder{{Symbol: "DDD", Kind: Buy, Value: m("460.00")}}
		}, CheckCash, true, "$500.00 of cash is free"},
		{"negative cash", buy, func(_ *Order, s *Snapshot) { s.Cash = m("-5.00") },
			CheckCash, false, "-$5.00 of cash free"},
		// Task 007: a strategy buys only with its own book's cash.
		{"the strategy's book covers the buy", buy, func(o *Order, s *Snapshot) {
			o.Strategy = "steady"
			s.Books = map[string]Book{"steady": {Cash: m("50.50")}, "swing": {Cash: m("400.00")}}
		}, CheckCash, true, "steady's book has $50.50 of cash free"},
		{"the strategy's book is short though the account is not", buy, func(o *Order, s *Snapshot) {
			o.Strategy = "steady"
			s.Books = map[string]Book{"steady": {Cash: m("50.49")}, "swing": {Cash: m("449.51")}}
		}, CheckCash, false, "more than the $50.49 of cash free in steady's book"},
		{"only the strategy's own open buys hold its cash", buy, func(o *Order, s *Snapshot) {
			o.Strategy = "steady"
			s.Books = map[string]Book{"steady": {Cash: m("100.00")}, "swing": {Cash: m("400.00")}}
			s.DayOrders = []DayOrder{
				{Strategy: "swing", Symbol: "DDD", Kind: Buy, Value: m("300.00"), Open: true},
				{Strategy: "steady", Symbol: "EEE", Kind: Buy, Value: m("60.00"), Open: true},
			}
		}, CheckCash, false, "more than the $40.00 of cash free in steady's book"},
		{"a strategy with an empty book has no cash", buy, func(o *Order, s *Snapshot) {
			o.Strategy = "new-made-up"
			s.Books = map[string]Book{"steady": {Cash: m("500.00")}, "new-made-up": {}}
		}, CheckCash, false, "more than the $0.00 of cash free in new-made-up's book"},
		{"a strategy not in the file has no book", buy, func(o *Order, s *Snapshot) { o.Strategy = "made-up-gone" },
			CheckCash, false, `The strategy file has no strategy "made-up-gone"`},

		// On the strategy's own list, the watchlist or held.
		{"on the watchlist", buy, nil, CheckWatchlist, true, "CCC is on the watchlist"},
		{"already held", buy, func(o *Order, _ *Snapshot) { o.Symbol, o.Price = "BBB", p("50.50") },
			CheckWatchlist, true, "BBB is already held"},
		{"neither", buy, func(o *Order, s *Snapshot) {
			o.Symbol = "EEE"
			s.LastCloses["EEE"] = p("10.00")
		}, CheckWatchlist, false, "EEE is not on test's own list or the watchlist, and is not held"},
		{"on the strategy's own list only", buy, func(o *Order, s *Snapshot) {
			o.Symbol = "EEE"
			s.LastCloses["EEE"] = p("10.00")
			b := s.Books["test"]
			b.Stocks = []string{"EEE"}
			s.Books["test"] = b
		}, CheckWatchlist, true, "EEE is on test's own list"},
		{"a coin on the strategy's own list", buy, func(o *Order, s *Snapshot) {
			o.Symbol = "CRYPTO:BTC"
			b := s.Books["test"]
			b.Stocks = []string{"CRYPTO:BTC"}
			s.Books["test"] = b
		}, CheckWatchlist, true, "CRYPTO:BTC is on test's own list"},
		{"on another strategy's list only", buy, func(o *Order, s *Snapshot) {
			o.Symbol = "EEE"
			s.LastCloses["EEE"] = p("10.00")
			s.Books["other"] = Book{Stocks: []string{"EEE"}}
		}, CheckWatchlist, false, "EEE is not on test's own list or the watchlist, and is not held"},

		// Limit price near the last close.
		{"limit at the distance", buy, func(o *Order, _ *Snapshot) { o.Price = p("10.50") },
			CheckLimitPrice, true, "10.50 is 5% from the last close of 10.00; at most 5% is allowed"},
		{"limit too far above", buy, func(o *Order, _ *Snapshot) { o.Price = p("10.51") },
			CheckLimitPrice, false, "10.51 is 5.1% from the last close of 10.00, further than the 5% allowed"},
		{"limit too far below", buy, func(o *Order, _ *Snapshot) { o.Price = p("9.49") },
			CheckLimitPrice, false, "further than the 5% allowed"},
		{"no close for the limit", buy, func(_ *Order, s *Snapshot) { delete(s.LastCloses, "CCC") },
			CheckLimitPrice, false, "no last close for CCC"},

		// Shares held.
		{"sell all held", sell, func(o *Order, _ *Snapshot) { o.Quantity = q("2") },
			CheckSharesHeld, true, "sells 2 shares of the 3 shares held"},
		{"sell more than held", sell, func(o *Order, _ *Snapshot) { o.Quantity = q("4") },
			CheckSharesHeld, false, "sells 4 shares, but the holding is only 3 shares"},
		{"sell of a stock not held", sell, func(o *Order, s *Snapshot) {
			o.Symbol = "CCC"
		}, CheckSharesHeld, false, "CCC is not held, and sherwood never sells short"},
		{"protective sell of more than held", protective, func(o *Order, _ *Snapshot) { o.Quantity = q("3") },
			CheckSharesHeld, false, "sells 3 shares, but the holding is only 2 shares"},
		{"protective sell of a stock not held", protective, func(o *Order, _ *Snapshot) { o.Symbol = "DDD" },
			CheckSharesHeld, false, "DDD is not held"},

		// No buy and sell of one stock in one day.
		{"no opposite order", buy, func(_ *Order, s *Snapshot) {
			s.DayOrders = []DayOrder{{Symbol: "BBB", Kind: Sell}, {Symbol: "CCC", Kind: Buy}}
		}, CheckSameDay, true, "CCC has no opposite order today"},
		{"buy after a sell", buy, func(_ *Order, s *Snapshot) {
			s.DayOrders = []DayOrder{{Symbol: "CCC", Kind: Sell}}
		}, CheckSameDay, false, "CCC already has a sell today, so this buy would trade it both ways"},
		{"buy after a filled stop", buy, func(_ *Order, s *Snapshot) {
			s.DayOrders = []DayOrder{{Symbol: "CCC", Kind: ProtectiveSell}}
		}, CheckSameDay, false, "already has a protective sell today"},
		{"sell after a buy", sell, func(_ *Order, s *Snapshot) {
			s.DayOrders = []DayOrder{{Symbol: "BBB", Kind: Buy, Value: m("50.00")}}
		}, CheckSameDay, false, "BBB already has a buy today, so this sell would trade it both ways"},
		{"a coin sold today may be bought", buy, func(o *Order, s *Snapshot) {
			o.Symbol = "CRYPTO:BTC"
			s.DayOrders = []DayOrder{{Strategy: "test", Symbol: "CRYPTO:BTC", Kind: Sell, Value: m("10.00")}}
		}, CheckSameDay, true, "CRYPTO:BTC is a coin, so it may be bought and sold in one day"},
		{"a coin its stop sold today is not bought back", buy, func(o *Order, s *Snapshot) {
			o.Symbol = "CRYPTO:BTC"
			s.DayOrders = []DayOrder{{Strategy: "test", Symbol: "CRYPTO:BTC", Kind: ProtectiveSell, Value: m("10.00")}}
		}, CheckSameDay, false, "CRYPTO:BTC already has a protective sell today"},
		{"a coin bought today may be sold", sell, func(o *Order, s *Snapshot) {
			o.Symbol = "CRYPTO:BTC"
			s.DayOrders = []DayOrder{{Strategy: "test", Symbol: "CRYPTO:BTC", Kind: Buy, Value: m("10.00")}}
		}, CheckSameDay, true, "CRYPTO:BTC is a coin, so it may be bought and sold in one day"},

		// Stop switch off and broker healthy.
		{"switch off, broker answering", sell, nil, CheckSwitch, true, "stop switch is off"},
		{"switch on", buy, func(_ *Order, s *Snapshot) { s.SwitchOff = false }, CheckSwitch, false, "stop switch is on"},
		{"broker down", sell, func(_ *Order, s *Snapshot) { s.BrokerHealthy = false }, CheckSwitch, false, "broker is not answering"},

		// Market open.
		{"market open", buy, nil, CheckMarketOpen, true, "market is open until 4:00 PM ET"},
		{"before the open", buy, func(_ *Order, s *Snapshot) { s.Now = at(tradingDay, 9, 29) },
			CheckMarketOpen, false, "opens at 9:30 AM ET on 2026-11-17; it is not open yet"},
		{"previewed the evening before", buy, func(_ *Order, s *Snapshot) {
			s.Now = at(tradingDay.AddDate(0, 0, -1), 18, 0)
			s.Preview = true
		}, CheckMarketOpen, true, "has not closed yet; this is checked again when it is sent"},
		{"after the close", sell, func(_ *Order, s *Snapshot) { s.Now = at(tradingDay, 16, 0) },
			CheckMarketOpen, false, "the 2026-11-17 session, which closed at 4:00 PM ET"},
		{"previewed after its session closed", buy, func(_ *Order, s *Snapshot) {
			s.Now = at(tradingDay, 18, 0)
			s.Preview = true
		}, CheckMarketOpen, false, "which closed at 4:00 PM ET"},
		{"a later day sending an old order", buy, func(_ *Order, s *Snapshot) { s.Now = at(tradingDay.AddDate(0, 0, 1), 9, 35) },
			CheckMarketOpen, false, "which closed"},
		{"a day the exchange is closed", buy, func(o *Order, s *Snapshot) {
			o.Session = saturday
			s.Now = at(saturday, 10, 0)
		}, CheckMarketOpen, false, "for 2026-11-21, when the exchange is closed"},
		{"a year the calendar does not cover", sell, func(o *Order, s *Snapshot) {
			o.Session = time.Date(2099, time.March, 3, 0, 0, 0, 0, clock.Eastern)
		}, CheckMarketOpen, false, "outside the exchange calendar"},
		{"a resting stop on a Saturday night", protective, func(_ *Order, s *Snapshot) { s.Now = at(saturday, 22, 0) },
			CheckMarketOpen, true, "rests at the broker"},
	}
	covered := map[string][2]bool{}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			o, s := c.order(), snapshot()
			if c.change != nil {
				c.change(&o, &s)
			}
			v := Check(o, s)
			r := find(t, v, c.check)
			if r.Passed != c.pass {
				t.Errorf("%s passed = %v, want %v: %s", c.check, r.Passed, c.pass, r.Detail)
			}
			if !strings.Contains(r.Detail, c.detail) {
				t.Errorf("%s detail = %q, want it to contain %q", c.check, r.Detail, c.detail)
			}
			if !c.pass && v.Passed() {
				t.Error("the verdict passed with a refused check")
			}
			if !c.pass && !strings.Contains(v.Reason(), r.Detail) {
				t.Errorf("Reason %q leaves out %q", v.Reason(), r.Detail)
			}
		})
		got := covered[c.check]
		if c.pass {
			got[0] = true
		} else {
			got[1] = true
		}
		covered[c.check] = got
	}
	for _, check := range []string{CheckStockShare, CheckOrderValue, CheckOrderCount, CheckDailyLoss, CheckHoldings,
		CheckSectorShare, CheckCash, CheckWatchlist, CheckLimitPrice, CheckSharesHeld, CheckSameDay, CheckSwitch, CheckMarketOpen} {
		if got := covered[check]; !got[0] || !got[1] {
			t.Errorf("%s needs a passing and a refusing case (have pass=%v, refuse=%v)", check, got[0], got[1])
		}
	}
}

// TestProtectiveSellsGoThroughOnABadDay: the daily loss limit is reached, the
// day's orders are used up, the switch is on, the broker is down and the
// session has closed. Buys and ordinary sells are refused; a protective sell
// of shares held still passes.
func TestProtectiveSellsGoThroughOnABadDay(t *testing.T) {
	s := snapshot()
	s.PriorCloses["AAA"] = p("100.00")
	s.DayOrders = []DayOrder{{Strategy: "test", Symbol: "DDD", Kind: Buy}, {Strategy: "test", Symbol: "EEE", Kind: Sell}, {Strategy: "test", Symbol: "FFF", Kind: Buy}}
	s.SwitchOff = false
	s.BrokerHealthy = false
	s.Now = at(tradingDay, 20, 0)

	for _, o := range []Order{buy(), sell()} {
		v := Check(o, s)
		if v.Passed() {
			t.Fatalf("%s passed on a bad day:\n%s", o.Kind, v)
		}
		for _, check := range []string{CheckDailyLoss, CheckOrderCount, CheckSwitch} {
			if find(t, v, check).Passed {
				t.Errorf("%s: %s passed", o.Kind, check)
			}
		}
	}
	if v := Check(protective(), s); !v.Passed() {
		t.Errorf("protective sell refused on a bad day:\n%s", v)
	}

	// Each blocker on its own, too.
	blockers := map[string]func(*Snapshot){
		"order value": func(s *Snapshot) { limitsOf(s, func(l *config.StrategyLimits) { l.MaxOrderValue = m("1.00") }) },
		"loss limit":  func(s *Snapshot) { s.PriorCloses["AAA"] = p("100.00") },
		"order count": func(s *Snapshot) {
			s.DayOrders = []DayOrder{{Strategy: "test"}, {Strategy: "test"}, {Strategy: "test"}}
		},
		"switch": func(s *Snapshot) { s.SwitchOff = false },
		"broker": func(s *Snapshot) { s.BrokerHealthy = false },
	}
	for name, block := range blockers {
		s := snapshot()
		block(&s)
		if Check(buy(), s).Passed() {
			t.Errorf("%s: buy passed", name)
		}
		if v := Check(protective(), s); !v.Passed() {
			t.Errorf("%s: protective sell refused:\n%s", name, v)
		}
	}
}

func TestSellOfMoreThanHeldIsRefused(t *testing.T) {
	for _, o := range []Order{sell(), protective()} {
		o.Quantity = o.Quantity.Add(q("5"))
		s := snapshot()
		limitsOf(&s, func(l *config.StrategyLimits) { l.MaxOrderValue = m("10000.00") })
		v := Check(o, s)
		if v.Passed() {
			t.Errorf("%s of more than held passed:\n%s", o.Kind, v)
		}
		if r := find(t, v, CheckSharesHeld); r.Passed {
			t.Errorf("%s: shares held check passed: %s", o.Kind, r.Detail)
		}
	}
}

func TestMissingDetailsRefuseWithoutRunningTheChecks(t *testing.T) {
	cases := []struct {
		name   string
		change func(*Order, *Snapshot)
		want   string
	}{
		{"no stock", func(o *Order, _ *Snapshot) { o.Symbol = "" }, "names no stock"},
		{"no kind", func(o *Order, _ *Snapshot) { o.Kind = 0 }, "is not a buy, a sell or a protective sell"},
		{"zero shares", func(o *Order, _ *Snapshot) { o.Quantity = money.Quantity{} }, "zero shares"},
		{"a fraction with whole shares", func(o *Order, _ *Snapshot) { o.Quantity = q("1.5") }, "1.5 shares, but fractional shares are off"},
		{"no limit price", func(o *Order, _ *Snapshot) { o.Price = money.Price{} }, "no limit price"},
		{"no trading date", func(o *Order, _ *Snapshot) { o.Session = time.Time{} }, "names no trading date"},
		{"no time", func(_ *Order, s *Snapshot) { s.Now = time.Time{} }, "given no time"},
		{"no calendar", func(_ *Order, s *Snapshot) { s.Calendar = nil }, "no exchange calendar"},
	}
	for _, c := range cases {
		o, s := buy(), snapshot()
		c.change(&o, &s)
		v := Check(o, s)
		if v.Passed() || len(v.Results) != 1 || v.Results[0].Check != CheckDetails || !strings.Contains(v.Results[0].Detail, c.want) {
			t.Errorf("%s: verdict = %s, want one refused %q mentioning %q", c.name, v, CheckDetails, c.want)
		}
	}
	o := protective()
	o.Price = money.Price{}
	if v := Check(o, snapshot()); v.Passed() || !strings.Contains(v.Reason(), "no stop price") {
		t.Errorf("protective sell with no stop: %s", v)
	}
	s := snapshot()
	s.Limits.FractionalShares = true
	o = buy()
	o.Quantity = q("1.5")
	if v := Check(o, s); !v.Passed() {
		t.Errorf("a fractional buy with fractional shares on refused:\n%s", v)
	}
}

// A snapshot left at its zero value, or zero limits, never lets an order
// through.
func TestZeroValuesRefuse(t *testing.T) {
	s := Snapshot{Now: at(tradingDay, 10, 0), Calendar: clock.NYSE()}
	for _, o := range []Order{buy(), sell(), protective()} {
		if v := Check(o, s); v.Passed() {
			t.Errorf("%s passed against an empty snapshot:\n%s", o.Kind, v)
		}
	}
	s = snapshot()
	s.Limits = config.Limits{}
	for _, o := range []Order{buy(), sell(), protective()} {
		v := Check(o, s)
		if v.Passed() {
			t.Errorf("%s passed with no limits:\n%s", o.Kind, v)
		}
		if !strings.Contains(v.Reason(), "is not set") {
			t.Errorf("%s: reason %q does not say a limit is not set", o.Kind, v.Reason())
		}
	}
	if (Verdict{}).Passed() {
		t.Error("an empty verdict passed")
	}
	if !strings.Contains((Verdict{}).String(), "Refused") || (Verdict{}).Reason() == "" {
		t.Error("an empty verdict does not read as refused")
	}
}

func TestVerdictText(t *testing.T) {
	s := snapshot()
	s.SwitchOff = false
	v := Check(sell(), s)
	text := v.String()
	lines := strings.Split(text, "\n")
	if len(lines) != len(v.Results) {
		t.Fatalf("%d lines for %d checks:\n%s", len(lines), len(v.Results), text)
	}
	if lines[0] != "Passed: Value of one order. The order is worth $50.00; the limit is $100.00." {
		t.Errorf("first line = %q", lines[0])
	}
	if want := "Refused: Stop switch off and broker healthy. The stop switch is on, so only protective sells go through until you reset it."; !slices.Contains(lines, want) {
		t.Errorf("no line %q in:\n%s", want, text)
	}
	if got, want := v.Reason(), "Stop switch off and broker healthy: The stop switch is on, so only protective sells go through until you reset it."; got != want {
		t.Errorf("Reason = %q, want %q", got, want)
	}
	if len(v.Refusals()) != 1 {
		t.Errorf("refusals = %v, want one", v.Refusals())
	}
}

func TestCheckIsRepeatableAndChangesNothing(t *testing.T) {
	s := snapshot()
	s.Held["CCC"] = q("8")
	s.DayOrders = []DayOrder{{Symbol: "AAA", Kind: Buy, Value: m("20.00"), Open: true}}
	first := Check(buy(), s).String()
	for range 20 {
		if got := Check(buy(), s).String(); got != first {
			t.Fatalf("verdict changed between runs:\n%s\n---\n%s", first, got)
		}
	}
	if len(s.Held) != 3 || !s.Held["AAA"].Equal(q("2")) || len(s.DayOrders) != 1 || len(s.LastCloses) != 4 {
		t.Error("the check changed its snapshot")
	}
}

func TestStandardIsTheCheck(t *testing.T) {
	var c Checker = Standard{}
	o, s := buy(), snapshot()
	if got, want := c.Check(o, s).String(), Check(o, s).String(); got != want {
		t.Errorf("Standard gave\n%s\nwant\n%s", got, want)
	}
}

func TestKindNames(t *testing.T) {
	for k, want := range map[Kind]string{Buy: "buy", Sell: "sell", ProtectiveSell: "protective sell", 0: "Kind(0)"} {
		if k.String() != want {
			t.Errorf("Kind(%d) = %q, want %q", int(k), k.String(), want)
		}
	}
}

// A paused strategy's buys are refused with the pause's reason; its sells
// and protective sells still pass, and another strategy still buys.
func TestAPausedStrategyCannotBuyButCanSell(t *testing.T) {
	s := snapshot()
	b := s.Books["test"]
	b.Paused = "test's book fell 21% from its peak."
	s.Books["test"] = b
	v := Check(buy(), s)
	if v.Passed() || !strings.Contains(v.Reason(), "fell 21% from its peak") {
		t.Fatalf("paused buy: %s", v)
	}
	for _, o := range []Order{sell(), protective()} {
		if v := Check(o, s); !v.Passed() {
			t.Errorf("paused strategy's %s refused:\n%s", o.Kind, v)
		}
	}
	other := s.Books["test"]
	other.Paused = ""
	s.Books["other"] = other
	o := buy()
	o.Strategy = "other"
	if v := Check(o, s); !find(t, v, CheckPaused).Passed {
		t.Errorf("another strategy's buy refused as paused:\n%s", v)
	}
}
