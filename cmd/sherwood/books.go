package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"

	"github.com/alexherrero/sherwood/internal/books"
	"github.com/alexherrero/sherwood/internal/clock"
	"github.com/alexherrero/sherwood/internal/config"
	"github.com/alexherrero/sherwood/internal/holdings"
	"github.com/alexherrero/sherwood/internal/money"
	"github.com/alexherrero/sherwood/internal/prices"
	"github.com/alexherrero/sherwood/internal/store"
)

// assignCommand moves imported shares from the unassigned book to a
// strategy's book, with their cost. It calls no broker and sends no order.
const assignCommand = "assign-holding"

// rebalanceCommand moves cash between the unassigned book and each
// strategy's book, so each book's value meets its portfolio_share of the
// account. It prints the moves and asks before making them.
const rebalanceCommand = "rebalance-books"

// errBooks wraps every refusal of the two book commands.
var errBooks = errors.New("books")

const assignUsage = "Usage: sherwood " + assignCommand + " SYMBOL STRATEGY [SHARES] [-settings FILE] [-strategy FILE]\n\n" +
	"Moves SHARES of SYMBOL (every unassigned share when left out) from the unassigned book to STRATEGY's book,\n" +
	"at their average cost. STRATEGY must be in the strategy file. It sends no order and calls no broker.\n"

const rebalanceUsage = "Usage: sherwood " + rebalanceCommand + " [-settings FILE] [-strategy FILE]\n\n" +
	"Works out the cash each strategy's book needs for its value to meet its portfolio_share of the account,\n" +
	"at the latest checked closes, prints the moves and asks you to type yes before making them.\n" +
	"Only cash moves: a book over its share in stocks keeps them. It sends no order and calls no broker.\n"

// bookFlags parses the two commands' shared flags and the positional
// arguments, which may come before or after them.
func bookFlags(e env, name, usage string, args []string) (settingsPath, strategyPath string, rest []string, err error) {
	fs := flag.NewFlagSet("sherwood "+name, flag.ContinueOnError)
	fs.SetOutput(e.stderr)
	s := fs.String("settings", orDefault(e.getenv(envSettings), defaultSettings), "path to the app settings file (env "+envSettings+")")
	st := fs.String("strategy", orDefault(e.getenv(envStrategy), defaultStrategy), "path to the strategy file (env "+envStrategy+")")
	fs.Usage = func() {
		fmt.Fprint(fs.Output(), usage)
		fs.PrintDefaults()
	}
	for len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		rest, args = append(rest, args[0]), args[1:]
	}
	if err := fs.Parse(args); err != nil {
		return "", "", nil, err
	}
	return *s, *st, append(rest, fs.Args()...), nil
}

// openBooks loads the settings and strategy files and opens the database.
func openBooks(ctx context.Context, e env, settingsPath, strategyPath string) (*store.Store, *config.Strategy, error) {
	settings, err := config.LoadSettings(settingsPath)
	if err != nil {
		return nil, nil, fmt.Errorf("%w: %w", errBooks, err)
	}
	file, err := config.LoadStrategy(strategyPath)
	if err != nil {
		return nil, nil, fmt.Errorf("%w: %w", errBooks, err)
	}
	db, err := store.Open(ctx, settings.DatabasePath, e.clock.Now())
	if err != nil {
		return nil, nil, fmt.Errorf("%w: opening the database: %w", errBooks, err)
	}
	return db, file, nil
}

// runAssignHolding moves shares to a strategy's book; see assignCommand.
func runAssignHolding(ctx context.Context, e env, args []string) error {
	settingsPath, strategyPath, rest, err := bookFlags(e, assignCommand, assignUsage, args)
	if err != nil {
		return err
	}
	if len(rest) < 2 || len(rest) > 3 {
		return fmt.Errorf("%w: give SYMBOL and STRATEGY, and optionally SHARES", errBooks)
	}
	symbol, strategy := strings.ToUpper(rest[0]), rest[1]
	var shares *money.Quantity
	if len(rest) == 3 {
		q, err := money.ParseQuantity(rest[2])
		if err != nil || q.IsZero() {
			return fmt.Errorf("%w: SHARES %q must be a positive number of shares", errBooks, rest[2])
		}
		shares = &q
	}
	db, file, err := openBooks(ctx, e, settingsPath, strategyPath)
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()
	a, err := books.Assign(ctx, db, file, symbol, strategy, shares, e.clock.Now())
	if err != nil {
		return fmt.Errorf("%w: %w", errBooks, err)
	}
	if err := db.Close(); err != nil {
		return fmt.Errorf("%w: closing the database: %w", errBooks, err)
	}
	_, err = fmt.Fprintf(e.stdout, "Moved %s shares of %s from the unassigned book to %s.\n"+
		"%s now holds %s shares of %s at an average cost of %s; %s shares are still unassigned.\n"+
		"Recorded in the settings history. No order was sent and no broker was called.\n",
		a.Shares, a.Symbol, a.Strategy, a.Strategy, a.After, a.Symbol, a.Cost, a.Left)
	return err
}

// runRebalanceBooks moves cash between the books once you confirm; see
// rebalanceCommand.
func runRebalanceBooks(ctx context.Context, e env, args []string) error {
	settingsPath, strategyPath, rest, err := bookFlags(e, rebalanceCommand, rebalanceUsage, args)
	if err != nil {
		return err
	}
	if len(rest) > 0 {
		return fmt.Errorf("%w: unexpected argument %q", errBooks, rest[0])
	}
	db, file, err := openBooks(ctx, e, settingsPath, strategyPath)
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()
	q := db.Reader()
	b, err := holdings.CurrentBooks(ctx, q)
	if errors.Is(err, holdings.ErrNone) {
		return fmt.Errorf("%w: no holdings or cash have been recorded yet; import them first", errBooks)
	}
	if err != nil {
		return fmt.Errorf("%w: %w", errBooks, err)
	}
	closes, err := prices.LatestCloses(ctx, q, clock.DateOf(e.clock.Now().In(clock.Eastern)))
	if err != nil {
		return fmt.Errorf("%w: %w", errBooks, err)
	}
	moves, total, err := books.Plan(b, file, closes)
	if err != nil {
		return fmt.Errorf("%w: %w", errBooks, err)
	}
	var out strings.Builder
	fmt.Fprintf(&out, "The account is worth %s at the latest checked closes. The unassigned book has %s of cash.\n",
		total, b.CashOf(holdings.Unassigned))
	moving := false
	for _, m := range moves {
		fmt.Fprintf(&out, "%s: worth %s, target %s. ", m.Strategy, m.Value, m.Target)
		switch {
		case m.After.Cmp(m.Before) > 0:
			fmt.Fprintf(&out, "Takes %s from the unassigned book (cash %s to %s).", m.After.Sub(m.Before), m.Before, m.After)
		case m.After.Cmp(m.Before) < 0:
			fmt.Fprintf(&out, "Gives %s back to the unassigned book (cash %s to %s).", m.Before.Sub(m.After), m.Before, m.After)
		default:
			out.WriteString("No move.")
		}
		if m.Short.IsPositive() {
			fmt.Fprintf(&out, " %s short.", m.Short)
		}
		out.WriteString("\n")
		moving = moving || m.Moved()
	}
	if !moving {
		out.WriteString("Nothing to move.\n")
		_, err := io.WriteString(e.stdout, out.String())
		return err
	}
	out.WriteString("Type yes to make these moves: ")
	if _, err := io.WriteString(e.stdout, out.String()); err != nil {
		return err
	}
	line, _ := bufio.NewReader(orEmpty(e.stdin)).ReadString('\n')
	if strings.TrimSpace(line) != "yes" {
		_, err := io.WriteString(e.stdout, "\nNothing was moved.\n")
		return err
	}
	if err := books.Rebalance(ctx, db, file, closes, moves, e.clock.Now()); err != nil {
		return fmt.Errorf("%w: %w", errBooks, err)
	}
	if err := db.Close(); err != nil {
		return fmt.Errorf("%w: closing the database: %w", errBooks, err)
	}
	_, err = io.WriteString(e.stdout, "Moved. Recorded in the settings history. No order was sent and no broker was called.\n")
	return err
}

func orEmpty(r io.Reader) io.Reader {
	if r == nil {
		return strings.NewReader("")
	}
	return r
}
