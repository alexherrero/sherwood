package main

import (
	"bufio"
	"context"
	"database/sql"
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"

	"github.com/alexherrero/sherwood/internal/config"
	"github.com/alexherrero/sherwood/internal/holdings"
	"github.com/alexherrero/sherwood/internal/money"
	"github.com/alexherrero/sherwood/internal/store"
)

// paperDepositCommand adds cash to the paper account without a broker, so
// paper trading can start without logging in. It works only in paper mode,
// on an account whose record never came from the broker, and the live-mode
// gate stays shut while a paper deposit is newer than every broker reading.
const paperDepositCommand = "paper-deposit"

// errPaperDeposit wraps every refusal. Whatever the reason, nothing was
// recorded.
var errPaperDeposit = errors.New("paper-deposit: nothing was recorded")

const paperDepositUsage = "Usage: sherwood " + paperDepositCommand + " AMOUNT [-settings FILE]\n\n" +
	"Adds AMOUNT dollars of cash to the paper account, such as 10000.00, without a broker. The holdings stay as\n" +
	"they are, and the cash lands in the unassigned book, where the after-close run and fund-books give each\n" +
	"strategy its capital. It works only in paper mode, and only while nothing has been imported from the broker.\n" +
	"It prints what it will record and asks you to type yes. It sends no order and calls no broker.\n"

// runPaperDeposit records a paper deposit once you confirm; see
// paperDepositCommand.
func runPaperDeposit(ctx context.Context, e env, args []string) error {
	fs := flag.NewFlagSet("sherwood "+paperDepositCommand, flag.ContinueOnError)
	fs.SetOutput(e.stderr)
	settingsPath := fs.String("settings", orDefault(e.getenv(envSettings), defaultSettings),
		"path to the app settings file (env "+envSettings+")")
	fs.Usage = func() {
		fmt.Fprint(fs.Output(), paperDepositUsage)
		fs.PrintDefaults()
	}
	var rest []string
	for len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		rest, args = append(rest, args[0]), args[1:]
	}
	if err := fs.Parse(args); err != nil {
		return err
	}
	rest = append(rest, fs.Args()...)
	if len(rest) != 1 {
		return fmt.Errorf("%w: give one AMOUNT in dollars, such as 10000.00", errPaperDeposit)
	}
	amount, err := depositAmount(rest[0])
	if err != nil {
		return err
	}

	settings, err := config.LoadSettings(*settingsPath)
	if err != nil {
		return fmt.Errorf("%w: %w", errPaperDeposit, err)
	}
	if settings.Mode != config.ModePaper {
		return fmt.Errorf("%w: the settings file names %s mode; a paper deposit works only in paper mode", errPaperDeposit, settings.Mode)
	}
	db, err := store.Open(ctx, settings.DatabasePath, e.clock.Now())
	if err != nil {
		return fmt.Errorf("%w: opening the database: %w", errPaperDeposit, err)
	}
	defer func() { _ = db.Close() }()

	q := db.Reader()
	fromBroker, err := brokerReadings(ctx, q)
	if err != nil {
		return fmt.Errorf("%w: %w", errPaperDeposit, err)
	}
	if fromBroker {
		return fmt.Errorf("%w: this account's holdings and cash were read from the broker, and a paper deposit "+
			"would mix paper money with real figures", errPaperDeposit)
	}
	set, err := holdings.Current(ctx, q)
	if err != nil && !errors.Is(err, holdings.ErrNone) {
		return fmt.Errorf("%w: %w", errPaperDeposit, err)
	}
	var before money.Money
	switch cash, err := holdings.LatestCash(ctx, q); {
	case errors.Is(err, holdings.ErrNone):
	case err != nil:
		return fmt.Errorf("%w: %w", errPaperDeposit, err)
	default:
		before = cash.Amount
	}
	after := before.Add(amount)

	var out strings.Builder
	fmt.Fprintf(&out, "Paper deposit of %s. The paper account's cash goes from %s to %s, and its %d holdings stay as they are.\n",
		amount, before, after, len(set.Holdings))
	out.WriteString("The cash lands in the unassigned book; the after-close run or fund-books gives each strategy its capital from it.\n")
	out.WriteString("This is paper money. Live mode stays off until you import your real holdings and cash from the broker.\n")
	out.WriteString("Type yes to record it: ")
	if _, err := io.WriteString(e.stdout, out.String()); err != nil {
		return err
	}
	line, _ := bufio.NewReader(orEmpty(e.stdin)).ReadString('\n')
	if strings.TrimSpace(line) != "yes" {
		_, err := io.WriteString(e.stdout, "\nNothing was recorded.\n")
		return err
	}
	_, cash, err := holdings.Record(ctx, db, holdings.Snapshot{
		Source:   holdings.SourcePaper,
		AsOf:     e.clock.Now(),
		Holdings: set.Holdings,
		Cash:     after,
	})
	if err != nil {
		return fmt.Errorf("%w: %w", errPaperDeposit, err)
	}
	if err := db.Close(); err != nil {
		return fmt.Errorf("paper-deposit: closing the database: %w", err)
	}
	_, err = fmt.Fprintf(e.stdout, "Recorded: the paper account's cash is %s. No order was sent and no broker was called.\n", cash.Amount)
	return err
}

// depositAmount parses a deposit: dollars above zero with at most two
// decimal places.
func depositAmount(s string) (money.Money, error) {
	m, err := money.ParseMoney(s)
	if i := strings.IndexByte(s, '.'); err == nil && i >= 0 && len(s)-i-1 > 2 {
		err = errors.New("more than two decimal places")
	}
	if err != nil || !m.IsPositive() {
		return money.Money{}, fmt.Errorf("%w: AMOUNT %q must be dollars above zero with at most two decimal places, such as 10000.00",
			errPaperDeposit, s)
	}
	return m, nil
}

// brokerReadings reports whether any holdings or cash were ever read from
// the broker, by an import or a reconciliation.
func brokerReadings(ctx context.Context, q holdings.Querier) (bool, error) {
	var n sql.NullInt64
	err := q.QueryRowContext(ctx, `SELECT
		(SELECT count(*) FROM cash_snapshots WHERE source IN ('import', 'reconcile')) +
		(SELECT count(*) FROM holding_snapshots WHERE source IN ('import', 'reconcile'))`).Scan(&n)
	if err != nil {
		return false, fmt.Errorf("reading where the account's figures came from: %w", err)
	}
	return n.Int64 > 0, nil
}
