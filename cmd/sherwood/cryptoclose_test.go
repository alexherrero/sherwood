package main

import (
	"context"
	"database/sql"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/alexherrero/sherwood/internal/clock"
	"github.com/alexherrero/sherwood/internal/config"
	"github.com/alexherrero/sherwood/internal/halt"
	"github.com/alexherrero/sherwood/internal/holdings"
	"github.com/alexherrero/sherwood/internal/holdings/holdingstest"
	"github.com/alexherrero/sherwood/internal/logging/loggingtest"
	"github.com/alexherrero/sherwood/internal/money"
	"github.com/alexherrero/sherwood/internal/notify"
	"github.com/alexherrero/sherwood/internal/prices/pricestest"
	"github.com/alexherrero/sherwood/internal/scheduler"
)

// newCoinBook is an after-close harness whose test-coin strategy owns half a
// bitcoin and 500.00 of cash from asOf on. Every amount is made up.
func newCoinBook(t *testing.T, strategy *config.Strategy, now, asOf time.Time, more ...holdings.Holding) *acHarness {
	t.Helper()
	h := newACWith(t, now, 1, strategy)
	h.registerCrypto(t)
	h.record(t, asOf, "500.00", append([]holdings.Holding{{Symbol: "CRYPTO:BTC", Quantity: money.MustParseQuantity("0.5"),
		AverageCost: money.MustParseMoney("1000.00"), Opened: day(t, "2026-11-20")}}, more...)...)
	return h
}

// registerCrypto adds the crypto close to the harness's scheduler.
func (h *acHarness) registerCrypto(t *testing.T) {
	t.Helper()
	log, _ := loggingtest.New(t)
	a := &afterClose{store: h.store, clock: h.clock, calendar: clock.NYSE(), log: log, strategy: h.strategy, mode: config.ModePaper,
		halts: h.halts, alerts: h.alerts, paper: h.paper, primary: h.primary, check: h.check}
	if err := a.registerCryptoClose(h.sched); err != nil {
		t.Fatal(err)
	}
}

// record imports the holdings and cash as of asOf, all of them test-coin's.
func (h *acHarness) record(t *testing.T, asOf time.Time, cash string, held ...holdings.Holding) {
	t.Helper()
	if _, _, err := holdings.Record(context.Background(), h.store, holdings.Snapshot{Source: holdings.SourceImport,
		AsOf: asOf, Cash: money.MustParseMoney(cash), Holdings: held}); err != nil {
		t.Fatal(err)
	}
	holdingstest.Own(t, h.store, "test-coin")
}

// coin gives BTC's daily bar on the UTC day date, from each source.
func (h *acHarness) coin(date, primary, cross string) {
	h.primary.Add(pricestest.Bar("CRYPTO:BTC", date, primary, primary, primary, primary, 10))
	h.check.Add(pricestest.Bar("CRYPTO:BTC", date, cross, cross, cross, cross, 10))
}

// inTx runs do in one write, committed when it succeeds.
func (h *acHarness) inTx(t *testing.T, do func(*sql.Tx) error) {
	t.Helper()
	tx, err := h.store.Writer().Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := do(tx); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
}

func (h *acHarness) coinValues(t *testing.T) []string {
	t.Helper()
	return h.strings(t, `SELECT trading_date || ' ' || run || ' ' || coalesce(value, 'none') || ' ' || coalesce(peak, 'none') || ' ' || skipped
		FROM book_values WHERE strategy = 'test-coin' ORDER BY id`)
}

func (h *acHarness) pauses(t *testing.T) []string {
	t.Helper()
	return h.strings(t, `SELECT strategy || ' ' || action || ' ' || source FROM strategy_pauses ORDER BY id`)
}

// The after-close run comes before a coin's day ends, so it leaves a coin
// strategy's book to the crypto close, which values it, once the coin's close
// is checked and pauses the strategy when its book has fallen too far, with the alert:
// on a trading day and on a weekend.
func TestTheCryptoCloseValuesACoinStrategyAndPausesItFarBelowItsPeak(t *testing.T) {
	// Friday 20 November, then the weekend.
	h := newCoinBook(t, cryptoStrategy(t), at(t, "2026-11-20", 9, 0), at(t, "2026-11-20", 10, 0))
	h.coin("2026-11-20", "1000.00", "1000.00")
	h.coin("2026-11-21", "1100.00", "1100.00")
	h.coin("2026-11-22", "100.00", "100.00")
	h.runAt(t, at(t, "2026-11-20", 16, 30))
	if got := h.pauses(t); len(got) != 0 {
		t.Fatalf("pauses %q before any fall", got)
	}
	h.runAt(t, at(t, "2026-11-20", 20, 15))
	h.runAt(t, at(t, "2026-11-21", 20, 15))
	want := []string{
		"2026-11-20 crypto-close 1000.00 1000.00 ",
		"2026-11-21 crypto-close 1050.00 1050.00 ",
	}
	if got := h.coinValues(t); !reflect.DeepEqual(got, want) {
		t.Fatalf("values %q, want %q\n%s", got, want, h.logs.String())
	}
	if got := h.pauses(t); len(got) != 0 {
		t.Fatalf("pauses %q before any fall", got)
	}

	// 550.00 is 48% below Saturday's 1050.00.
	h.runAt(t, at(t, "2026-11-22", 20, 15))
	if got := h.pauses(t); !reflect.DeepEqual(got, []string{"test-coin pause nas"}) {
		t.Fatalf("pauses %q, want test-coin paused\n%s", got, h.logs.String())
	}
	if got := h.strings(t, `SELECT reason FROM strategy_pauses`); !strings.Contains(got[0], "worth $550.00 at the 2026-11-22 close") ||
		!strings.Contains(got[0], "$1050.00 at the 2026-11-21 close") {
		t.Errorf("the pause's reason is %q", got[0])
	}
	if sent := h.alerts.Sent(); !slices.Contains(sent, notify.StrategyPaused()) {
		t.Errorf("alerts %v, want a strategy-paused alert", sent)
	}
}

// Sources that disagree on a held coin halt trading, and the book is recorded
// as not valued: no figure is taken from a price that failed its check.
func TestTheCryptoCloseDoesNotValueABookAtADisputedPrice(t *testing.T) {
	h := newCoinBook(t, cryptoStrategy(t), at(t, "2026-11-21", 9, 0), at(t, "2026-11-21", 10, 0))
	h.coin("2026-11-21", "1000.00", "500.00")
	h.runAt(t, at(t, "2026-11-21", 20, 15))
	if got := h.coinValues(t); !reflect.DeepEqual(got, []string{"2026-11-21 crypto-close none none no checked close for CRYPTO:BTC"}) {
		t.Errorf("values %q", got)
	}
	if got := h.strings(t, `SELECT cause FROM halts`); !reflect.DeepEqual(got, []string{"price_disagreement"}) {
		t.Errorf("halts %q", got)
	}
	if got := h.strings(t, `SELECT strategy FROM book_peaks`); len(got) != 0 {
		t.Errorf("peaks recorded for %q", got)
	}
}

// A crypto close made up the next day values the book as it stood at its own
// time, not with what the strategy has traded since.
func TestALateCryptoCloseValuesTheBookOfItsOwnDay(t *testing.T) {
	h := newCoinBook(t, cryptoStrategy(t), at(t, "2026-11-21", 9, 0), at(t, "2026-11-21", 10, 0))
	h.coin("2026-11-21", "1000.00", "1000.00")
	// More was bought on Sunday morning, before the late run.
	h.record(t, at(t, "2026-11-22", 9, 25), "900.00", holdings.Holding{Symbol: "CRYPTO:BTC", Quantity: money.MustParseQuantity("2"),
		AverageCost: money.MustParseMoney("1000.00"), Opened: day(t, "2026-11-20")})
	h.runAt(t, at(t, "2026-11-22", 12, 0))
	if got := h.coinValues(t); !reflect.DeepEqual(got, []string{"2026-11-21 crypto-close 1000.00 1000.00 "}) {
		t.Errorf("values %q, want Saturday's own 1000.00\n%s", got, h.logs.String())
	}
}

// A strategy holding a stock beside its coin is valued with the stock at its
// own latest trading day's checked close: that day's on a trading day, and
// Friday's on a Saturday.
func TestTheCryptoCloseValuesAStockBesideTheCoinAtItsLastClose(t *testing.T) {
	h := newCoinBook(t, mixedStrategy(t), at(t, "2026-11-20", 9, 0), at(t, "2026-11-20", 10, 0),
		holdings.Holding{Symbol: "BBB", Quantity: money.MustParseQuantity("3"), AverageCost: money.MustParseMoney("10.00"), Opened: day(t, "2026-11-19")})
	h.coin("2026-11-20", "1000.00", "1000.00")
	h.coin("2026-11-21", "1200.00", "1200.00")
	h.runAt(t, at(t, "2026-11-20", 16, 30))
	h.runAt(t, at(t, "2026-11-20", 20, 15))
	h.runAt(t, at(t, "2026-11-21", 20, 15))
	want := []string{
		"2026-11-20 crypto-close 1030.00 1030.00 ",
		"2026-11-21 crypto-close 1130.00 1130.00 ",
	}
	if got := h.coinValues(t); !reflect.DeepEqual(got, want) {
		t.Errorf("values %q, want %q\n%s", got, want, h.logs.String())
	}
}

// A coin a source has no bar for yet leaves the book unvalued, so the job
// tries once more that night, and the fall still pauses the strategy.
func TestACoinPriceThatComesLateIsStillCheckedThatNight(t *testing.T) {
	h := newCoinBook(t, cryptoStrategy(t), at(t, "2026-11-21", 9, 0), at(t, "2026-11-20", 10, 0))
	h.coin("2026-11-20", "1000.00", "1000.00")
	h.runAt(t, at(t, "2026-11-21", 9, 0)) // Friday's, made up late
	h.runAt(t, at(t, "2026-11-21", 20, 15))
	h.coin("2026-11-21", "100.00", "100.00")
	h.runAt(t, at(t, "2026-11-21", 22, 0))
	want := []string{
		"2026-11-20 crypto-close 1000.00 1000.00 ",
		"2026-11-21 crypto-close none none no checked close for CRYPTO:BTC",
		"2026-11-21 crypto-close-retry 550.00 1000.00 ",
	}
	if got := h.coinValues(t); !reflect.DeepEqual(got, want) {
		t.Fatalf("values %q, want %q\n%s", got, want, h.logs.String())
	}
	if got := h.pauses(t); !reflect.DeepEqual(got, []string{"test-coin pause nas"}) {
		t.Errorf("pauses %q, want test-coin paused", got)
	}
	// The next night's price is there at once, so its second try is skipped.
	h.coin("2026-11-22", "100.00", "100.00")
	h.runAt(t, at(t, "2026-11-22", 20, 15))
	h.runAt(t, at(t, "2026-11-22", 22, 0))
	if got := h.strings(t, `SELECT outcome FROM job_runs WHERE job_name = 'crypto-close-retry' AND trading_date = '2026-11-22'`); !reflect.DeepEqual(got, []string{"skipped"}) {
		t.Errorf("Sunday's second try %q, want skipped", got)
	}
}

// Money moved to the coin strategy on a weekend leaves its old book in the
// same night's values, so a date's values always add up to the account.
func TestADaysValuesAddUpToTheAccountWhenMoneyMoves(t *testing.T) {
	h := newCoinBook(t, mixedStrategy(t), at(t, "2026-11-20", 9, 0), at(t, "2026-11-20", 10, 0))
	h.coin("2026-11-20", "1000.00", "1000.00")
	h.coin("2026-11-21", "1000.00", "1000.00")
	h.runAt(t, at(t, "2026-11-20", 16, 30))
	h.runAt(t, at(t, "2026-11-20", 20, 15))
	h.clock.Set(at(t, "2026-11-21", 12, 0))
	h.inTx(t, func(tx *sql.Tx) error {
		bk, err := holdings.ReadBook(context.Background(), tx)
		if err != nil {
			return err
		}
		if err := bk.MoveCash("test-coin", "test-stock", money.MustParseMoney("200.00")); err != nil {
			return err
		}
		return bk.WriteMoves(context.Background(), tx)
	})
	h.runAt(t, at(t, "2026-11-21", 20, 15))
	got := h.strings(t, `SELECT trading_date || ' ' || strategy || ' ' || value FROM book_values WHERE run = 'crypto-close' ORDER BY id`)
	want := []string{
		"2026-11-20 test-coin 1000.00", "2026-11-20 test-stock 0.00", "2026-11-20 unassigned 0.00",
		"2026-11-21 test-coin 800.00", "2026-11-21 test-stock 200.00", "2026-11-21 unassigned 0.00",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("values %q, want %q\n%s", got, want, h.logs.String())
	}
}

// A coin sold before a late run is still priced, for the book of the day
// that held it.
func TestALateCryptoClosePricesACoinSoldSince(t *testing.T) {
	h := newCoinBook(t, cryptoStrategy(t), at(t, "2026-11-21", 9, 0), at(t, "2026-11-21", 10, 0),
		holdings.Holding{Symbol: "CRYPTO:ETH", Quantity: money.MustParseQuantity("1"), AverageCost: money.MustParseMoney("100.00"), Opened: day(t, "2026-11-20")})
	h.coin("2026-11-21", "1000.00", "1000.00")
	eth := pricestest.Bar("CRYPTO:ETH", "2026-11-21", "100.00", "100.00", "100.00", "100.00", 10)
	h.primary.Add(eth)
	h.check.Add(eth)
	h.inTx(t, func(tx *sql.Tx) error {
		_, err := holdings.Replace(context.Background(), tx, holdings.SourceFills, at(t, "2026-11-22", 9, 25), []holdings.Holding{{Symbol: "CRYPTO:BTC",
			Quantity: money.MustParseQuantity("0.5"), AverageCost: money.MustParseMoney("1000.00"), Opened: day(t, "2026-11-20")}})
		return err
	})
	h.runAt(t, at(t, "2026-11-22", 12, 0))
	if got := h.coinValues(t); !slices.Contains(got, "2026-11-21 crypto-close 1100.00 1100.00 ") {
		t.Errorf("values %q, want Saturday's 1100.00\n%s", got, h.logs.String())
	}
}

// twoCoins is cryptoStrategy listing ETH beside BTC.
func twoCoins(t *testing.T) *config.Strategy {
	t.Helper()
	s := cryptoStrategy(t)
	s.Strategies[0].Stocks = []string{"CRYPTO:BTC", "CRYPTO:ETH"}
	return s
}

// The second try is for the missing coin only. A price that agreed stays,
// though its source has failed since; and a dispute that halted trading does
// not halt it again after you have reviewed it and reset the switch.
func TestTheSecondTryLeavesWhatTheFirstSettled(t *testing.T) {
	for _, tc := range []struct{ name, cross, check, value, halts string }{
		{"agreed", "1000.00", "agreed", "2026-11-21 crypto-close-retry 1000.00 1000.00 ", "0"},
		{"disputed", "500.00", "disagreed", "2026-11-21 crypto-close-retry none none no checked close for CRYPTO:BTC", "1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newCoinBook(t, twoCoins(t), at(t, "2026-11-21", 9, 0), at(t, "2026-11-21", 10, 0))
			h.coin("2026-11-21", "1000.00", tc.cross)
			h.runAt(t, at(t, "2026-11-21", 20, 15)) // ETH is missing
			h.clock.Set(at(t, "2026-11-21", 21, 0))
			if tc.name == "disputed" {
				if _, err := h.halts.Reset(context.Background(), halt.ResetRequest{Reason: "Reviewed.", Device: "192.0.2.1", Through: 1}); err != nil {
					t.Fatal(err)
				}
			} else {
				h.primary.Fail("CRYPTO:BTC", errors.New("made-up outage"))
			}
			h.runAt(t, at(t, "2026-11-21", 22, 0))
			if got := h.strings(t, `SELECT outcome FROM crypto_checks WHERE symbol = 'CRYPTO:BTC' AND utc_date = '2026-11-21'`); !reflect.DeepEqual(got, []string{tc.check}) {
				t.Errorf("BTC's check %q, want %s", got, tc.check)
			}
			if got := h.coinValues(t); len(got) == 0 || got[len(got)-1] != tc.value {
				t.Errorf("values %q, want the last to be %q", got, tc.value)
			}
			if got := h.strings(t, `SELECT count(*) FROM halts`); got[0] != tc.halts {
				t.Errorf("%s halts, want %s", got[0], tc.halts)
			}
		})
	}
}

// A coin whose sources disagreed before anything held it halted nothing. If
// it is held by the second try and they still disagree, trading halts.
func TestADisputedCoinBoughtBetweenTheTriesHalts(t *testing.T) {
	h := newACWith(t, at(t, "2026-11-21", 9, 0), 1, cryptoStrategy(t))
	h.registerCrypto(t)
	h.record(t, at(t, "2026-11-21", 10, 0), "500.00")
	h.coin("2026-11-21", "1000.00", "500.00")
	h.runAt(t, at(t, "2026-11-21", 20, 15))
	if got := h.strings(t, `SELECT count(*) FROM halts`); got[0] != "0" {
		t.Fatalf("%s halts for a coin nothing holds", got[0])
	}
	h.record(t, at(t, "2026-11-21", 21, 0), "500.00", holdings.Holding{Symbol: "CRYPTO:BTC", Quantity: money.MustParseQuantity("0.5"),
		AverageCost: money.MustParseMoney("1000.00"), Opened: day(t, "2026-11-21")})
	h.runAt(t, at(t, "2026-11-21", 22, 0))
	if got := h.strings(t, `SELECT cause FROM halts`); !reflect.DeepEqual(got, []string{"price_disagreement"}) {
		t.Errorf("halts %q, want one for the disputed price", got)
	}
}

// When the first try fails and the second finishes the date, a restart runs
// the first again, and it leaves the date alone.
func TestARestartDoesNotRedoAFinishedCoinDay(t *testing.T) {
	h := newCoinBook(t, cryptoStrategy(t), at(t, "2026-11-21", 9, 0), at(t, "2026-11-21", 10, 0))
	h.coin("2026-11-21", "1000.00", "1000.00")
	h.runAt(t, at(t, "2026-11-21", 22, 0))
	// As if the first try had failed and the second had done the work.
	for _, q := range []string{
		`UPDATE job_runs SET outcome = 'failed', detail = 'Made-up failure.' WHERE job_name = 'crypto-close'`,
		`UPDATE job_runs SET outcome = 'succeeded', detail = '' WHERE job_name = 'crypto-close-retry'`,
	} {
		if _, err := h.store.Writer().Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	before := h.coinValues(t)
	h.primary.Fail("CRYPTO:BTC", errors.New("made-up outage"))
	h.clock.Set(at(t, "2026-11-22", 9, 0))
	log, _ := loggingtest.New(t)
	var err error
	if h.sched, err = scheduler.New(scheduler.Config{Store: h.store, Clock: h.clock, Calendar: clock.NYSE(), Logger: log, CatchUpDays: 1}); err != nil {
		t.Fatal(err)
	}
	h.registerCrypto(t)
	h.runAt(t, at(t, "2026-11-22", 9, 0))
	if got := h.coinValues(t); !reflect.DeepEqual(got, before) {
		t.Errorf("values %q after the restart, want %q", got, before)
	}
	if got := h.strings(t, `SELECT outcome FROM job_runs WHERE job_name = 'crypto-close' AND trading_date = '2026-11-21'`); !reflect.DeepEqual(got, []string{"skipped"}) {
		t.Errorf("the first try after the restart %q, want skipped", got)
	}
}

// A stock book whose stock has no close yet keeps its last value: the
// crypto close writes no "not valued" row for it.
func TestTheCryptoCloseLeavesAStockBookItCannotPrice(t *testing.T) {
	h := newCoinBook(t, mixedStrategy(t), at(t, "2026-11-20", 9, 0), at(t, "2026-11-20", 10, 0))
	h.inTx(t, func(tx *sql.Tx) error {
		_, err := holdings.Replace(context.Background(), tx, holdings.SourceFills, at(t, "2026-11-20", 11, 0), []holdings.Holding{{Symbol: "ZZZ",
			Quantity: money.MustParseQuantity("1"), AverageCost: money.MustParseMoney("10.00"), Opened: day(t, "2026-11-20")}})
		return err
	})
	h.coin("2026-11-20", "1000.00", "1000.00")
	h.runAt(t, at(t, "2026-11-20", 20, 15))
	if got := h.strings(t, `SELECT strategy FROM book_values WHERE run = 'crypto-close' ORDER BY id`); !reflect.DeepEqual(got, []string{"test-coin", "test-stock"}) {
		t.Errorf("the crypto close recorded %q, want no row for the unassigned ZZZ", got)
	}
}

// mixedStrategy is test-coin holding BTC and BBB, beside a stock strategy.
func mixedStrategy(t *testing.T) *config.Strategy {
	t.Helper()
	head, _, ok := strings.Cut(readRepoFile(t, "strategy.example.yaml"), "\nwatchlist:\n")
	if !ok {
		t.Fatal("the example file has no watchlist block")
	}
	rules := `
    rules:
      - type: breakout
        settings: {days: 2, exit_days: 2}
      - type: size_fixed_amount
        settings: {amount: "100.00"}
`
	s, err := config.ParseStrategy([]byte(head + `
watchlist: [AAA, BBB]
sectors: {AAA: sector-a, BBB: sector-b}
strategies:
  - name: test-coin
    capital: "500.00"
    stocks: [CRYPTO:BTC, BBB]
    runs: ["09:45", "15:55"]
    paper_only: true
    limits: {max_holdings: 20}` + rules + `
  - name: test-stock
    capital: "500.00"
    stocks: [AAA]
    limits: {max_holdings: 20}` + rules))
	if err != nil {
		t.Fatal(err)
	}
	return s
}
