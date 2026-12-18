package backtest

import (
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/alexherrero/sherwood/internal/coins"
	"github.com/alexherrero/sherwood/internal/config"
	"github.com/alexherrero/sherwood/internal/prices"
	"github.com/alexherrero/sherwood/internal/research"
	"github.com/alexherrero/sherwood/internal/rules"
)

// LoadResearchDir reads each stock's research file, dir/<SYMBOL>.research.json,
// as "sherwood fetch-bars" writes it for a strategy with filter rules. A
// stock without one is left out; coins are skipped.
func LoadResearchDir(dir string, symbols []string) (map[string]*research.Data, error) {
	out := map[string]*research.Data{}
	for _, sym := range slices.Sorted(slices.Values(symbols)) {
		if _, done := out[sym]; done || coins.IsSymbol(sym) {
			continue
		}
		if err := prices.CheckSymbol(sym); err != nil {
			return nil, err
		}
		b, err := readFile(filepath.Join(dir, sym+research.FileSuffix))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("%s: %w", sym, err)
		}
		d, err := research.ReadFile(sym, strings.NewReader(string(b)))
		if err != nil {
			return nil, err
		}
		out[sym] = d
	}
	return out, nil
}

// Which filters read which data.
var (
	dividendFilters = []string{config.RuleDividendHistory, config.RuleDividendNoCut, config.RuleMinDividendYield,
		config.RuleMaxPayoutRatio}
	secFilters = []string{config.RuleMaxPayoutRatio, config.RuleMaxPE, config.RuleMinReturnOnEquity,
		config.RuleMaxDebtToEquity, config.RulePositiveFreeCash}
)

// researchNotes says, for a strategy with filter rules, which stocks' data
// starts after the replay's first day or is missing, so their filters fail
// on days the real data would have passed.
func researchNotes(cfg Config, def config.StrategyDef, set rules.Set, first time.Time) []string {
	if len(set.Filters) == 0 {
		return nil
	}
	uses := func(types []string) bool {
		return slices.ContainsFunc(def.Rules, func(r config.Rule) bool { return slices.Contains(types, r.Type) })
	}
	divs, sec := uses(dividendFilters), uses(secFilters)
	day := func(t time.Time) string { return t.Format(time.DateOnly) }
	var notes []string
	for _, sym := range slices.Compact(slices.Sorted(slices.Values(def.Stocks))) {
		if coins.IsSymbol(sym) {
			continue
		}
		d := cfg.Research[sym]
		if d == nil {
			notes = append(notes, sym+": no research file, so every filter fails it")
			continue
		}
		if divs && (d.DividendsFrom.IsZero() || d.DividendsFrom.After(first)) {
			notes = append(notes, fmt.Sprintf("%s: its dividend records start %s, after the first day", sym, orUnknown(d.DividendsFrom, day)))
		}
		if !sec {
			continue
		}
		if len(d.Facts) == 0 {
			notes = append(notes, fmt.Sprintf("%s: no SEC figures (%s)", sym, d.SEC.Detail))
			continue
		}
		earliest := d.Facts[0].Filed
		for _, f := range d.Facts {
			if f.Filed.Before(earliest) {
				earliest = f.Filed
			}
		}
		if earliest.After(first) {
			notes = append(notes, fmt.Sprintf("%s: its SEC figures start with a filing of %s, after the first day", sym, day(earliest)))
		}
	}
	return notes
}

func orUnknown(t time.Time, f func(time.Time) string) string {
	if t.IsZero() {
		return "on an unknown date"
	}
	return "on " + f(t)
}
