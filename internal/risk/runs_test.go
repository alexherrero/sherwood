package risk

import (
	"strings"
	"testing"
	"time"
)

// An order sent at a scheduled run: the market-open rule reads the market
// hours table at the moment it is sent, extended hours included, and a
// resting stop may go at any hour. Every price here is made up.
func TestScheduledOrdersUseTheMarketHours(t *testing.T) {
	scheduled := func(o Order, send time.Time) Order {
		o.SendAt = &send
		return o
	}
	cases := []struct {
		name string
		now  time.Time
		pass bool
		says string
	}{
		{"the regular session", at(tradingDay, 10, 0), true, "regular session"},
		{"after the close, in extended hours", at(tradingDay, 16, 0), true, "extended hours"},
		{"the overnight session", at(tradingDay, 22, 30), true, "extended hours"},
		{"before the bell, in extended hours", at(tradingDay, 7, 0), true, "extended hours"},
		{"the daily pause", at(tradingDay, 20, 30), false, "pauses"},
		{"a Saturday", at(saturday, 12, 0), false, "Saturday"},
	}
	for _, c := range cases {
		s := snapshot()
		s.Now = c.now
		for _, o := range []Order{scheduled(buy(), c.now), scheduled(sell(), c.now)} {
			r := find(t, Check(o, s), CheckMarketOpen)
			if r.Passed != c.pass || !strings.Contains(r.Detail, c.says) {
				t.Errorf("%s, %s: %v %q; want %v naming %q", c.name, o.Kind, r.Passed, r.Detail, c.pass, c.says)
			}
		}
		if r := find(t, Check(scheduled(protective(), c.now), s), CheckMarketOpen); !r.Passed {
			t.Errorf("%s: a resting stop was refused: %s", c.name, r.Detail)
		}
	}

	// At preview the send run only has to be still ahead.
	s := snapshot()
	s.Preview = true
	if r := find(t, Check(scheduled(buy(), at(tradingDay, 16, 0)), s), CheckMarketOpen); !r.Passed || !strings.Contains(r.Detail, "16:00 ET") {
		t.Errorf("preview before the run: %v %q", r.Passed, r.Detail)
	}
	if r := find(t, Check(scheduled(buy(), at(tradingDay, 9, 45)), s), CheckMarketOpen); r.Passed {
		t.Errorf("preview after the run passed: %q", r.Detail)
	}

	// An unscheduled buy at 16:00 is still held to the regular session.
	s = snapshot()
	s.Now = at(tradingDay, 16, 0)
	if r := find(t, Check(buy(), s), CheckMarketOpen); r.Passed {
		t.Errorf("an unscheduled buy after the close passed: %q", r.Detail)
	}
}

// A limit sell is valued at its limit and its limit is measured against the
// last checked price, as a buy's is.
func TestALimitSellChecksItsLimit(t *testing.T) {
	s := snapshot()
	o := sell()
	o.Price = p("49.50")
	v := Check(o, s)
	if r := find(t, v, CheckLimitPrice); !r.Passed {
		t.Errorf("a limit 1%% under the close: %s", r.Detail)
	}
	if !v.Passed() {
		t.Errorf("the limit sell failed: %s", v)
	}
	o.Price = p("40.00")
	if r := find(t, Check(o, s), CheckLimitPrice); r.Passed {
		t.Errorf("a limit 20%% under the close passed: %s", r.Detail)
	}
	for _, r := range Check(sell(), s).Results {
		if r.Check == CheckLimitPrice {
			t.Error("a sell at the open ran the limit-price check")
		}
	}
}
