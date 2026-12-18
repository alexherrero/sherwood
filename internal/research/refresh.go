package research

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/alexherrero/sherwood/internal/clock"
	"github.com/alexherrero/sherwood/internal/coins"
	"github.com/alexherrero/sherwood/internal/prices"
	"github.com/alexherrero/sherwood/internal/store"
)

// Defaults for a Refresher.
const (
	// DefaultReachYears is how far back the long dividend reach asks for:
	// a little more than the longest record a filter may need.
	DefaultReachYears = 25
	// DefaultMaxReaches caps the long reaches in one refresh, so a refresh
	// stays inside Tiingo's free limit of 50 requests an hour and leaves
	// room in the hour for a strategy's own runs, which ask Tiingo for
	// each of their stocks' prices.
	DefaultMaxReaches = 30
	// DefaultStaleAfter is how old a stock's SEC facts may be before a
	// refresh fetches them again.
	DefaultStaleAfter = 7 * 24 * time.Hour
)

// ActionSource gives a stock's dividends and splits over a range: Tiingo's
// daily prices (prices.Tiingo).
type ActionSource interface {
	Name() string
	Actions(ctx context.Context, symbol string, from, to time.Time) ([]prices.Action, error)
}

// Refresher fetches research data that is missing or old and stores it.
type Refresher struct {
	Store *store.Store
	Clock clock.Clock
	Log   *slog.Logger
	// Dividends is the primary price source, for the long reach. Nil skips
	// the reach.
	Dividends ActionSource
	// SEC is the SEC client. Nil, or one with no contact, skips SEC facts
	// and logs why.
	SEC *EDGAR
	// ReachYears, MaxReaches and StaleAfter default to the constants above.
	ReachYears int
	MaxReaches int
	StaleAfter time.Duration
}

// Summary counts what a refresh did.
type Summary struct {
	Reached, ReachFailed, ReachLeft               int
	SECStored, SECNotCovered, SECFailed, SECFresh int
	// SECSkipped says why SEC facts were not fetched at all, or is empty.
	SECSkipped string
}

// String is the summary in words, for the log and the command line.
func (s Summary) String() string {
	out := fmt.Sprintf("dividend records: %d fetched, %d failed, %d left for the next run; "+
		"SEC figures: %d stored, %d not covered, %d failed, %d still fresh",
		s.Reached, s.ReachFailed, s.ReachLeft, s.SECStored, s.SECNotCovered, s.SECFailed, s.SECFresh)
	if s.SECSkipped != "" {
		out += "; SEC skipped: " + s.SECSkipped
	}
	return out
}

// Refresh fetches what the symbols lack: each stock's long dividend record
// once, and its SEC facts when they are missing or older than StaleAfter.
// Coins are skipped. A failed fetch is logged and recorded, and leaves the
// stored data as it was; Refresh returns an error only when the context
// ends or the database fails.
func (r *Refresher) Refresh(ctx context.Context, symbols []string) (Summary, error) {
	var sum Summary
	var stocks []string
	for _, s := range symbols {
		if !coins.IsSymbol(s) && !slices.Contains(stocks, s) {
			stocks = append(stocks, s)
		}
	}
	slices.Sort(stocks)
	source := ""
	if r.Dividends != nil {
		source = r.Dividends.Name()
	}
	have, err := Load(ctx, r.Store.Reader(), source, stocks)
	if err != nil {
		return sum, err
	}
	if err := r.reach(ctx, stocks, have, &sum); err != nil {
		return sum, err
	}
	if err := r.sec(ctx, stocks, have, &sum); err != nil {
		return sum, err
	}
	r.Log.InfoContext(ctx, "research refresh", "reason", sum.String())
	return sum, nil
}

func (r *Refresher) reach(ctx context.Context, stocks []string, have map[string]*Data, sum *Summary) error {
	if r.Dividends == nil {
		return nil
	}
	years, limit := r.ReachYears, r.MaxReaches
	if years <= 0 {
		years = DefaultReachYears
	}
	if limit <= 0 {
		limit = DefaultMaxReaches
	}
	now := r.Clock.Now()
	to := clock.DateOf(now)
	from := to.AddDate(-years, 0, 0)
	for _, sym := range stocks {
		if have[sym].Reach.Outcome == Stored {
			continue
		}
		if sum.Reached+sum.ReachFailed >= limit {
			sum.ReachLeft++
			continue
		}
		actions, err := r.Dividends.Actions(ctx, sym, from, to)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			sum.ReachFailed++
			outcome := Failed
			if errors.Is(err, prices.ErrNoData) {
				outcome = NotCovered
			}
			r.Log.WarnContext(ctx, "dividend record not fetched", "symbol", sym, "reason", err.Error())
			if err := recordStatus(ctx, r.Store, sym, KindDividends, outcome, err.Error(), r.Clock.Now()); err != nil {
				return err
			}
			continue
		}
		if err := writeReach(ctx, r.Store, sym, r.Dividends.Name(), from, actions, r.Clock.Now()); err != nil {
			return err
		}
		sum.Reached++
	}
	return nil
}

func (r *Refresher) sec(ctx context.Context, stocks []string, have map[string]*Data, sum *Summary) error {
	stale := r.StaleAfter
	if stale <= 0 {
		stale = DefaultStaleAfter
	}
	now := r.Clock.Now()
	var due []string
	for _, sym := range stocks {
		s := have[sym].SEC
		if s.Outcome == "" || s.Outcome == Failed || now.Sub(s.Checked) >= stale {
			due = append(due, sym)
		} else {
			sum.SECFresh++
		}
	}
	if len(due) == 0 {
		return nil
	}
	if r.SEC == nil || r.SEC.Contact == "" {
		sum.SECSkipped = "research.sec_contact is not set"
		r.Log.WarnContext(ctx, "SEC figures not fetched", "reason",
			"research.sec_contact is not set in the settings file; the filters that need SEC figures hold back every buy")
		return nil
	}
	companies, err := r.SEC.Companies(ctx)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil {
		sum.SECSkipped = err.Error()
		r.Log.WarnContext(ctx, "SEC figures not fetched", "reason", err.Error())
		for _, sym := range due {
			sum.SECFailed++
			if err := recordStatus(ctx, r.Store, sym, KindSEC, Failed, err.Error(), r.Clock.Now()); err != nil {
				return err
			}
		}
		return nil
	}
	for _, sym := range due {
		c, ok := companies[sym]
		if !ok {
			sum.SECNotCovered++
			why := "the SEC lists no company under " + sym + " (an ETF, a fund or a foreign filer)"
			if err := recordStatus(ctx, r.Store, sym, KindSEC, NotCovered, why, r.Clock.Now()); err != nil {
				return err
			}
			continue
		}
		facts, err := r.SEC.CompanyFacts(ctx, c.CIK)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		switch {
		case errors.Is(err, ErrNotCovered):
			sum.SECNotCovered++
			why := "the SEC has no XBRL figures for " + c.Name
			if err := recordStatus(ctx, r.Store, sym, KindSEC, NotCovered, why, r.Clock.Now()); err != nil {
				return err
			}
		case err == nil && len(facts) == 0:
			sum.SECNotCovered++
			why := "the SEC's figures for " + c.Name + " hold no US annual or quarterly reports"
			if err := recordStatus(ctx, r.Store, sym, KindSEC, NotCovered, why, r.Clock.Now()); err != nil {
				return err
			}
		case err != nil:
			sum.SECFailed++
			r.Log.WarnContext(ctx, "SEC figures not fetched", "symbol", sym, "reason", err.Error())
			if err := recordStatus(ctx, r.Store, sym, KindSEC, Failed, err.Error(), r.Clock.Now()); err != nil {
				return err
			}
		default:
			if err := writeFacts(ctx, r.Store, sym, c, facts, r.Clock.Now()); err != nil {
				return err
			}
			sum.SECStored++
		}
	}
	return nil
}
