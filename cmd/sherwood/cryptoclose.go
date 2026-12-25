package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/alexherrero/sherwood/internal/books"
	"github.com/alexherrero/sherwood/internal/coins"
	"github.com/alexherrero/sherwood/internal/halt"
	"github.com/alexherrero/sherwood/internal/holdings"
	"github.com/alexherrero/sherwood/internal/money"
	"github.com/alexherrero/sherwood/internal/prices"
	"github.com/alexherrero/sherwood/internal/scheduler"
	"github.com/alexherrero/sherwood/internal/signals"
	"github.com/alexherrero/sherwood/internal/store"
)

// The crypto-close job stores each coin's daily bar. A coin trades every
// day, and its daily bar is the UTC calendar day, 00:00 to 00:00 UTC. At
// 20:15 ET every day, after 00:00 UTC in both winter and summer time, the
// job fetches the UTC day that has just closed for every coin a strategy
// lists, from both sources, cross-checks them and records the bars and the
// check (crypto_checks). The rules of a strategy holding coins read these
// bars, with the run's checked price as the latest point, and the
// back-test runs on them. A held coin whose sources disagree halts trading
// with cause price_disagreement, as a held stock's does.
//
// It then values every book and checks each strategy's max_loss_from_peak.
// The after-close run cannot value a book holding a coin: it comes before
// the coin's day has closed. The other books are valued again beside them, at
// the same closes, so that a date's values add up to the whole account even
// when money has moved between books since the after-close run. A stock book
// with a stock it has no close for is left as the after-close run recorded it.
//
// A coin missing from a source at 20:15 leaves its book unvalued, so the job
// tries once more at 22:00, for the coins not settled yet.

// The job's two attempts. Never rename one once it has run.
const (
	cryptoCloseJob      = "crypto-close"
	cryptoCloseRetryJob = "crypto-close-retry"
)

// cryptoCloseInputs is what the job reads; its JSON is hashed into the
// run's input hash.
type cryptoCloseInputs struct {
	StrategyHash string   `json:"strategy_hash"`
	Held         []string `json:"held"`
	Coins        []string `json:"coins"`
	// WasHeld are the coins held as of the run's own time, which a late run
	// needs prices for even if they have been sold since.
	WasHeld   []string `json:"was_held,omitempty"`
	Tolerance string   `json:"tolerance"`
	// SnapshotID and CashID are the holdings and cash the books are valued
	// from: the newest as of the run's own time.
	SnapshotID int64 `json:"holdings_snapshot,omitempty"`
	CashID     int64 `json:"cash_reading,omitempty"`
}

// registerCryptoClose registers both attempts when a strategy lists a coin.
func (a *afterClose) registerCryptoClose(sched *scheduler.Scheduler) error {
	if len(a.coins()) == 0 {
		return nil
	}
	if err := a.registerCryptoAttempt(sched, cryptoCloseJob, 20, 15); err != nil {
		return err
	}
	return a.registerCryptoAttempt(sched, cryptoCloseRetryJob, 22, 0)
}

func (a *afterClose) registerCryptoAttempt(sched *scheduler.Scheduler, name string, hour, minute int) error {
	return sched.Register(scheduler.Job{
		Name:       name,
		Hour:       hour,
		Minute:     minute,
		EveryDay:   true,
		AlertGroup: cryptoCloseJob,
		Inputs: func(ctx context.Context, r scheduler.Run) ([]byte, error) {
			in, err := a.cryptoInputs(ctx, r.Scheduled)
			if err != nil {
				return nil, err
			}
			return json.Marshal(in)
		},
		Run: a.cryptoClose,
	})
}

// coins lists every coin the strategies list, sorted.
func (a *afterClose) coins() []string {
	var out []string
	for _, def := range a.strategy.Strategies {
		for _, sym := range def.Stocks {
			if coins.IsSymbol(sym) && !slices.Contains(out, sym) {
				out = append(out, sym)
			}
		}
	}
	slices.Sort(out)
	return out
}

func (a *afterClose) cryptoInputs(ctx context.Context, scheduled time.Time) (*cryptoCloseInputs, error) {
	in := &cryptoCloseInputs{StrategyHash: a.strategy.Hash, Coins: a.coins(),
		Tolerance: a.strategy.Limits.PriceCrossCheckTolerance.String()}
	set, err := holdings.AsOf(ctx, a.store.Reader(), a.clock.Now())
	if err != nil && !errors.Is(err, holdings.ErrNone) {
		return nil, err
	}
	in.Held = coinsIn(set)
	was, err := holdings.AsOf(ctx, a.store.Reader(), scheduled)
	if err != nil && !errors.Is(err, holdings.ErrNone) {
		return nil, err
	}
	cash, err := holdings.CashAsOf(ctx, a.store.Reader(), scheduled)
	if err != nil && !errors.Is(err, holdings.ErrNone) {
		return nil, err
	}
	in.WasHeld, in.SnapshotID, in.CashID = coinsIn(was), was.ID, cash.ID
	return in, nil
}

// coinsIn lists the coins on the allowed list that set holds.
func coinsIn(set holdings.Set) []string {
	var out []string
	for _, h := range set.Holdings {
		if _, ok := coins.Of(h.Symbol); ok {
			out = append(out, h.Symbol)
		}
	}
	return out
}

// cryptoEarlier reads what earlier attempts did for date: whether one
// succeeded, and each coin's recorded check (its Symbol, Outcome and Halt).
func (a *afterClose) cryptoEarlier(ctx context.Context, date string) (succeeded bool, checks map[string]prices.Check, err error) {
	q := a.store.Reader()
	if err := q.QueryRowContext(ctx,
		`SELECT EXISTS (SELECT 1 FROM job_runs WHERE job_name IN (?, ?) AND trading_date = ? AND outcome = 'succeeded')`,
		cryptoCloseJob, cryptoCloseRetryJob, date).Scan(&succeeded); err != nil {
		return false, nil, fmt.Errorf("reading the coins' earlier attempts: %w", err)
	}
	rows, err := q.QueryContext(ctx, `SELECT symbol, outcome, halt FROM crypto_checks WHERE utc_date = ?`, date)
	if err != nil {
		return false, nil, fmt.Errorf("reading the coins' earlier checks: %w", err)
	}
	defer func() { _ = rows.Close() }()
	checks = map[string]prices.Check{}
	for rows.Next() {
		var c prices.Check
		var outcome string
		var halted int
		if err := rows.Scan(&c.Symbol, &outcome, &halted); err != nil {
			return false, nil, fmt.Errorf("reading the coins' earlier checks: %w", err)
		}
		c.Outcome, c.Halt = prices.Outcome(outcome), halted == 1
		checks[c.Symbol] = c
	}
	if err := rows.Err(); err != nil {
		return false, nil, fmt.Errorf("reading the coins' earlier checks: %w", err)
	}
	return succeeded, checks, nil
}

// cryptoClose stores and checks the UTC day r.TradingDate, then values every
// book at it.
func (a *afterClose) cryptoClose(ctx context.Context, r scheduler.Run) error {
	log := a.log.With("job", r.Job, "trading_date", r.Date(), "input_hash", r.InputHash)
	succeeded, checks, err := a.cryptoEarlier(ctx, r.Date())
	if err != nil {
		return err
	}
	in, err := a.cryptoInputs(ctx, r.Scheduled)
	if err != nil {
		return err
	}
	// A coin with an agreed check keeps it, so a source that has since failed
	// cannot undo a good price. One whose dispute halted trading is left too,
	// once an attempt has finished: checking it again would halt trading again
	// after you had reviewed it and reset the switch. A dispute over a coin
	// not held then halted nothing, so it is checked again: it may be held now.
	settled := func(sym string) bool {
		c := checks[sym]
		return c.Outcome == prices.Agreed || c.Halt && succeeded
	}
	held := slices.DeleteFunc(slices.Clone(in.Held), settled)
	others := slices.DeleteFunc(slices.Concat(in.Coins, in.WasHeld), settled)
	if succeeded && len(held) == 0 && len(others) == 0 {
		return scheduler.Skip("an earlier attempt already checked this date's coins")
	}
	f := &prices.Fetcher{Primary: a.primary, Check: a.check, Clock: a.clock, Calendar: a.calendar,
		Store: a.store, Log: log, HistoryDays: signals.DefaultHistoryDays}
	day, err := f.FetchCryptoDay(ctx, r.TradingDate, prices.Stocks{Held: held, Watched: others},
		a.strategy.Limits.PriceCrossCheckTolerance)
	if err != nil {
		return err
	}
	if h := day.HaltSymbols(); len(h) > 0 {
		log.Error("held coin's price sources disagree: trading halts for review",
			"halt_cause", string(halt.PriceDisagreement), "symbol", strings.Join(h, ", "))
		if _, _, err := a.halts.Throw(ctx, halt.PriceDisagreement, day.Evidence()); err != nil {
			return err
		}
	}
	log.Info("coins' daily bars checked", "reason", store.FormatDate(r.TradingDate)+" UTC")
	closes, err := a.cryptoDayCloses(ctx, r.TradingDate)
	if err != nil {
		return err
	}
	return a.valueBooks(ctx, log, books.Scope{AsOf: r.Scheduled, Only: func(b holdings.Books, name string) bool {
		return holdsCoin(b, name) || !slices.ContainsFunc(b.Holdings(name), func(h holdings.Holding) bool { return closes[h.Symbol].IsZero() })
	}}, closes, r)
}

// cryptoDayCloses are the checked closes the books are valued at:
// each coin's on date, and each stock's on date or, when the stock market was
// shut, on its last trading day before.
func (a *afterClose) cryptoDayCloses(ctx context.Context, date time.Time) (map[string]money.Price, error) {
	stockDay := date
	open, err := a.calendar.IsTradingDay(date)
	if err == nil && !open {
		stockDay, err = a.calendar.PreviousTradingDay(date)
	}
	if err != nil {
		return nil, err
	}
	closes := map[string]money.Price{}
	for _, from := range []struct {
		date  time.Time
		coins bool
	}{{date, true}, {stockDay, false}} {
		bars, err := prices.UsableBars(ctx, a.store.Reader(), from.date)
		if err != nil {
			return nil, err
		}
		for _, b := range bars {
			if coins.IsSymbol(b.Symbol) == from.coins {
				closes[b.Symbol] = b.Close
			}
		}
	}
	return closes, nil
}
