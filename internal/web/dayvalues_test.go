package web

import (
	"context"
	"database/sql"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/alexherrero/sherwood/internal/config"
	"github.com/alexherrero/sherwood/internal/holdings"
	"github.com/alexherrero/sherwood/internal/money"
	"github.com/alexherrero/sherwood/internal/signals"
	"github.com/alexherrero/sherwood/internal/store"
)

// Every amount here is made up.

// dayPrice records one five-minute price that began at start, Eastern, and
// was fetched once the bar had ended.
func (f *fixture) dayPrice(symbol, start, price string) {
	f.t.Helper()
	from := at(f.t, start)
	if _, err := f.store.Writer().Exec(
		`INSERT INTO intraday_prices (symbol, bar_start, price, source, fetched_at) VALUES (?, ?, ?, 'twelvedata', ?)`,
		symbol, store.FormatTime(from), price, store.FormatTime(from.Add(5*time.Minute))); err != nil {
		f.t.Fatal(err)
	}
}

// viewedSymbols records what the pages say they show.
type viewedSymbols struct{ symbols []string }

func (v *viewedSymbols) Viewed(symbols ...string) { v.symbols = append(v.symbols, symbols...) }

// dayFixture holds 10 AAAA, checked at $20.00 on Thursday and $21.00 on
// Friday, with $100 in cash, and Monday's prices up to 10:00 ET.
func dayFixture(t *testing.T) (*fixture, *viewedSymbols) {
	t.Helper()
	v := &viewedSymbols{}
	f := newFixtureWith(t, "paper", func(_ *fixture, c *Config) { c.DayPrices = v })
	f.recordPrices("2026-11-12", priceCheck{symbol: "AAAA", held: true, outcome: "agreed", close: "20.00"})
	f.recordPrices("2026-11-13", priceCheck{symbol: "AAAA", held: true, outcome: "agreed", close: "21.00"})
	f.recordHoldings("2026-11-02T15:00:00Z", "100.00", holding(t, "AAAA", "10", "18.00"))
	f.bookValue("unassigned", "2026-11-13", "310.00", "310.00", "")
	f.dayPrice("AAAA", "2026-11-13T20:55:00Z", "20.90") // Friday's last, beside its checked close
	f.dayPrice("AAAA", "2026-11-16T14:30:00Z", "21.50") // 09:30 ET
	f.dayPrice("AAAA", "2026-11-16T14:35:00Z", "22.00") // to 09:40
	return f, v
}

func TestThePagesShowWhatThingsAreWorthNow(t *testing.T) {
	f, v := dayFixture(t)
	home := f.page("/")
	wantIn(t, home, `<p class="summary-total">$320.00<span class="row-meta">Account value at 9:40 am ET, with cash</span></p>`,
		`Today <span class="delta delta--up">&#43;$10.00, up 3.2%</span>`)
	if !slices.Contains(v.symbols, "AAAA") {
		t.Error("Home did not ask for prices of what it shows")
	}
	wantIn(t, f.page("/portfolio"), `$320.00<span class="row-meta">With cash, 9:40 am ET</span>`, "not cross-checked")
	wantIn(t, f.page("/strategies/unassigned"), `<span id="book-value">$320.00</span>`, "At 9:40 am ET, $100.00 of it cash")
	wantIn(t, f.page("/stock/AAAA"), `<span id="stock-close">$22.00</span><span class="row-meta">At 9:40 am ET, not cross-checked</span>`,
		"&#43;$1.00, up 4.8%")

	// The evening run's checked close takes over, with no price from the day
	// left on any page.
	f.recordPrices("2026-11-16", priceCheck{symbol: "AAAA", held: true, outcome: "agreed", close: "23.00"})
	f.setNow(t, "2026-11-16 17:00")
	for _, path := range []string{"/", "/portfolio"} {
		body := f.page(path)
		wantIn(t, body, "$330.00")
		wantNotIn(t, body, "9:40 am")
	}
	wantIn(t, f.page("/stock/AAAA"), `$23.00</span><span class="row-meta">Close of Mon 16 Nov 2026</span>`)
}

func TestAShortRangeRunsFromTheCloseBefore(t *testing.T) {
	f, _ := dayFixture(t)
	c := readOf(t, f.page("/?range=1d"))
	if got := strings.Join(c.When, "|"); got != "Fri 13 Nov, 4:00 pm ET|Mon 16 Nov, 9:35 am ET|Mon 16 Nov, 9:40 am ET" {
		t.Errorf("the day's points are at %q", got)
	}
	// The checked close stands at 4:00 pm, over the day's own last price.
	if got := strings.Join(c.Lines[0].Value, "|"); got != "$310.00|$315.00|$320.00" {
		t.Errorf("the account is worth %q", got)
	}
	if got := strings.Join(c.Lines[0].Move, "|"); got != "$0.00|+$5.00|+$10.00" {
		t.Errorf("its moves are %q, want dollars", got)
	}
	body := f.page("/stock/AAAA?range=1d")
	// The average cost, $18.00, is off the day's prices and would flatten them.
	wantNotIn(t, body, "chart-ref--cost")
	stock := readOf(t, body)
	if got := strings.Join(stock.Lines[0].Value, "|"); got != "$21.00|$21.50|$22.00" {
		t.Errorf("the stock's prices are %q", got)
	}
	// Three days start at Wednesday's close, but nothing was recorded before
	// Thursday's: that, Friday in quarter hours, and Monday so far.
	three := readOf(t, f.page("/stock/AAAA?range=3d"))
	if len(three.X) != 1+26+1 || three.When[0] != "Thu 12 Nov, 4:00 pm ET" || three.When[27] != "Mon 16 Nov, 9:40 am ET" {
		t.Errorf("three days have %d points from %s", len(three.X), three.When[0])
	}
}

// A buy during the day counts from when it filled, not before.
func TestTheDaysValueFollowsWhatWasHeldThen(t *testing.T) {
	f, _ := dayFixture(t)
	f.recordHoldings("2026-11-16T14:37:00Z", "78.50", holding(t, "AAAA", "11", "18.32"))
	c := readOf(t, f.page("/?range=1d"))
	if got := strings.Join(c.Lines[0].Value, "|"); got != "$310.00|$315.00|$320.50" {
		t.Errorf("the account is worth %q", got)
	}
}

// Today's change is what the account gained: a share bought today counts from
// its price then, one sold today up to its price then, and yesterday's trades
// not at all.
func TestTodaysChangeLeavesOutMovesFromBeforeABuy(t *testing.T) {
	for _, c := range []struct {
		name, cash, shares, want string
		trade                    func(f *fixture)
	}{
		{"nothing traded", "100.00", "10", "&#43;$10.00, up 3.2%", func(*fixture) {}},
		// 10 held gain $1.00 each, and the one bought at 21.75 gains $0.25.
		{"one bought", "78.25", "11", "&#43;$10.25, up 3.3%", func(f *fixture) { f.filledOn("2026-11-16", "unassigned", signals.KindBuy, "AAAA", "21.75", "") }},
		// 9 held gain $1.00 each, and the one sold at 21.50 gained $0.50.
		{"one sold", "121.50", "9", "&#43;$9.50, up 3.1%", func(f *fixture) { f.filledOn("2026-11-16", "unassigned", signals.KindTrim, "AAAA", "21.50", "") }},
		{"one bought on Friday", "80.00", "10", "&#43;$10.00, up 3.4%", func(f *fixture) { f.filledOn("2026-11-13", "unassigned", signals.KindBuy, "AAAA", "20.00", "") }},
		// BBBB, all sold at 32.00, closed at 30.00 on Friday.
		{"another sold out", "132.00", "10", "&#43;$12.00, up 3.5%", func(f *fixture) {
			f.recordPrices("2026-11-10", priceCheck{symbol: "BBBB", held: true, outcome: "agreed", close: "30.00"})
			f.filledOn("2026-11-16", "unassigned", signals.KindTrim, "BBBB", "32.00", "")
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			f, _ := dayFixture(t)
			c.trade(f)
			f.recordHoldings("2026-11-16T14:37:00Z", c.cash, holding(t, "AAAA", c.shares, "18.00"))
			for _, path := range []string{"/", "/portfolio", "/portfolio?book=unassigned"} {
				wantIn(t, f.page(path), `Today <span class="delta delta--up">`+c.want+"</span>")
			}
		})
	}
}

// A stock with no price from today yet has not moved today, whatever it did
// on Friday.
func TestTodaysChangeIsOfOneDay(t *testing.T) {
	f := newFixture(t)
	f.recordPrices("2026-11-12", priceCheck{symbol: "AAAA", held: true, outcome: "agreed", close: "20.00"},
		priceCheck{symbol: "BBBB", held: true, outcome: "agreed", close: "50.00"})
	f.recordPrices("2026-11-13", priceCheck{symbol: "AAAA", held: true, outcome: "agreed", close: "21.00"},
		priceCheck{symbol: "BBBB", held: true, outcome: "agreed", close: "55.00"})
	f.recordHoldings("2026-11-02T15:00:00Z", "100.00", holding(t, "AAAA", "10", "18.00"), holding(t, "BBBB", "10", "50.00"))
	wantIn(t, f.page("/"), `Fri 13 Nov <span class="delta delta--up">&#43;$60.00, up 7.5%</span>`)
	f.dayPrice("AAAA", "2026-11-16T14:30:00Z", "20.90")
	wantIn(t, f.page("/"), `Today <span class="delta delta--down">−$1.00, down 0.1%</span>`)
}

// Friday's price check failed and nothing has come in on Monday: the figures
// are Friday afternoon's, and say so.
func TestAPriceFromAnotherDaySaysWhichDay(t *testing.T) {
	f := newFixture(t)
	f.recordPrices("2026-11-12", priceCheck{symbol: "AAAA", held: true, outcome: "agreed", close: "20.00"})
	f.recordHoldings("2026-11-02T15:00:00Z", "100.00", holding(t, "AAAA", "10", "18.00"))
	f.dayPrice("AAAA", "2026-11-13T20:55:00Z", "22.00")
	wantIn(t, f.page("/"), "Account value at 4:00 pm ET on Fri 13 Nov, with cash", `Fri 13 Nov <span class="delta delta--up">&#43;$20.00`)
	wantIn(t, f.page("/portfolio"), "With cash, 4:00 pm ET on Fri 13 Nov", `Fri 13 Nov <span`)
	wantIn(t, f.page("/stock/AAAA"), "At 4:00 pm ET on Fri 13 Nov, not cross-checked")
}

// A fill written down after Friday's close, for shares held since its open,
// is in the value Monday's line starts from.
func TestADaysLineStartsFromWhatWasHeldOvernight(t *testing.T) {
	f, _ := dayFixture(t)
	f.recordHoldings("2026-11-13T21:30:00Z", "80.00", holding(t, "AAAA", "11", "18.18"))
	if got := strings.Join(readOf(t, f.page("/?range=1d")).Lines[0].Value, "|"); got != "$311.00|$316.50|$322.00" {
		t.Errorf("the account is worth %q", got)
	}
}

func TestAShortRangeWithNoPricesSaysWhy(t *testing.T) {
	f := newFixture(t)
	f.recordPrices("2026-11-13", priceCheck{symbol: "AAAA", held: true, outcome: "agreed", close: "21.00"})
	f.recordHoldings("2026-11-02T15:00:00Z", "100.00", holding(t, "AAAA", "10", "18.00"))
	f.bookValue("unassigned", "2026-11-13", "310.00", "310.00", "")
	for _, path := range []string{"/?range=1d", "/stock/AAAA?range=5d", "/strategies/unassigned?range=3d"} {
		body := f.page(path)
		wantIn(t, body, noDayPrices)
		wantNotIn(t, body, "data-read")
	}
}

// When Friday's close was never checked, Monday's change is measured from
// Friday's last price of the day, not from Thursday's close.
func TestTodaysChangeIsNeverTwoDays(t *testing.T) {
	f := newFixture(t)
	f.recordPrices("2026-11-12", priceCheck{symbol: "AAAA", held: true, outcome: "agreed", close: "20.00"})
	f.recordHoldings("2026-11-02T15:00:00Z", "100.00", holding(t, "AAAA", "10", "18.00"))
	f.dayPrice("AAAA", "2026-11-16T14:35:00Z", "22.00")
	wantIn(t, f.page("/"), "Today&#39;s change is not shown")
	f.dayPrice("AAAA", "2026-11-13T20:55:00Z", "21.00")
	wantIn(t, f.page("/"), "&#43;$10.00, up 3.2%")
}

// The paper record is a record: it keeps to the checked closes.
func TestThePaperRecordKeepsToCheckedCloses(t *testing.T) {
	f, _ := dayFixture(t)
	wantNotIn(t, f.page("/settings"), "$320.00")
}

// coinBook holds 0.001 made-up bitcoin in test-coin's book, with $100 of the
// account's cash in it, as the evening run of Monday 16 November leaves it: the
// other books valued, and this one skipped because the coin's day has not closed.
func coinBook(t *testing.T) *fixture {
	t.Helper()
	f := newFixtureWith(t, config.ModePaper, func(_ *fixture, cfg *Config) { cfg.Strategy = coinStrategy(t) })
	f.recordCoinClose("2026-11-15", "CRYPTO:BTC", "50000.00")
	f.recordHoldings("2026-11-02T14:00:00Z", "300.00", holding(t, "CRYPTO:BTC", "0.001", "50000.00"))
	f.assignTo("test-coin", "CRYPTO:BTC", "0.001")
	f.changeBook(func(ctx context.Context, tx *sql.Tx, bk *holdings.Book) error {
		if err := bk.MoveCash(holdings.Unassigned, "test-coin", money.MustParseMoney("100.00")); err != nil {
			return err
		}
		return bk.WriteMoves(ctx, tx)
	})
	f.bookValue("test-coin", "2026-11-13", "125.00", "125.00", "")
	f.bookValue("test-coin", "2026-11-16", "", "", "no checked close for CRYPTO:BTC")
	f.bookValue("unassigned", "2026-11-13", "200.00", "200.00", "")
	f.bookValue("unassigned", "2026-11-16", "200.00", "200.00", "")
	f.setNow(t, "2026-11-16 18:30")
	return f
}

const (
	coinPath  = strategiesPath + "/test-coin"
	coinNoWay = "Not valued at the Mon 16 Nov 2026 close: no checked close for CRYPTO:BTC."
)

func TestAStrategyHoldingACoinIsWorthItsNewestPrice(t *testing.T) {
	f := coinBook(t)
	// The newest price is Sunday's: older than the evening it was skipped.
	for _, path := range []string{"/", strategiesPath, coinPath} {
		wantIn(t, f.page(path), coinNoWay)
	}
	f.dayPrice("CRYPTO:BTC", "2026-11-16T22:55:00Z", "55000.00") // to 18:00 ET
	wantIn(t, f.page(coinPath), `<span id="book-value">$155.00</span>`, "At 6:00 pm ET, $100.00 of it cash", "24.0%")
	home := f.page("/")
	wantIn(t, home, "$155.00", "the whole account &#43;9.2% to Mon 16 Nov 2026", "test-coin &#43;24.0% to Mon 16 Nov 2026")
	wantIn(t, f.page(strategiesPath), "$155.00")
	for _, path := range []string{"/", strategiesPath, coinPath} {
		wantNotIn(t, f.page(path), "Not valued")
	}
}

func TestASkippedStrategyThatHasSoldEverythingIsItsCash(t *testing.T) {
	f := coinBook(t)
	f.setNow(t, "2026-11-17 10:00")
	f.changeBook(func(ctx context.Context, tx *sql.Tx, bk *holdings.Book) error {
		if err := bk.Sell("test-coin", "CRYPTO:BTC", money.MustParseQuantity("0.001"), money.MustParsePrice("48000.00")); err != nil {
			return err
		}
		_, _, err := bk.Write(ctx, tx, holdings.SourcePaper, f.clock.Now())
		return err
	})
	for _, path := range []string{"/", strategiesPath, coinPath} {
		body := f.page(path)
		wantIn(t, body, "$148.00")
		wantNotIn(t, body, "Not valued")
	}
	wantIn(t, f.page("/"), "test-coin &#43;18.4% to Mon 16 Nov 2026")
}

func TestASkippedStrategyWithAnOldCloseStaysNotValued(t *testing.T) {
	f := newFixture(t)
	f.recordPrices("2026-11-12", priceCheck{symbol: "AAAA", held: true, outcome: "agreed", close: "20.00"})
	f.recordHoldings("2026-11-02T14:00:00Z", "100.00", holding(t, "AAAA", "10", "18.00"))
	f.assignTo("example-trend", "AAAA", "10")
	f.bookValue("example-trend", "2026-11-12", "200.00", "200.00", "")
	f.bookValue("example-trend", "2026-11-13", "", "", "no checked close for AAAA")
	wantIn(t, f.page(strategiesPath+"/example-trend"), `<span id="book-value">Not available</span>`,
		"Not valued at the Fri 13 Nov 2026 close: no checked close for AAAA.")
}
