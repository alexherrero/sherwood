package main

import (
	"errors"
	"flag"
	"fmt"
	"time"

	"github.com/alexherrero/sherwood/internal/backtest"
	"github.com/alexherrero/sherwood/internal/clock"
	"github.com/alexherrero/sherwood/internal/config"
	"github.com/alexherrero/sherwood/internal/money"
)

// backtestCommand is the subcommand that runs a back-test instead of starting
// sherwood.
const backtestCommand = "backtest"

// runBacktest reads a strategy file and a folder of bars files, back-tests
// every strategy and prints the report to stdout. It opens no database, starts
// nothing and reaches no network, so it runs offline on the Mac.
func runBacktest(e env, args []string) error {
	fs := flag.NewFlagSet("sherwood backtest", flag.ContinueOnError)
	fs.SetOutput(e.stderr)
	strategyPath := fs.String("strategy", orDefault(e.getenv(envStrategy), defaultStrategy),
		"path to the strategy file (env "+envStrategy+")")
	barsDir := fs.String("bars", "", "folder of bars files, one <SYMBOL>.csv per stock with the header Date,Open,High,Low,Close, or for a coin's intraday bars Time,Open,High,Low,Close (required)")
	capitalText := fs.String("capital", "", "starting capital in dollars for every strategy, such as 10000.00 (default: each strategy's own capital)")
	fromText := fs.String("from", "", "first trading date to replay, YYYY-MM-DD (default: the first bar)")
	toText := fs.String("to", "", "last trading date to replay, YYYY-MM-DD (default: the last bar)")
	trades := fs.Bool("trades", false, "list every filled order under each strategy")
	fs.Usage = func() {
		fmt.Fprintln(fs.Output(), "Usage: sherwood backtest -bars DIR [-capital AMOUNT] [-strategy FILE] [-from DATE] [-to DATE] [-trades]")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("backtest: unexpected argument %q", fs.Arg(0))
	}
	if *barsDir == "" {
		return errors.New("backtest: -bars is required")
	}
	var capital money.Money
	if *capitalText != "" {
		c, err := money.ParseMoney(*capitalText)
		if err != nil || !c.IsPositive() || !c.IsCents() {
			return fmt.Errorf("backtest: -capital must be a dollar amount above zero with at most two places, such as 10000.00")
		}
		capital = c
	}
	from, err := parseDate(backtestCommand, "from", *fromText)
	if err != nil {
		return err
	}
	to, err := parseDate(backtestCommand, "to", *toText)
	if err != nil {
		return err
	}

	strategy, err := config.LoadStrategy(*strategyPath)
	if err != nil {
		return fmt.Errorf("backtest: %w", err)
	}
	// A strategy that opts in to the watchlist is tested over the file's
	// watchlist too. Stocks added from the phone app live in the NAS's
	// database, not the file, so a backtest does not see them.
	strategy = strategy.WithWatchlist(strategy.Watchlist)
	var symbols []string
	for _, def := range strategy.Strategies {
		symbols = append(symbols, def.Stocks...)
	}
	bars, intraday, err := backtest.LoadBarsDir(*barsDir, symbols)
	if err != nil {
		return fmt.Errorf("backtest: %w", err)
	}
	data, err := backtest.LoadResearchDir(*barsDir, symbols)
	if err != nil {
		return fmt.Errorf("backtest: %w", err)
	}
	rep, err := backtest.Run(backtest.Config{Strategy: strategy, Bars: bars, Intraday: intraday, Capital: capital,
		From: from, To: to, Research: data})
	if err != nil {
		return fmt.Errorf("backtest: %w", err)
	}
	return rep.Write(e.stdout, *trades)
}

func parseDate(command, name, s string) (time.Time, error) {
	if s == "" {
		return time.Time{}, nil
	}
	t, err := time.ParseInLocation(clock.DateLayout, s, clock.Eastern)
	if err != nil {
		return time.Time{}, fmt.Errorf("%s: -%s %q is not a YYYY-MM-DD date", command, name, s)
	}
	return t, nil
}
