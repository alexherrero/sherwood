package main

import (
	"context"
	"encoding/json"
	"errors"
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
// It then values each book with a coin and checks its max_loss_from_peak.
// The after-close run cannot: it comes before the coin's day has closed.

// cryptoCloseJob is the job's name. Never rename it once it has run.
const cryptoCloseJob = "crypto-close"

// cryptoCloseInputs is what the job reads; its JSON is hashed into the
// run's input hash.
type cryptoCloseInputs struct {
	StrategyHash string   `json:"strategy_hash"`
	Held         []string `json:"held"`
	Coins        []string `json:"coins"`
	Tolerance    string   `json:"tolerance"`
	// SnapshotID and CashID are the holdings and cash the books are valued
	// from: the newest as of the run's own time.
	SnapshotID int64 `json:"holdings_snapshot,omitempty"`
	CashID     int64 `json:"cash_reading,omitempty"`
}

// registerCryptoClose registers the job when a strategy lists a coin.
func (a *afterClose) registerCryptoClose(sched *scheduler.Scheduler) error {
	if len(a.coins()) == 0 {
		return nil
	}
	return sched.Register(scheduler.Job{
		Name:     cryptoCloseJob,
		Hour:     20,
		Minute:   15,
		EveryDay: true,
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
	switch {
	case err == nil:
		for _, h := range set.Holdings {
			if coins.IsSymbol(h.Symbol) {
				in.Held = append(in.Held, h.Symbol)
			}
		}
	case !errors.Is(err, holdings.ErrNone):
		return nil, err
	}
	was, err := holdings.AsOf(ctx, a.store.Reader(), scheduled)
	if err != nil && !errors.Is(err, holdings.ErrNone) {
		return nil, err
	}
	cash, err := holdings.CashAsOf(ctx, a.store.Reader(), scheduled)
	if err != nil && !errors.Is(err, holdings.ErrNone) {
		return nil, err
	}
	in.SnapshotID, in.CashID = was.ID, cash.ID
	return in, nil
}

// cryptoClose stores and checks the UTC day r.TradingDate, then values the
// books with a coin at it.
func (a *afterClose) cryptoClose(ctx context.Context, r scheduler.Run) error {
	log := a.log.With("job", r.Job, "trading_date", r.Date(), "input_hash", r.InputHash)
	in, err := a.cryptoInputs(ctx, r.Scheduled)
	if err != nil {
		return err
	}
	held := slices.DeleteFunc(slices.Clone(in.Held), func(s string) bool { _, ok := coins.Of(s); return !ok })
	f := &prices.Fetcher{Primary: a.primary, Check: a.check, Clock: a.clock, Calendar: a.calendar,
		Store: a.store, Log: log, HistoryDays: signals.DefaultHistoryDays}
	day, err := f.FetchCryptoDay(ctx, r.TradingDate, prices.Stocks{Held: held, Watched: in.Coins},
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
	closes, err := a.coinBookCloses(ctx, r.TradingDate)
	if err != nil {
		return err
	}
	return a.valueBooks(ctx, log, books.Scope{Only: a.hasCoin, AsOf: r.Scheduled}, closes, r)
}

// coinBookCloses are the checked closes the books with a coin are valued at:
// each coin's on date, and each stock's on date or, when the stock market was
// shut, on its last trading day before.
func (a *afterClose) coinBookCloses(ctx context.Context, date time.Time) (map[string]money.Price, error) {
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
