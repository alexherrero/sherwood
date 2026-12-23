package risk

import (
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/alexherrero/sherwood/internal/config"
	"github.com/alexherrero/sherwood/internal/money"
)

// every names every check, so an order carrying it overrides all it may.
var every = []string{CheckDetails, CheckStockShare, CheckOrderValue, CheckOrderCount, CheckDailyLoss, CheckHoldings,
	CheckSectorShare, CheckCash, CheckWatchlist, CheckLimitPrice, CheckSharesHeld, CheckSameDay, CheckPaused,
	CheckSwitch, CheckMarketOpen}

// A limit you set can be gone over, by name and by nothing else.
func TestALimitCanBeOverridden(t *testing.T) {
	for check, set := range map[string]func(*Order, *Snapshot){
		CheckOrderValue: func(_ *Order, s *Snapshot) {
			limitsOf(s, func(l *config.StrategyLimits) { l.MaxOrderValue = m("1.00") })
		},
		CheckOrderCount: func(_ *Order, s *Snapshot) {
			limitsOf(s, func(l *config.StrategyLimits) { l.MaxOrdersPerDay = 1 })
			s.DayOrders = []DayOrder{{Strategy: buy().Strategy, Symbol: "ZZZ", Kind: Buy, Value: m("1.00")}}
		},
		CheckStockShare: func(_ *Order, s *Snapshot) {
			limitsOf(s, func(l *config.StrategyLimits) { l.MaxStockShare = dec("0.0001") })
		},
		CheckLimitPrice: func(_ *Order, s *Snapshot) { s.Limits.MaxLimitDistance = dec("0.000001") },
		CheckWatchlist:  func(o *Order, _ *Snapshot) { o.Symbol = "NEW" },
		CheckPaused: func(_ *Order, s *Snapshot) {
			b := s.Books[buy().Strategy]
			b.Paused = "It fell too far."
			s.Books[buy().Strategy] = b
		},
	} {
		t.Run(check, func(t *testing.T) {
			o, s := buy(), snapshot()
			if set(&o, &s); check == CheckWatchlist {
				s.LastCloses["NEW"], s.PriorCloses["NEW"] = s.LastCloses[buy().Symbol], s.PriorCloses[buy().Symbol]
				s.Sectors["NEW"] = "health"
			}
			if check == CheckLimitPrice {
				o.Price = p(o.Price.Money().Add(m("0.01")).String())
			}
			v := Check(o, s)
			if r := find(t, v, check); r.Passed || !r.Limit || !v.Overridable() || v.Passed() {
				t.Fatalf("without an override: %+v\n%s", r, v)
			}
			o.Override = []string{CheckMarketOpen}
			if Check(o, s).Passed() {
				t.Error("an override of another check let it go")
			}
			o.Override = []string{check}
			v = Check(o, s)
			if !v.Passed() || v.Overridable() || len(v.Refusals()) != 0 || !strings.Contains(v.String(), "Overridden: "+check+". ") {
				t.Errorf("with the override:\n%s", v)
			}
		})
	}
}

// Nothing overrides a fact, or a limit that could not be measured.
func TestAFactIsNeverOverridden(t *testing.T) {
	for _, tc := range []struct {
		name, check string
		order       Order
		set         func(*Order, *Snapshot)
	}{
		{"no cash", CheckCash, buy(), func(_ *Order, s *Snapshot) { s.Cash = money.Money{} }},
		{"stop switch on", CheckSwitch, buy(), func(_ *Order, s *Snapshot) { s.SwitchOff = false }},
		{"broker down", CheckSwitch, buy(), func(_ *Order, s *Snapshot) { s.BrokerHealthy = false }},
		{"more than is held", CheckSharesHeld, sell(), func(o *Order, _ *Snapshot) { o.Quantity = q("9999") }},
		{"both ways in a day", CheckSameDay, buy(), func(o *Order, s *Snapshot) {
			s.DayOrders = []DayOrder{{Strategy: "other", Symbol: o.Symbol, Kind: Sell}}
		}},
		{"no last close", CheckLimitPrice, buy(), func(o *Order, s *Snapshot) { delete(s.LastCloses, o.Symbol) }},
		{"a limit not set", CheckOrderCount, buy(), func(_ *Order, s *Snapshot) {
			limitsOf(s, func(l *config.StrategyLimits) { l.MaxOrdersPerDay = 0 })
		}},
		{"no shares", CheckDetails, buy(), func(o *Order, _ *Snapshot) { o.Quantity = money.Quantity{} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o, s := tc.order, snapshot()
			tc.set(&o, &s)
			o.Override = every
			v := Check(o, s)
			if r := find(t, v, tc.check); r.Passed || r.Overridden || v.Passed() || v.Overridable() {
				t.Errorf("%+v\n%s", r, v)
			}
		})
	}
}

// An order over the day's count takes no other order's place in it, and its
// cost still comes out of the cash.
func TestAnOverriddenOrderTakesNoPlace(t *testing.T) {
	o, s := buy(), snapshot()
	limitsOf(&s, func(l *config.StrategyLimits) { l.MaxOrdersPerDay = 1 })
	other := DayOrder{Strategy: o.Strategy, Symbol: "ZZZ", Kind: Buy, Value: m("1.00"), Open: true}
	s.DayOrders = []DayOrder{other}
	if Check(o, s).Passed() {
		t.Fatal("the day's count did not refuse it")
	}
	other.Override = []string{CheckOrderCount}
	s.DayOrders = []DayOrder{other}
	if v := Check(o, s); !v.Passed() {
		t.Errorf("an order over the count took its place:\n%s", v)
	}
	other.Override, other.Value = slices.Clone(every), s.Cash
	s.DayOrders = []DayOrder{other}
	if r := find(t, Check(o, s), CheckCash); r.Passed {
		t.Errorf("the cash it promised was not counted: %+v", r)
	}
}

// Sherwood's own ceiling counts the buys that go over yours, and holds.
func TestAnOverrideNeverPassesTheHoldingsCeiling(t *testing.T) {
	o, s := buy(), snapshot()
	b := s.Books[o.Strategy]
	b.Held, b.Limits.MaxHoldings = map[string]money.Quantity{}, config.MaxHoldings-2
	for i := range config.MaxHoldings - 2 {
		b.Held["H"+strconv.Itoa(i)] = q("1")
	}
	s.Books[o.Strategy] = b
	o.Override = every
	for i := range 3 {
		o.Symbol = "NEW" + strconv.Itoa(i)
		r := checker{o: o, s: s}.holdings()
		if want := i < 2; r.Passed || r.Limit != want {
			t.Errorf("new holding %d: %+v, want overridable %t", i+1, r, want)
		}
		s.DayOrders = append(s.DayOrders, DayOrder{Strategy: o.Strategy, Symbol: o.Symbol, Kind: Buy, Open: true, Override: every})
	}
}
