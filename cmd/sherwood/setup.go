package main

// The setup subcommands. The setup skill (.claude/skills/strategy-setup) runs
// these on the Mac while it writes a strategy file: "rules" lists the rule
// library, "check-strategy" validates a file exactly as start-up does, and
// "fetch-bars" writes the back-tester's bars folder from the same source and
// split adjustment the after-close job uses. None of them opens a database,
// reads the settings file, starts the broker helper or reaches the NAS.

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/shopspring/decimal"

	"github.com/alexherrero/sherwood/internal/clock"
	"github.com/alexherrero/sherwood/internal/coins"
	"github.com/alexherrero/sherwood/internal/config"
	"github.com/alexherrero/sherwood/internal/prices"
	"github.com/alexherrero/sherwood/internal/research"
	"github.com/alexherrero/sherwood/internal/rules"
	"github.com/alexherrero/sherwood/internal/secret"
)

const (
	rulesCommand         = "rules"
	checkStrategyCommand = "check-strategy"
	fetchBarsCommand     = "fetch-bars"

	// envTiingoToken can hold the Tiingo token for fetch-bars on the Mac. It
	// is read from the environment or a token file, never from a flag, so it
	// never sits in shell history or a process list.
	envTiingoToken = "SHERWOOD_TIINGO_TOKEN"
)

// runRules prints every rule type with its kind, what it does and each
// setting's accepted values, so the skill always works from the library the
// binary was built with.
func runRules(e env, args []string) error {
	fs := flag.NewFlagSet("sherwood rules", flag.ContinueOnError)
	fs.SetOutput(e.stderr)
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("rules: unexpected argument %q", fs.Arg(0))
	}
	w := e.stdout
	for i, d := range rules.Definitions() {
		if i > 0 {
			fmt.Fprintln(w)
		}
		fmt.Fprintf(w, "%s (%s rule)\n  %s\n", d.Type, d.Kind, d.Summary)
		for _, s := range d.Settings {
			fmt.Fprintf(w, "  %s (%s): %s\n", s.Name, s.Range(), s.Doc)
		}
	}
	fmt.Fprintln(w)
	fmt.Fprintln(w, "Every setting is required. Within one strategy: at most one sizing rule (without one, only trend_blend buys),")
	fmt.Fprintln(w, "size_by_risk needs a fixed_stop or trailing_stop beside it, slow_days must exceed fast_days,")
	fmt.Fprintln(w, "exit_rank must be at least top, and momentum_ranking's top must be below the number of stocks.")
	fmt.Fprintln(w, "buy_and_hold cannot sit beside another signal or ranking rule, and a strategy using it cannot set")
	fmt.Fprintln(w, "include_watchlist. trend_blend sizes its own orders, so it must be its strategy's only rule, over exactly")
	fmt.Fprintln(w, "one stock or fund, with no runs.")
	fmt.Fprintln(w)
	fmt.Fprintln(w, "Filter rules hold back a buy or add when the stock fails them, and never sell. They read each stock's")
	fmt.Fprintln(w, "dividend record and SEC figures as known on the day; a stock without them fails. On the NAS the")
	fmt.Fprintln(w, "SEC figures need research.sec_contact in the settings file; for a back-test, fetch-bars writes them")
	fmt.Fprintln(w, "with -sec-contact.")
	fmt.Fprintln(w)
	fmt.Fprintln(w, "Each strategy also sets capital, the dollars it starts with from the account's unassigned cash, such as")
	fmt.Fprintln(w, "capital: \"1000.00\", and its own limits, measured against its own book only: max_holdings (required),")
	fmt.Fprintln(w, "and any of "+strings.Join(strategyLimitKeys, ", ")+",")
	fmt.Fprintln(w, "each taken from the file's top-level limits when the strategy leaves it out.")
	return nil
}

// runCheckStrategy loads a strategy file with the same loader and rule checks
// start-up uses, and prints a short summary. Any problem is returned, so the
// command exits non-zero and names every field at fault.
func runCheckStrategy(e env, args []string) error {
	fs := flag.NewFlagSet("sherwood check-strategy", flag.ContinueOnError)
	fs.SetOutput(e.stderr)
	strategyPath := fs.String("strategy", orDefault(e.getenv(envStrategy), defaultStrategy),
		"path to the strategy file (env "+envStrategy+")")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("check-strategy: unexpected argument %q", fs.Arg(0))
	}
	strategy, err := config.LoadStrategy(*strategyPath)
	if err != nil {
		return fmt.Errorf("check-strategy: %w", err)
	}
	if err := rules.Validate(strategy); err != nil {
		return fmt.Errorf("check-strategy: %w", err)
	}
	w := e.stdout
	fmt.Fprintf(w, "%s is valid. sherwood would start with it.\n", *strategyPath)
	fmt.Fprintf(w, "strategy hash: %s\n", strategy.Hash)
	for _, def := range strategy.Strategies {
		types := make([]string, len(def.Rules))
		kinds := map[rules.Kind]bool{}
		for i, r := range def.Rules {
			types[i] = r.Type
			if d, ok := rules.Lookup(r.Type); ok {
				kinds[d.Kind] = true
			}
		}
		fmt.Fprintf(w, "- %s: capital %s, stocks %s, rules %s\n",
			def.Name, def.Capital, strings.Join(def.Stocks, ", "), strings.Join(types, ", "))
		fmt.Fprintf(w, "  limits, against %s's book: %s\n", def.Name, describeLimits(def.Limits))
		if def.IncludeWatchlist {
			fmt.Fprintf(w, "  include_watchlist: %s also runs its rules over the watchlist (%s) and any stock added to it from the app.\n",
				def.Name, strings.Join(strategy.Watchlist, ", "))
		}
		if kinds[rules.KindFilter] {
			fmt.Fprintf(w, "  filters: %s buys only stocks that pass its filter rules, read from each stock's dividend record and SEC figures; "+
				"set research.sec_contact on the NAS so they are fetched.\n", def.Name)
		}
		blend := slices.Contains(types, config.RuleTrendBlend) // it sizes its own orders
		if !kinds[rules.KindSizing] && !blend {
			fmt.Fprintf(w, "  note: %s has no sizing rule, so it never buys.\n", def.Name)
		}
		if !kinds[rules.KindStop] {
			fmt.Fprintf(w, "  note: %s has no stop rule, so its holdings get no protective stop.\n", def.Name)
		}
		if !kinds[rules.KindSignal] && !kinds[rules.KindRanking] {
			fmt.Fprintf(w, "  note: %s has no signal or ranking rule, so nothing tells it when to buy.\n", def.Name)
		}
	}
	return nil
}

// strategyLimitKeys are the limits a strategy may set for itself besides
// max_holdings, which it must.
var strategyLimitKeys = []string{"max_order_value", "max_stock_share", "max_orders_per_day", "max_loss_from_peak",
	"daily_loss_limit", "max_sector_share"}

// describeLimits lists a strategy's limits in force, marking those taken
// from the top level.
func describeLimits(l config.StrategyLimits) string {
	sector := "none"
	if l.MaxSectorShare != nil {
		sector = l.MaxSectorShare.String()
	}
	values := map[string]string{
		"max_order_value": l.MaxOrderValue.String(), "max_stock_share": l.MaxStockShare.String(),
		"max_orders_per_day": fmt.Sprint(l.MaxOrdersPerDay), "max_loss_from_peak": l.MaxLossFromPeak.String(),
		"daily_loss_limit": l.DailyLossLimit.String(), "max_sector_share": sector,
	}
	parts := []string{fmt.Sprintf("max_holdings %d", l.MaxHoldings)}
	for _, k := range strategyLimitKeys {
		p := k + " " + values[k]
		if !slices.Contains(l.Own, k) {
			p += " (top level)"
		}
		parts = append(parts, p)
	}
	return strings.Join(parts, ", ")
}

// runFetchBars writes one <SYMBOL>.csv per stock in the strategy file into a
// folder, in the format "sherwood backtest -bars" reads. The bars come from
// Tiingo, split-adjusted by the same code the after-close job uses (splits
// only, not dividends). Each stock costs one request; Tiingo's free plan
// allows 50 an hour.
func runFetchBars(ctx context.Context, e env, args []string) error {
	fs := flag.NewFlagSet("sherwood fetch-bars", flag.ContinueOnError)
	fs.SetOutput(e.stderr)
	strategyPath := fs.String("strategy", orDefault(e.getenv(envStrategy), defaultStrategy),
		"path to the strategy file whose stocks are fetched (env "+envStrategy+")")
	outDir := fs.String("out", "", "folder to write <SYMBOL>.csv files into; created if missing (required)")
	fromText := fs.String("from", "", "first date to fetch, YYYY-MM-DD (required)")
	toText := fs.String("to", "", "last date to fetch, YYYY-MM-DD (default: the last trading date that has closed)")
	tokenFile := fs.String("token-file", "", "file holding the Tiingo token, readable only by you (default: env "+envTiingoToken+")")
	interval := fs.String("crypto-interval", "", "fetch each coin's intraday bars at this Tiingo frequency, such as 30min or 1hour, for a back-test at run times (default: daily bars)")
	chunkDays := fs.Int("chunk-days", defaultChunkDays, "days of a coin's intraday bars asked for in one request, with -crypto-interval")
	secContact := fs.String("sec-contact", "", "your name and email, sent to the SEC as it asks, to fetch the SEC figures the filter rules read (default: env "+envSECContact+")")
	noResearch := fs.Bool("no-research", false, "write no research files, saving one Tiingo request a stock: the back-test then counts no dividends, and every filter rule fails")
	fs.Usage = func() {
		fmt.Fprintln(fs.Output(), "Usage: sherwood fetch-bars -out DIR -from DATE [-to DATE] [-strategy FILE] [-token-file FILE] [-sec-contact CONTACT] [-no-research] [-crypto-interval FREQ [-chunk-days N]]")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("fetch-bars: unexpected argument %q", fs.Arg(0))
	}
	if *outDir == "" {
		return errors.New("fetch-bars: -out is required")
	}
	if *fromText == "" {
		return errors.New("fetch-bars: -from is required")
	}
	from, err := parseDate(fetchBarsCommand, "from", *fromText)
	if err != nil {
		return err
	}
	to, err := parseDate(fetchBarsCommand, "to", *toText)
	if err != nil {
		return err
	}
	if to.IsZero() {
		if to, err = lastClosedDate(e.clock.Now()); err != nil {
			return fmt.Errorf("fetch-bars: %w", err)
		}
	}
	if from.After(to) {
		return fmt.Errorf("fetch-bars: -from %s is after -to %s", from.Format(clock.DateLayout), to.Format(clock.DateLayout))
	}
	if *chunkDays < 1 || *chunkDays > 366 {
		return errors.New("fetch-bars: -chunk-days must be from 1 to 366")
	}

	token, err := readTiingoToken(e, *tokenFile)
	if err != nil {
		return err
	}
	strategy, err := config.LoadStrategy(*strategyPath)
	if err != nil {
		return fmt.Errorf("fetch-bars: %w", err)
	}
	// The bars cover what a backtest runs over, the file's watchlist
	// included for a strategy that opts in to it.
	strategy = strategy.WithWatchlist(strategy.Watchlist)
	var symbols []string
	for _, def := range strategy.Strategies {
		symbols = append(symbols, def.Stocks...)
	}
	slices.Sort(symbols)
	symbols = slices.Compact(symbols)

	var source prices.Source = &prices.Tiingo{Token: token}
	if e.priceSources != nil {
		source, _ = e.priceSources(config.PriceKeys{TiingoToken: token})
	}
	if err := os.MkdirAll(*outDir, 0o700); err != nil {
		return fmt.Errorf("fetch-bars: %w", err)
	}
	for _, sym := range symbols {
		if *interval != "" && coins.IsSymbol(sym) {
			n, err := fetchIntraday(ctx, source, sym, *interval, from, to, *chunkDays, *outDir)
			if err != nil {
				return fmt.Errorf("fetch-bars: %s: %w", sym, err)
			}
			fmt.Fprintf(e.stdout, "%s: %d %s bars from %s to %s\n", sym, n, *interval, from.Format(clock.DateLayout), to.Format(clock.DateLayout))
			continue
		}
		bars, err := source.DailyBars(ctx, sym, from, to)
		if err != nil {
			return fmt.Errorf("fetch-bars: %s: %w", sym, err)
		}
		if len(bars) == 0 {
			return fmt.Errorf("fetch-bars: %s: %w between %s and %s", sym, prices.ErrNoData,
				from.Format(clock.DateLayout), to.Format(clock.DateLayout))
		}
		if err := writeBarsFile(filepath.Join(*outDir, sym+".csv"), bars); err != nil {
			return fmt.Errorf("fetch-bars: %s: %w", sym, err)
		}
		fmt.Fprintf(e.stdout, "%s: %d bars from %s to %s\n", sym, len(bars), bars[0].DateString(), bars[len(bars)-1].DateString())
	}
	fmt.Fprintf(e.stdout, "wrote %d bars files to %s (split-adjusted, not dividend-adjusted)\n", len(symbols), *outDir)
	if *noResearch {
		return nil
	}
	contact := *secContact
	if contact == "" {
		contact = strings.TrimSpace(e.getenv(envSECContact))
	}
	return fetchResearchFiles(ctx, e, source, contact, hasFilters(strategy), symbols, to, *outDir)
}

// envSECContact can hold fetch-bars' -sec-contact.
const envSECContact = "SHERWOOD_SEC_CONTACT"

// hasFilters reports whether any strategy has a filter rule.
func hasFilters(s *config.Strategy) bool {
	for _, def := range s.Strategies {
		for _, r := range def.Rules {
			if d, ok := rules.Lookup(r.Type); ok && d.Kind == rules.KindFilter {
				return true
			}
		}
	}
	return false
}

// fetchResearchFiles writes each stock's research file beside its bars, for
// a back-test's filter rules and the dividends it pays on holdings: its
// dividends and splits over the long reach, from the price source, and its
// SEC figures when contact is set. Each stock costs one more price request
// and, with a contact, one SEC request. filters says whether any strategy
// has a filter rule, which the SEC figures are for.
func fetchResearchFiles(ctx context.Context, e env, source prices.Source, contact string, filters bool,
	symbols []string, to time.Time, dir string) error {
	if !slices.ContainsFunc(symbols, func(sym string) bool { return !coins.IsSymbol(sym) }) {
		return nil // coins pay no dividends and have no SEC figures
	}
	actions, ok := source.(research.ActionSource)
	switch {
	case !ok && filters:
		return errors.New("fetch-bars: the price source gives no dividends")
	case !ok:
		fmt.Fprintf(e.stdout, "the price source gives no dividends, so no research files were written and the back-test counts no dividends\n")
		return nil
	}
	var sec *research.EDGAR
	var companies map[string]research.Company
	if contact == "" {
		if filters {
			fmt.Fprintf(e.stdout, "no -sec-contact: the research files hold no SEC figures, so the filters that read them fail every buy\n")
		}
	} else {
		if err := config.CheckSECContact(contact); err != nil {
			return fmt.Errorf("fetch-bars: -sec-contact: %w", err)
		}
		sec = &research.EDGAR{Contact: contact}
		if e.secBase != "" {
			sec.BaseURL, sec.TickersURL = e.secBase, e.secBase+"/files/company_tickers.json"
		}
		var err error
		if companies, err = sec.Companies(ctx); err != nil {
			return fmt.Errorf("fetch-bars: %w", err)
		}
	}
	from := to.AddDate(-research.DefaultReachYears, 0, 0)
	n := 0
	for _, sym := range symbols {
		if coins.IsSymbol(sym) {
			continue
		}
		got, err := actions.Actions(ctx, sym, from, to)
		if err != nil {
			return fmt.Errorf("fetch-bars: %s's dividends: %w", sym, err)
		}
		d := &research.Data{Symbol: sym, DividendsFrom: from}
		for _, a := range got {
			if a.Dividend.IsPositive() {
				d.Dividends = append(d.Dividends, research.Dividend{ExDate: a.Date, Amount: a.Dividend})
			}
			if a.Split.IsPositive() && !a.Split.Equal(decimal.NewFromInt(1)) {
				d.Splits = append(d.Splits, research.Split{ExDate: a.Date, Factor: a.Split})
			}
		}
		figures := "no SEC figures"
		switch c, listed := companies[sym]; {
		case sec == nil:
			d.SEC.Detail = "fetch-bars was run without -sec-contact"
		case !listed:
			d.SEC.Detail = "the SEC lists no company under " + sym
		default:
			d.Company = &c
			facts, err := sec.CompanyFacts(ctx, c.CIK)
			switch {
			case errors.Is(err, research.ErrNotCovered):
				d.SEC.Detail = "the SEC has no XBRL figures for " + c.Name
			case err != nil:
				return fmt.Errorf("fetch-bars: %s's SEC figures: %w", sym, err)
			}
			d.Facts = facts
			figures = fmt.Sprintf("%d SEC facts", len(facts))
		}
		if err := writeFile(filepath.Join(dir, sym+research.FileSuffix), func(w io.Writer) error {
			return research.WriteFile(w, d)
		}); err != nil {
			return fmt.Errorf("fetch-bars: %s: %w", sym, err)
		}
		fmt.Fprintf(e.stdout, "%s: %d dividends and %d splits since %s, %s\n", sym, len(d.Dividends), len(d.Splits),
			from.Format(clock.DateLayout), figures)
		n++
	}
	fmt.Fprintf(e.stdout, "wrote %d research files to %s, for the filter rules and the dividends the back-test pays\n", n, dir)
	return nil
}

// defaultChunkDays is how many days of a coin's intraday bars fetch-bars asks
// for in one request: five years at 30 minutes is 21 requests, inside the
// free plan's 50 an hour.
const defaultChunkDays = 90

// intradaySource gives a coin's intraday bars (prices.Tiingo does).
type intradaySource interface {
	IntradayBars(ctx context.Context, symbol, freq string, from, to time.Time) ([]prices.IntradayBar, error)
}

// fetchIntraday writes sym's intraday bars at freq from from to to into
// dir/<sym>.csv, asking chunk days at a time, and returns how many bars it
// wrote. A bar repeated at a chunk's edge is written once.
func fetchIntraday(ctx context.Context, source prices.Source, sym, freq string, from, to time.Time, chunk int,
	dir string) (int, error) {
	src, ok := source.(intradaySource)
	if !ok {
		return 0, errors.New("the price source gives no intraday bars")
	}
	var bars []prices.IntradayBar
	for start := from; !start.After(to); start = start.AddDate(0, 0, chunk) {
		end := start.AddDate(0, 0, chunk-1)
		if end.After(to) {
			end = to
		}
		got, err := src.IntradayBars(ctx, sym, freq, start, end)
		if err != nil {
			return 0, err
		}
		for _, b := range got {
			if n := len(bars); n > 0 && !b.At.After(bars[n-1].At) {
				continue
			}
			bars = append(bars, b)
		}
	}
	if len(bars) == 0 {
		return 0, fmt.Errorf("%w between %s and %s", prices.ErrNoData, from.Format(clock.DateLayout), to.Format(clock.DateLayout))
	}
	return len(bars), writeFile(filepath.Join(dir, sym+".csv"), func(w io.Writer) error {
		if _, err := io.WriteString(w, "Time,Open,High,Low,Close\n"); err != nil {
			return err
		}
		for _, b := range bars {
			if _, err := fmt.Fprintf(w, "%s,%s,%s,%s,%s\n", b.At.UTC().Format(time.RFC3339), b.Open, b.High, b.Low, b.Close); err != nil {
				return err
			}
		}
		return nil
	})
}

// lastClosedDate is the latest trading date whose session had closed by now,
// so a fetch never asks for a bar that is still forming.
func lastClosedDate(now time.Time) (time.Time, error) {
	cal := clock.NYSE()
	if s, err := cal.Session(now); err == nil && !now.Before(s.Close) {
		return s.Date, nil
	} else if err != nil && !errors.Is(err, clock.ErrClosed) {
		return time.Time{}, err
	}
	return cal.PreviousTradingDay(now)
}

// readTiingoToken reads the token from a file the operator made, or from the
// environment. The file must be readable by its owner only.
func readTiingoToken(e env, path string) (secret.Secret, error) {
	const hint = "put your free Tiingo token in a file only you can read and pass -token-file, or set " + envTiingoToken
	if path == "" {
		v := strings.TrimSpace(e.getenv(envTiingoToken))
		if v == "" {
			return secret.Secret{}, errors.New("fetch-bars: no Tiingo token: " + hint)
		}
		return secret.New(v), nil
	}
	info, err := os.Stat(path)
	if err != nil {
		return secret.Secret{}, fmt.Errorf("fetch-bars: token file: %w", err)
	}
	if info.Mode().Perm()&0o077 != 0 {
		return secret.Secret{}, fmt.Errorf("fetch-bars: token file %s can be read by others; run chmod 600 on it", path)
	}
	b, err := os.ReadFile(path) //nolint:gosec // the operator's own token file
	if err != nil {
		return secret.Secret{}, fmt.Errorf("fetch-bars: token file: %w", err)
	}
	v := strings.TrimSpace(string(b))
	if v == "" {
		return secret.Secret{}, fmt.Errorf("fetch-bars: token file %s is empty: %s", path, hint)
	}
	return secret.New(v), nil
}

// writeBarsFile writes bars in the back-tester's format, through a temporary
// file so a failed run never leaves half a file behind.
func writeBarsFile(path string, bars []prices.Bar) error {
	return writeFile(path, func(w io.Writer) error { return writeBarsCSV(w, bars) })
}

// writeFile writes a bars file whole or not at all: through a temporary file
// renamed into place.
func writeFile(path string, write func(io.Writer) error) (err error) {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".bars-*.csv")
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			_ = tmp.Close()
			_ = os.Remove(tmp.Name())
		}
	}()
	if err := write(tmp); err != nil {
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

func writeBarsCSV(w io.Writer, bars []prices.Bar) error {
	if _, err := io.WriteString(w, "Date,Open,High,Low,Close,Volume\n"); err != nil {
		return err
	}
	for _, b := range bars {
		if _, err := fmt.Fprintf(w, "%s,%s,%s,%s,%s,%d\n", b.DateString(), b.Open, b.High, b.Low, b.Close, b.Volume); err != nil {
			return err
		}
	}
	return nil
}
