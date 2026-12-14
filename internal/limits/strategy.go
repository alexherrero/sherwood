package limits

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/alexherrero/sherwood/internal/config"
	"github.com/alexherrero/sherwood/internal/money"
	"github.com/alexherrero/sherwood/internal/store"
)

// Each strategy's own limits can be tightened from the phone app too. Such a
// tightening is recorded under the setting strategies.<strategy>.<limit>,
// such as strategies.swing.max_order_value, and like a top-level tightening
// it lasts until the strategy file changes.

const strategyPrefix = "strategies."

// StrategySpec describes one of a strategy's limits the app can tighten.
type StrategySpec struct {
	// Key is the limit's name in the strategy's limits block, such as
	// max_order_value.
	Key string
	// Words is the limit in a few plain words.
	Words string
	Kind  Kind
	// Optional is true for a limit that may be unset (no limit).
	Optional bool
	get      func(config.StrategyLimits) string
	set      func(*config.StrategyLimits, string)
}

var strategySpecs = []StrategySpec{
	{Key: "max_holdings", Words: "Most holdings", Kind: Count,
		get: func(l config.StrategyLimits) string { return strconv.Itoa(min(l.MaxHoldings, config.MaxHoldings)) },
		set: func(l *config.StrategyLimits, v string) { l.MaxHoldings, _ = strconv.Atoi(v) }},
	{Key: "max_order_value", Words: "Largest order", Kind: Amount,
		get: func(l config.StrategyLimits) string { return l.MaxOrderValue.String() },
		set: func(l *config.StrategyLimits, v string) { l.MaxOrderValue = money.MustParseMoney(v) }},
	{Key: "max_stock_share", Words: "Largest share of its book in one stock", Kind: Share,
		get: func(l config.StrategyLimits) string { return decimalText(l.MaxStockShare) },
		set: func(l *config.StrategyLimits, v string) { l.MaxStockShare = config.MustDecimal(v) }},
	{Key: "max_orders_per_day", Words: "Most orders a day", Kind: Count,
		get: func(l config.StrategyLimits) string { return strconv.Itoa(l.MaxOrdersPerDay) },
		set: func(l *config.StrategyLimits, v string) { l.MaxOrdersPerDay, _ = strconv.Atoi(v) }},
	{Key: "max_loss_from_peak", Words: "Pauses after a fall from its peak of", Kind: ShareBelowOne,
		get: func(l config.StrategyLimits) string { return decimalText(l.MaxLossFromPeak) },
		set: func(l *config.StrategyLimits, v string) { l.MaxLossFromPeak = config.MustDecimal(v) }},
	{Key: "daily_loss_limit", Words: "Stops for a day after losing", Kind: Amount,
		get: func(l config.StrategyLimits) string { return l.DailyLossLimit.String() },
		set: func(l *config.StrategyLimits, v string) { l.DailyLossLimit = money.MustParseMoney(v) }},
	{Key: "max_sector_share", Words: "Largest share of its book in one sector", Kind: Share, Optional: true,
		get: func(l config.StrategyLimits) string {
			if l.MaxSectorShare == nil {
				return ""
			}
			return decimalText(*l.MaxSectorShare)
		},
		set: func(l *config.StrategyLimits, v string) {
			if v == "" {
				l.MaxSectorShare = nil
				return
			}
			d := config.MustDecimal(v)
			l.MaxSectorShare = &d
		}},
}

// StrategySpecs returns a strategy's tightenable limits, in the order
// Settings shows them.
func StrategySpecs() []StrategySpec { return append([]StrategySpec(nil), strategySpecs...) }

// LookupStrategy returns the strategy limit named key.
func LookupStrategy(key string) (StrategySpec, bool) {
	for _, s := range strategySpecs {
		if s.Key == key {
			return s, true
		}
	}
	return StrategySpec{}, false
}

// Value returns the limit's value in l as text.
func (s StrategySpec) Value(l config.StrategyLimits) string { return s.get(l) }

// spec is s as a Spec, to parse and compare values.
func (s StrategySpec) spec(setting string) Spec {
	return Spec{Name: Name(setting), Words: s.Words, Kind: s.Kind, Optional: s.Optional}
}

// StrategySetting is the settings_changes name of strategy's limit key.
func StrategySetting(strategy, key string) string { return strategyPrefix + strategy + "." + key }

// ParseStrategySetting splits a StrategySetting name. A strategy's name may
// hold dots; a limit's key never does.
func ParseStrategySetting(name string) (strategy, key string, ok bool) {
	rest, found := strings.CutPrefix(name, strategyPrefix)
	if !found {
		return "", "", false
	}
	i := strings.LastIndexByte(rest, '.')
	if i <= 0 {
		return "", "", false
	}
	if _, known := LookupStrategy(rest[i+1:]); !known {
		return "", "", false
	}
	return rest[:i], rest[i+1:], true
}

// StrategyApplied is one strategy's limits in force and, for each limit
// tightened from the phone app, the tightening that set it.
type StrategyApplied struct {
	Limits    config.StrategyLimits
	Tightened map[string]Change
}

// fromTop names the top-level limits that are each strategy's default, by
// the strategy limit they stand for.
var fromTop = map[Name]string{OrderValue: "max_order_value", StockShare: "max_stock_share", OrdersPerDay: "max_orders_per_day",
	DailyLoss: "daily_loss_limit", SectorShare: "max_sector_share"}

// ReadStrategies returns each strategy's limits in force, by name. A
// strategy's limits start from the strategy file: its own, and the
// top-level limits in force for those it leaves out
// (config.StrategyLimits.Under). A top-level limit tightened from the phone
// app caps every strategy above its new value, even one that sets its own.
// Then the phone's tightenings of that strategy apply. Only tightenings
// recorded since the file's hash was last recorded count. A limit tightened
// for the strategy counts as its own.
func ReadStrategies(ctx context.Context, q Querier, s *config.Strategy) (map[string]StrategyApplied, error) {
	top, err := Read(ctx, q, s)
	if err != nil {
		return nil, err
	}
	out := make(map[string]StrategyApplied, len(s.Strategies))
	for _, d := range s.Strategies {
		l := d.Limits.Under(top.Limits)
		l.Own = slices.Clone(l.Own)
		for name := range top.Tightened {
			key, ok := fromTop[name]
			if !ok {
				continue
			}
			spec, _ := Lookup(name)
			ss, _ := LookupStrategy(key)
			v := spec.get(top.Limits)
			if t, err := spec.tighter(v, ss.get(l)); err != nil {
				return nil, err
			} else if t {
				ss.set(&l, v)
			}
		}
		out[d.Name] = StrategyApplied{Limits: l, Tightened: map[string]Change{}}
	}
	from, err := anchor(ctx, q, s.Hash)
	if err != nil || from == 0 {
		return out, err
	}
	rows, err := q.QueryContext(ctx,
		`SELECT id, changed_at, setting, old_value, new_value FROM settings_changes
		 WHERE source = ? AND id > ? AND setting LIKE 'strategies.%' ORDER BY id`, string(Phone), from)
	if err != nil {
		return nil, fmt.Errorf("limits: reading strategy tightenings: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		c, err := scanChange(rows, Phone)
		if err != nil {
			return nil, err
		}
		name, key, ok := ParseStrategySetting(c.Setting)
		a, known := out[name]
		if !ok || !known {
			return nil, fmt.Errorf("%w: %s is not a strategy limit the phone app can tighten", ErrCorrupt, c.Setting)
		}
		ss, _ := LookupStrategy(key)
		sp := ss.spec(c.Setting)
		if _, err := sp.parse(c.New, top.Limits); err != nil {
			return nil, fmt.Errorf("%w: change %d: %w", ErrCorrupt, c.ID, err)
		}
		t, err := sp.tighter(c.New, ss.get(a.Limits))
		if err != nil {
			return nil, err
		}
		if t {
			ss.set(&a.Limits, c.New)
			if !slices.Contains(a.Limits.Own, key) {
				a.Limits.Own = append(a.Limits.Own, key)
			}
			a.Tightened[key] = c
			out[name] = a
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("limits: reading strategy tightenings: %w", err)
	}
	return out, nil
}

// StrategiesInForce is ReadStrategies without the tightenings: each
// strategy's limits in force, for the risk check.
func StrategiesInForce(ctx context.Context, q Querier, s *config.Strategy) (map[string]config.StrategyLimits, error) {
	a, err := ReadStrategies(ctx, q, s)
	if err != nil {
		return nil, err
	}
	out := make(map[string]config.StrategyLimits, len(a))
	for name, sa := range a {
		out[name] = sa.Limits
	}
	return out, nil
}

// WatchNeedsSector reports whether a stock added to the watchlist needs a
// sector: whether a strategy that includes the watchlist has a sector limit
// in force.
func WatchNeedsSector(ctx context.Context, q Querier, s *config.Strategy) (bool, error) {
	in, err := StrategiesInForce(ctx, q, s)
	if err != nil {
		return false, err
	}
	for _, d := range s.Strategies {
		if d.IncludeWatchlist && in[d.Name].MaxSectorShare != nil {
			return true, nil
		}
	}
	return false, nil
}

// TightenStrategy records a tightening of one of strategy's limits from the
// phone app. It refuses, as Tighten does, an unknown strategy or limit
// (ErrUnknown), a value that is not valid (ErrInvalid), one equal to the limit
// in force (ErrSame) and one that would loosen it (ErrLooser).
func TightenStrategy(ctx context.Context, st *store.Store, s *config.Strategy, at time.Time, strategy, key, text string) (Change, error) {
	ss, ok := LookupStrategy(key)
	if !ok {
		return Change{}, fmt.Errorf("%w: %s", ErrUnknown, key)
	}
	if !slices.ContainsFunc(s.Strategies, func(d config.StrategyDef) bool { return d.Name == strategy }) {
		return Change{}, fmt.Errorf("%w: the strategy file has no strategy %q", ErrUnknown, strategy)
	}
	setting := StrategySetting(strategy, key)
	sp := ss.spec(setting)
	var c Change
	err := write(ctx, st, func(tx *sql.Tx) error {
		if _, err := record(ctx, tx, s, at); err != nil {
			return err
		}
		top, err := Effective(ctx, tx, s)
		if err != nil {
			return err
		}
		all, err := ReadStrategies(ctx, tx, s)
		if err != nil {
			return err
		}
		v, err := sp.parse(text, top)
		if err != nil {
			return err
		}
		cur := ss.get(all[strategy].Limits)
		t, err := sp.tighter(v, cur)
		if err != nil {
			return err
		}
		if !t {
			if same, _ := sp.tighter(cur, v); !same {
				return fmt.Errorf("%w: %s's %s is already %s", ErrSame, strategy, ss.Words, cur)
			}
			return fmt.Errorf("%w: %s's %s is %s now, and %s would loosen it; edit %s's limits in the strategy file on the NAS",
				ErrLooser, strategy, ss.Words, cur, v, strategy)
		}
		id, err := insert(ctx, tx, at, setting, cur, v, Phone)
		if err != nil {
			return err
		}
		c = Change{ID: id, Setting: setting, Old: cur, New: v, Source: Phone, At: at}
		return nil
	})
	return c, err
}
