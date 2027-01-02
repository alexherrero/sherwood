package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"

	"github.com/alexherrero/sherwood/internal/config"
	"github.com/alexherrero/sherwood/internal/money"
	"github.com/alexherrero/sherwood/internal/rebalance"
	"github.com/alexherrero/sherwood/internal/store"
)

// rebalanceCommand starts a rebalance between the strategies, says how the
// one under way stands, or stops it. It prints the plan and asks first.
const rebalanceCommand = "rebalance"

// errRebalance wraps every refusal of the command.
var errRebalance = errors.New("rebalance")

const rebalanceUsage = "Usage: sherwood " + rebalanceCommand + " [-stop] [-settings FILE] [-strategy FILE]\n\n" +
	"Moves money between the strategies, back to the shares their capital in the strategy file gives them:\n" +
	"four strategies with the same capital go back to 25% each. It happens once, when you run it.\n\n" +
	"It prints what each strategy gives or takes and the shares to sell, and asks you to type yes. Free cash\n" +
	"moves at once. The sells are proposed at the next evening run and go the way every order does, and their\n" +
	"cash moves at the evening run after they fill. This command sends no order and calls no broker.\n" +
	"While a rebalance is under way, it says how far it has got instead; -stop ends it.\n"

func runRebalance(ctx context.Context, e env, args []string) error {
	fs := flag.NewFlagSet("sherwood "+rebalanceCommand, flag.ContinueOnError)
	fs.SetOutput(e.stderr)
	settingsPath := fs.String("settings", orDefault(e.getenv(envSettings), defaultSettings), "path to the app settings file (env "+envSettings+")")
	strategyPath := fs.String("strategy", orDefault(e.getenv(envStrategy), defaultStrategy), "path to the strategy file (env "+envStrategy+")")
	stop := fs.Bool("stop", false, "stop the rebalance under way; money already moved stays where it is")
	fs.Usage = func() {
		fmt.Fprint(fs.Output(), rebalanceUsage)
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("%w: unexpected argument %q", errRebalance, fs.Arg(0))
	}
	settings, err := config.LoadSettings(*settingsPath)
	if err != nil {
		return fmt.Errorf("%w: %w", errRebalance, err)
	}
	file, err := config.LoadStrategy(*strategyPath)
	if err != nil {
		return fmt.Errorf("%w: %w", errRebalance, err)
	}
	db, err := store.Open(ctx, settings.DatabasePath, e.clock.Now())
	if err != nil {
		return fmt.Errorf("%w: opening the database: %w", errRebalance, err)
	}
	defer func() { _ = db.Close() }()

	in := bufio.NewReader(orEmpty(e.stdin))
	st, err := rebalance.Current(ctx, db.Reader())
	switch {
	case errors.Is(err, rebalance.ErrNone) && *stop:
		_, err = io.WriteString(e.stdout, "No rebalance is under way, so there is nothing to stop.\n")
		return err
	case errors.Is(err, rebalance.ErrNone):
		err = startRebalance(ctx, e, db, file, settings.Mode, in)
	case err != nil:
	case *stop:
		err = stopRebalance(ctx, e, db, st, in)
	default:
		_, err = io.WriteString(e.stdout, rebalanceText(st)+
			"The evening runs carry it on. To end it here, run sherwood "+rebalanceCommand+" -stop.\n")
	}
	if err != nil {
		return err // it names rebalance itself
	}
	if err := db.Close(); err != nil {
		return fmt.Errorf("%w: closing the database: %w", errRebalance, err)
	}
	return nil
}

// saidYes prints text and reports whether the next line typed is yes.
func saidYes(e env, in *bufio.Reader, text string) (bool, error) {
	if _, err := io.WriteString(e.stdout, text); err != nil {
		return false, err
	}
	line, _ := in.ReadString('\n')
	return strings.TrimSpace(line) == "yes", nil
}

func startRebalance(ctx context.Context, e env, db *store.Store, file *config.Strategy, mode config.Mode, in *bufio.Reader) error {
	p, err := rebalance.Make(ctx, db.Reader(), file, mode, e.clock.Now())
	if err != nil {
		return err
	}
	text, sells := planText(p)
	if !p.Needed() {
		_, err := io.WriteString(e.stdout, text+"Nothing to move.\n")
		return err
	}
	yes, err := saidYes(e, in, text+"Type yes to rebalance: ")
	if err != nil {
		return err
	}
	if !yes {
		_, err := io.WriteString(e.stdout, "\nNothing was moved.\n")
		return err
	}
	st, err := rebalance.Start(ctx, db, file, p, e.clock.Now())
	if err != nil {
		return err
	}
	_, moved := st.Totals()
	out := "Started. "
	if moved.IsPositive() {
		out += fmt.Sprintf("Moved %s of free cash now, recorded in the settings history. ", moved)
	}
	if sells {
		out += "The sells are proposed at the next evening run; look for them on the Orders page. "
	}
	if !st.Open() {
		out += "The rebalance is done. "
	}
	_, err = io.WriteString(e.stdout, out+"No order was sent and no broker was called.\n")
	return err
}

// planText is the plan in words, and whether it sells anything.
func planText(p rebalance.Plan) (text string, sells bool) {
	var b strings.Builder
	fmt.Fprintf(&b, "The strategies are worth %s together, at the newest checked closes.\n", p.Total.RoundCents())
	for _, l := range p.Lines {
		fmt.Fprintf(&b, "%s: worth %s (%s), its share is %s. ", l.Strategy, l.Value.RoundCents(), shareText(l.Value, p.Total), l.Target)
		switch {
		case l.Amount.IsPositive():
			fmt.Fprintf(&b, "Takes %s.\n", l.Amount)
		case l.Amount.IsNegative():
			fmt.Fprintf(&b, "Gives %s: %s of free cash now", l.Amount.Neg(), l.Now)
			if len(l.Sells) > 0 {
				b.WriteString(", the rest by selling:")
			}
			b.WriteString("\n")
			for _, s := range l.Sells {
				sells = true
				fmt.Fprintf(&b, "  %s of %s %s, about %s\n", s.Shares, s.Held, s.Symbol, s.Value.RoundCents())
			}
		default:
			b.WriteString("No move.\n")
		}
		if over := l.Value.Sub(l.Target).Add(l.Amount); l.Value.Cmp(l.Target) > 0 && over.Cmp(rebalance.Smallest) >= 0 {
			fmt.Fprintf(&b, "  It stays %s over its share: it has no more free cash or shares it can sell for this.\n", over.RoundCents())
		}
	}
	for _, name := range p.LeftOut {
		fmt.Fprintf(&b, "%s trades on paper only, so it takes no part.\n", name)
	}
	if sells {
		fmt.Fprintf(&b, "The sells go out as orders after the next evening run, within each strategy's daily order limit, so they can take a few days.\n")
		if p.Mode == config.ModeLive {
			b.WriteString("This is real money: selling at a gain can be taxed.\n")
		}
	}
	return b.String(), sells
}

// shareText is part of whole as a percentage to one place.
func shareText(part, whole money.Money) string {
	return part.Decimal().Shift(2).DivRound(whole.Decimal(), 1).String() + "%"
}

// rebalanceText says how the rebalance under way stands.
func rebalanceText(st rebalance.Status) string {
	var b strings.Builder
	amount, moved := st.Totals()
	fmt.Fprintf(&b, "A rebalance has been under way since %s: %s of %s has moved.\n", st.Started.Format("2006-01-02"), moved, amount)
	for _, k := range st.Books {
		if k.Amount.IsNegative() {
			fmt.Fprintf(&b, "%s: has given %s of %s.", k.Strategy, k.Moved.Neg(), k.Amount.Neg())
		} else {
			fmt.Fprintf(&b, "%s: has taken %s of %s.", k.Strategy, k.Moved, k.Amount)
		}
		if st.MovedAt.IsZero() && len(k.Sells) > 0 {
			var parts []string
			for _, s := range k.Sells {
				parts = append(parts, s.Shares.String()+" "+s.Symbol)
			}
			b.WriteString(" Still to sell: " + strings.Join(parts, ", ") + ".")
		}
		b.WriteString("\n")
	}
	if !st.MovedAt.IsZero() {
		b.WriteString("The money has moved. Strategies that buy and hold are topping up what they own.\n")
	}
	return b.String()
}

func stopRebalance(ctx context.Context, e env, db *store.Store, st rebalance.Status, in *bufio.Reader) error {
	yes, err := saidYes(e, in, rebalanceText(st)+"Money already moved stays where it is, and its orders not yet sent are declined.\nType yes to stop it: ")
	if err != nil {
		return err
	}
	if !yes {
		_, err := io.WriteString(e.stdout, "\nIt carries on.\n")
		return err
	}
	_, declined, err := rebalance.Stop(ctx, db, e.clock.Now())
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(e.stdout, "Stopped. Orders declined: %d.\n", declined)
	return err
}
