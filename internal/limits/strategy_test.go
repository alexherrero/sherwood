package limits

import (
	"context"
	"errors"
	"testing"
)

// Every value here is made up.

func TestOneStrategysLimitIsTightenedAlone(t *testing.T) {
	ctx := context.Background()
	st := open(t)
	s := example(t, hashA)
	read := func() map[string]StrategyApplied {
		t.Helper()
		a, err := ReadStrategies(ctx, st.Reader(), s)
		if err != nil {
			t.Fatal(err)
		}
		return a
	}
	// example-pullback sets its own 50.00; example-trend inherits 100.00.
	for _, c := range []struct {
		strategy, key, value string
		want                 error
	}{
		{"example-pullback", "max_order_value", "60.00", ErrLooser},
		{"example-pullback", "max_order_value", "50", ErrSame},
		{"example-pullback", "max_order_value", "0", ErrInvalid},
		{"example-pullback", "max_holdings", "6", ErrLooser},
		{"example-pullback", "max_loss_from_peak", "1", ErrInvalid},
		{"example-pullback", "max_sector_share", "0.40", ErrLooser},
		{"example-pullback", "daily_loss_limit", "20", ErrSame},
		{"example-pullback", "max_order_book", "0.10", ErrUnknown},
		{"nobody", "max_order_value", "10.00", ErrUnknown},
	} {
		if _, err := TightenStrategy(ctx, st, s, t0, c.strategy, c.key, c.value); !errors.Is(err, c.want) {
			t.Errorf("%s %s %s: err = %v, want %v", c.strategy, c.key, c.value, err, c.want)
		}
	}
	if n := rows(t, st, Phone); n != 0 {
		t.Fatalf("%d phone rows after refusals, want 0", n)
	}

	c, err := TightenStrategy(ctx, st, s, t0, "example-pullback", "max_order_value", "40")
	if err != nil {
		t.Fatal(err)
	}
	if c.Setting != "strategies.example-pullback.max_order_value" || c.Old != "50.00" || c.New != "40.00" {
		t.Fatalf("change = %+v", c)
	}
	a := read()
	if got := a["example-pullback"].Limits.MaxOrderValue.String(); got != "40.00" {
		t.Errorf("example-pullback's order value in force is %s, want 40.00", got)
	}
	if got := a["example-trend"].Limits.MaxOrderValue.String(); got != "100.00" {
		t.Errorf("example-trend's order value is %s, want the top level's 100.00", got)
	}
	if _, ok := a["example-pullback"].Tightened["max_order_value"]; !ok {
		t.Error("the tightening is not reported")
	}
	if got := effective(t, st, s).MaxOrderValue.String(); got != "100.00" {
		t.Errorf("the top-level order value is %s, want 100.00", got)
	}

	// An inherited limit tightened for one strategy becomes its own, and a
	// later, tighter top-level value still reaches it.
	if _, err := TightenStrategy(ctx, st, s, t0, "example-trend", "max_orders_per_day", "2"); err != nil {
		t.Fatal(err)
	}
	if _, err := Tighten(ctx, st, s, t0, OrdersPerDay, "1"); err != nil {
		t.Fatal(err)
	}
	a = read()
	if got := a["example-trend"].Limits.MaxOrdersPerDay; got != 1 {
		t.Errorf("example-trend's orders a day is %d, want the tighter top level's 1", got)
	}
	if got := a["example-pullback"].Limits.MaxOrdersPerDay; got != 1 {
		t.Errorf("example-pullback's orders a day is %d, want 1", got)
	}

	// A strategy's daily loss limit and sector share are tightened alone
	// too; the sector limit can be tightened from the top level's.
	if _, err := TightenStrategy(ctx, st, s, t0, "example-pullback", "daily_loss_limit", "15.00"); err != nil {
		t.Fatal(err)
	}
	if _, err := TightenStrategy(ctx, st, s, t0, "example-trend", "max_sector_share", "0.20"); err != nil {
		t.Fatal(err)
	}
	a = read()
	if got := a["example-pullback"].Limits.DailyLossLimit.String(); got != "15.00" {
		t.Errorf("example-pullback's daily loss limit is %s, want 15.00", got)
	}
	if got := a["example-trend"].Limits.DailyLossLimit.String(); got != "50.00" {
		t.Errorf("example-trend's daily loss limit is %s, want the top level's 50.00", got)
	}
	if got := a["example-trend"].Limits.MaxSectorShare; got == nil || got.String() != "0.20" {
		t.Errorf("example-trend's sector share is %v, want 0.20", got)
	}
	if got := a["example-pullback"].Limits.MaxSectorShare; got == nil || got.String() != "0.30" {
		t.Errorf("example-pullback's sector share is %v, want the top level's 0.30", got)
	}

	// A top-level tightening caps a strategy that sets its own value above
	// it.
	if _, err := Tighten(ctx, st, s, t0, OrderValue, "30"); err != nil {
		t.Fatal(err)
	}
	a = read()
	if got := a["example-pullback"].Limits.MaxOrderValue.String(); got != "30.00" {
		t.Errorf("example-pullback's own order value is %s under a top-level 30.00, want 30.00", got)
	}

	// A new strategy file clears them.
	s2 := example(t, hashB)
	if _, err := Record(ctx, st, s2, t0); err != nil {
		t.Fatal(err)
	}
	a, err = ReadStrategies(ctx, st.Reader(), s2)
	if err != nil {
		t.Fatal(err)
	}
	if got := a["example-pullback"].Limits.MaxOrderValue.String(); got != "50.00" {
		t.Errorf("after a new file example-pullback's order value is %s, want the file's 50.00", got)
	}
}

func TestStrategySettingNamesRoundTrip(t *testing.T) {
	for _, c := range []struct{ strategy, key string }{{"swing", "max_order_value"}, {"a.b", "max_loss_from_peak"},
		{"swing", "daily_loss_limit"}, {"swing", "max_sector_share"}} {
		if s, k, ok := ParseStrategySetting(StrategySetting(c.strategy, c.key)); !ok || s != c.strategy || k != c.key {
			t.Errorf("%s/%s round-trips to %q %q %v", c.strategy, c.key, s, k, ok)
		}
	}
	for _, bad := range []string{"limits.max_order_value", "strategies.swing", "strategies.swing.max_order_book", "strategies..max_holdings"} {
		if _, _, ok := ParseStrategySetting(bad); ok {
			t.Errorf("%q parsed as a strategy setting", bad)
		}
	}
}
