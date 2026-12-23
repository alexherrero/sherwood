package web

import (
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/alexherrero/sherwood/internal/config"
	"github.com/alexherrero/sherwood/internal/holdings"
	"github.com/alexherrero/sherwood/internal/money"
	"github.com/alexherrero/sherwood/internal/orders"
	"github.com/alexherrero/sherwood/internal/risk"
	"github.com/alexherrero/sherwood/internal/signals"
)

// Every symbol, price and amount here is made up, and nothing here is
// financial advice. The clock starts at 10:00 ET on Mon 16 Nov 2026, after
// that day's 09:35 send, so a hand order is for Tue 17 Nov, priced from Mon
// 16 Nov's closes.

const handPage = strategiesPath + "/test-hold"

// handFixture is holdFixture with Monday's closes recorded and, when kept is
// set, 5 KO held in test-hold's book.
func handFixture(t *testing.T, kept bool, edit func(*fixture, *Config)) *fixture {
	t.Helper()
	f := newFixtureWith(t, config.ModePaper, func(f *fixture, c *Config) {
		c.Strategy = holdStrategy(t)
		if edit != nil {
			edit(f, c)
		}
	})
	var held []holdings.Holding
	if kept {
		held = append(held, holding(t, "KO", "5", "19.00"))
	}
	f.recordHoldings("2026-11-16T14:00:00Z", "1000.00", held...)
	ctx := context.Background()
	if err := orders.Update(ctx, f.store, func(tx *sql.Tx) error {
		bk, err := holdings.ReadBook(ctx, tx)
		if err != nil {
			return err
		}
		if kept {
			if err := bk.Assign("test-hold", "KO", money.MustParseQuantity("5")); err != nil {
				return err
			}
		}
		if err := bk.MoveCash(holdings.Unassigned, "test-hold", money.MustParseMoney("500.00")); err != nil {
			return err
		}
		return bk.WriteMoves(ctx, tx)
	}); err != nil {
		t.Fatal(err)
	}
	f.recordPrices("2026-11-16",
		priceCheck{symbol: "AAPL", outcome: "agreed", close: "10.00"},
		priceCheck{symbol: "KO", held: kept, outcome: "agreed", close: "20.00"},
		priceCheck{symbol: "MSFT", outcome: "agreed", close: "12.00"})
	return f
}

// placeHand posts a hand order to strategy's page with the given fields and
// the token, from addr.
func (f *fixture) placeHand(strategy, addr, token string, fields ...string) *httptest.ResponseRecorder {
	f.t.Helper()
	c, csrf := f.session()
	form := url.Values{TokenField: {csrf}, handToken: {token}}
	for i := 0; i+1 < len(fields); i += 2 {
		form.Set(fields[i], fields[i+1])
	}
	w := f.do(req{method: http.MethodPost, path: strategiesPath + "/" + strategy + "/order", form: form, cookie: c,
		headers: fromAddr(addr)})
	f.next = w.Header().Get("Location")
	return w
}

func (f *fixture) ordersFor(day string) []orders.Order {
	f.t.Helper()
	list, err := orders.ForDate(context.Background(), f.store.Reader(), date(f.t, day))
	if err != nil {
		f.t.Fatal(err)
	}
	return list
}

// phonePage reads a page from the approval device.
func (f *fixture) phonePage(path string) string {
	f.t.Helper()
	w := f.do(req{method: http.MethodGet, path: path, headers: fromAddr(phoneAddr)})
	if w.Code != http.StatusOK {
		f.t.Fatalf("GET %s = %d: %s", path, w.Code, w.Body.String())
	}
	return w.Body.String()
}

func wantBack(t *testing.T, w *httptest.ResponseRecorder, page string) {
	t.Helper()
	if w.Code != http.StatusSeeOther || !strings.HasPrefix(w.Header().Get("Location"), page+"?result=hand&n=") {
		t.Fatalf("status %d, Location %q; want 303 to %s?result=hand", w.Code, w.Header().Get("Location"), page)
	}
}

// TestAHandBuyByDollarsIsPlacedAndApproved checks a dollar buy is sized at
// the limit, passes the risk check, is approved by placing it, and a second
// post of the same form finds it.
func TestAHandBuyByDollarsIsPlacedAndApproved(t *testing.T) {
	f := handFixture(t, false, nil)
	wantIn(t, f.phonePage(handPage), "Place an order by hand", "For Tue 17 Nov.")
	r := f.placeHand("test-hold", phoneAddr, "token-1", handSide, "buy", handSymbol, "aapl", handAmount, "100")
	wantBack(t, r, handPage)
	list := f.ordersFor("2026-11-17")
	if len(list) != 1 {
		t.Fatalf("orders %+v, want one", list)
	}
	o := list[0]
	// 100.00 at a limit of 10.10 (10.00 plus 1%) is 9 whole shares.
	if o.State != orders.Approved || o.Kind != signals.KindBuy || o.Symbol != "AAPL" || o.Quantity.String() != "9" ||
		o.Price == nil || o.Price.String() != "10.10" || !strings.HasPrefix(o.Reason, "Placed by hand on the approval device "+phoneAddr) {
		t.Errorf("order %+v", o)
	}
	hist, err := orders.History(context.Background(), f.store.Reader(), o.ID)
	if err != nil {
		t.Fatal(err)
	}
	var actors []string
	for _, e := range hist {
		actors = append(actors, string(e.Actor)+":"+string(e.To))
	}
	if strings.Join(actors, " ") != "operator:proposed risk:awaiting_approval operator:approved" {
		t.Errorf("history %q", actors)
	}
	wantIn(t, f.page(f.next), "Placed and approved: buy 9 AAPL for test-hold.", "at a limit of 10.10")

	wantBack(t, f.placeHand("test-hold", phoneAddr, "token-1", handSide, "buy", handSymbol, "AAPL", handAmount, "100"), handPage)
	if n := len(f.ordersFor("2026-11-17")); n != 1 {
		t.Errorf("%d orders after the form was sent twice, want 1", n)
	}
	wantIn(t, f.page(f.next), "That order was already placed.")
}

// TestHandOrdersBySharesAddAndSell checks a share buy of a held stock is an
// add, a part sell is a trim, a sell of more than the book holds is refused,
// and selling all sells only what the session's sells do not already cover.
func TestHandOrdersBySharesAddAndSell(t *testing.T) {
	f := handFixture(t, true, nil)
	wantIn(t, f.phonePage(handPage), "KO · 5 sh")
	f.placeHand("test-hold", phoneAddr, "t-add", handSide, "buy", handSymbol, "KO", handShares, "2")
	f.placeHand("test-hold", phoneAddr, "t-more", handSide, "sell", handSymbol, "KO", handShares, "6")
	wantIn(t, f.page(f.next), "Not placed.", "test-hold holds 5 shares of KO, fewer than the 6 asked.")
	f.placeHand("test-hold", phoneAddr, "t-trim", handSide, "sell", handSymbol, "KO", handShares, "2")
	f.placeHand("test-hold", phoneAddr, "t-over", handSide, "sell", handSymbol, "KO", handShares, "4")
	wantIn(t, f.page(f.next), "2 are already in sells for Tue 17 Nov, so 3 are left to sell, fewer than the 4 asked.")
	f.placeHand("test-hold", phoneAddr, "t-rest", handSide, "sell", handSymbol, "KO", handAll, "1")
	f.placeHand("test-hold", phoneAddr, "t-again", handSide, "sell", handSymbol, "KO", handAll, "1")
	wantIn(t, f.page(f.next), "test-hold&#39;s 5 shares of KO are already in sells for Tue 17 Nov.")
	f.placeHand("test-hold", phoneAddr, "t-none", handSide, "sell", handSymbol, "AAPL", handAll, "1")
	wantIn(t, f.page(f.next), "test-hold holds no AAPL to sell.")
	var got []string
	for _, o := range f.ordersFor("2026-11-17") {
		got = append(got, string(o.Kind)+" "+o.Quantity.String()+" "+string(o.State))
	}
	if want := "add 2 approved|trim 2 approved|sell 3 approved"; strings.Join(got, "|") != want {
		t.Errorf("orders %q, want %q", got, want)
	}
}

// TestApprovingASellPastTheBookBlocksIt checks approval adds up the
// strategy's sells: a rule's sell of all 5 shares, approved after a hand
// sell of 2, would sell 7 of 5, so it is blocked.
func TestApprovingASellPastTheBookBlocksIt(t *testing.T) {
	f := handFixture(t, true, nil)
	ctx := context.Background()
	var rule orders.Order
	if err := orders.Update(ctx, f.store, func(tx *sql.Tx) error {
		o, _, err := orders.Create(ctx, tx, orders.New{Strategy: "test-hold", Symbol: "KO", Date: date(t, "2026-11-17"),
			Kind: signals.KindSell, Quantity: money.MustParseQuantity("5"), Reason: "Made-up rule: KO fell below its line",
			StrategyHash: strings.Repeat("a", 64)}, orders.Proposer, f.clock.Now())
		if err != nil {
			return err
		}
		rule, err = orders.Move(ctx, tx, o.ID, orders.Change{To: orders.AwaitingApproval, Actor: orders.Risk,
			At: f.clock.Now(), Reason: "The risk check passed."})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	f.placeHand("test-hold", phoneAddr, "t-hand", handSide, "sell", handSymbol, "KO", handShares, "2")
	wantApprovals(t, f.act(approvePath, rule.ID, fromAddr(phoneAddr)), "blocked")
	if o := f.order(rule.ID); o.State != orders.Blocked ||
		!strings.Contains(f.lastEvent(rule.ID).Reason, "2 are already in approved sells for Tue 17 Nov, so this sell of 5 would sell more than it holds") {
		t.Errorf("rule's sell %s: %q", o.State, f.lastEvent(rule.ID).Reason)
	}
}

// TestAHandOrdersNoticeShowsOnlyOnItsOwnPage checks one action's outcome
// never shows on another page.
func TestAHandOrdersNoticeShowsOnlyOnItsOwnPage(t *testing.T) {
	f := handFixture(t, false, nil)
	f.placeHand("test-hold", phoneAddr, "t", handSide, "buy", handSymbol, "AAPL", handShares, "1")
	if b := f.page(strategiesPath + "/example-trend?result=hand"); strings.Contains(b, "Placed and approved") {
		t.Error("the outcome showed on another strategy's page")
	}
	wantIn(t, f.page(f.next), "Placed and approved: buy 1 AAPL for test-hold.")
}

// TestHandOrdersThatCannotBePlaced checks the refusals that record nothing.
func TestHandOrdersThatCannotBePlaced(t *testing.T) {
	f := handFixture(t, false, nil)
	for _, c := range []struct {
		fields []string
		want   string
	}{
		{[]string{handSide, "buy", handSymbol, "DDDD", handAmount, "100"}, "DDDD has no checked close yet"},
		{[]string{handSide, "buy", handSymbol, "CRYPTO:BTC", handAmount, "100"}, "A coin trades at its strategy"},
		{[]string{handSide, "buy", handSymbol, "AAPL", handAmount, "5"}, "buys no whole share of AAPL"},
		{[]string{handSide, "buy", handSymbol, "AAPL"}, "Give a dollar amount or the shares to buy."},
		{[]string{handSide, "buy", handSymbol, "AAPL", handShares, "1.5"}, "Not placed."},
		{[]string{handSide, "hold", handSymbol, "AAPL"}, "Choose to buy or to sell."},
	} {
		wantBack(t, f.placeHand("test-hold", phoneAddr, "t", c.fields...), handPage)
		wantIn(t, f.page(f.next), c.want, "Nothing was recorded.")
	}
	wantBack(t, f.placeHand("example-gone", phoneAddr, "t", handSide, "buy", handSymbol, "AAPL", handAmount, "50"),
		strategiesPath+"/example-gone")
	if n := len(f.ordersFor("2026-11-17")); n != 0 {
		t.Errorf("%d orders, want none", n)
	}
}

func TestAScheduledStrategyTakesNoHandOrder(t *testing.T) {
	f := newFixtureWith(t, config.ModePaper, func(_ *fixture, c *Config) { c.Strategy = coinStrategy(t) })
	if strings.Contains(f.page(strategiesPath+"/test-coin"), "Place an order by hand") {
		t.Error("the card shows for a strategy with its own runs")
	}
	f.placeHand("test-coin", phoneAddr, "t", handSide, "buy", handSymbol, "AAPL", handAmount, "50")
	wantIn(t, f.page(f.next), "test-coin trades at its own runs")
}

func TestARiskRefusalBlocksTheHandOrder(t *testing.T) {
	f := handFixture(t, false, nil)
	f.checker.setRefuse(true)
	f.placeHand("test-hold", phoneAddr, "t", handSide, "buy", handSymbol, "AAPL", handAmount, "50")
	list := f.ordersFor("2026-11-17")
	if len(list) != 1 || list[0].State != orders.Blocked {
		t.Fatalf("orders %+v, want one blocked", list)
	}
	wantIn(t, f.page(f.next), "Not placed: the risk check refused it.", "recorded as blocked")
}

// TestTheDailyCapCountsHandOrders checks, with the real risk check, that
// hand orders count toward the strategy's max_orders_per_day of 3.
func TestTheDailyCapCountsHandOrders(t *testing.T) {
	f := handFixture(t, false, func(_ *fixture, c *Config) { c.Checker = risk.Standard{} })
	for i, sym := range []string{"AAPL", "KO", "MSFT", "AAPL"} {
		f.placeHand("test-hold", phoneAddr, "cap-"+string(rune('a'+i)), handSide, "buy", handSymbol, sym, handShares, "1")
	}
	var got []string
	for _, o := range f.ordersFor("2026-11-17") {
		got = append(got, o.Symbol+" "+string(o.State))
	}
	if strings.Join(got, "|") != "AAPL approved|KO approved|MSFT approved|AAPL blocked" {
		t.Fatalf("orders %q, want the fourth blocked", got)
	}
	body := f.page(f.next)
	wantIn(t, body, "Not placed: the risk check refused it.", "3 orders were already sent or approved today; the limit is 3 a day.")
}

// TestAHandOrderBeforeTheSendIsForToday checks an order placed before 09:35
// on a trading day is for that day, and one after it for the next.
func TestAHandOrderBeforeTheSendIsForToday(t *testing.T) {
	f := handFixture(t, false, nil)
	f.setNow(t, "2026-11-17 09:00")
	f.placeHand("test-hold", phoneAddr, "early", handSide, "buy", handSymbol, "AAPL", handShares, "1")
	f.setNow(t, "2026-11-17 09:40")
	f.placeHand("test-hold", phoneAddr, "late", handSide, "buy", handSymbol, "MSFT", handShares, "1")
	if a, b := f.ordersFor("2026-11-17"), f.ordersFor("2026-11-18"); len(a) != 1 || a[0].Symbol != "AAPL" ||
		len(b) != 1 || b[0].Symbol != "MSFT" {
		t.Errorf("17 Nov %+v, 18 Nov %+v", a, b)
	}
}

func TestHandOrdersNeedAnApprovalDevice(t *testing.T) {
	f := handFixture(t, false, nil)
	if r := f.placeHand("test-hold", laptopAddr, "t", handSide, "buy", handSymbol, "AAPL", handAmount, "50"); r.Code != http.StatusForbidden {
		t.Errorf("status %d, want 403", r.Code)
	}
	if n := len(f.ordersFor("2026-11-17")); n != 0 {
		t.Errorf("%d orders, want none", n)
	}
	w := f.do(req{method: http.MethodGet, path: handPage, headers: fromAddr(laptopAddr)})
	if strings.Contains(w.Body.String(), "Place an order by hand") {
		t.Error("the card shows on a device that is not an approval device")
	}
}

// A stock's page links each strategy that holds it to that strategy's hand
// order form, filled in for the stock, on an approval device only.
func TestAStocksPageLinksToTheHandOrderForm(t *testing.T) {
	f := handFixture(t, true, nil)
	body := f.phonePage("/stock/KO")
	buy := handPage + "?symbol=KO&amp;side=buy#hand-order"
	sell := handPage + "?symbol=KO&amp;side=sell#hand-order"
	wantIn(t, body, `<a href="`+buy+`">Buy more<span class="visually-hidden"> for test-hold</span></a>`,
		`<a href="`+sell+`">Sell<span class="visually-hidden"> from test-hold</span></a>`)
	wantNotIn(t, f.page("/stock/KO"), "row-actions")

	// The links open the form and fill it: the symbol to buy, or the holding
	// to sell.
	wantIn(t, f.phonePage(handPage+"?symbol=KO&side=buy"), `id="hand-order" open>`)
	wantNotIn(t, f.phonePage(handPage), `id="hand-order" open>`)
	wantIn(t, f.phonePage(handPage+"?symbol=KO&side=buy"), `id="hand-buy-symbol" name="symbol" autocapitalize="characters" autocomplete="off" required value="KO">`)
	wantIn(t, f.phonePage(handPage+"?symbol=KO&side=sell"), `<option value="KO" selected>KO · 5 sh</option>`)
	page := f.phonePage(handPage + "?symbol=MSFT&side=sell")
	wantIn(t, page, `<option value="KO">KO · 5 sh</option>`)
	wantNotIn(t, page, "selected", `required value=`)

	// The unassigned book and a strategy with its own runs get no links.
	line := bookLine{strategy: holdings.Unassigned}
	f.srv.handLinks(&line, "KO")
	coin := newFixtureWith(t, config.ModePaper, func(_ *fixture, c *Config) { c.Strategy = coinStrategy(t) })
	scheduled := bookLine{strategy: "test-coin"}
	coin.srv.handLinks(&scheduled, "KO")
	if line.Buy != "" || scheduled.Buy != "" || scheduled.Sell != "" {
		t.Errorf("links %q, %q, want none", line.Buy, scheduled.Buy)
	}
}

// A strategy's page leads with a link to its hand order card, and Approvals
// lists the strategies to order for by hand, on an approval device.
func TestHandOrdersAreATapAway(t *testing.T) {
	f := handFixture(t, false, nil)
	inOrder(t, f.phonePage(handPage), `<a class="page-link" href="#hand-order">Buy or sell</a>`, `id="hand-order"`)
	wantNotIn(t, f.page(handPage), "Buy or sell")

	approvals := f.phonePage("/approvals")
	wantIn(t, approvals, "<summary>Place an order by hand",
		`<a class="row row-link" href="/strategies/test-hold#hand-order"><span class="row-label">test-hold</span>`)
	wantNotIn(t, f.page("/approvals"), "Place an order by hand")

	coin := newFixtureWith(t, config.ModePaper, func(_ *fixture, c *Config) { c.Strategy = coinStrategy(t) })
	wantNotIn(t, coin.phonePage("/approvals"), "/strategies/test-coin#hand-order")
}

// TestAHandBuyFromTheStrategysOwnList checks a strategy buys a stock on its
// own list that is not on the watchlist, and is refused one that is only on
// another strategy's list.
func TestAHandBuyFromTheStrategysOwnList(t *testing.T) {
	f := handFixture(t, false, func(_ *fixture, c *Config) {
		c.Checker = risk.Standard{}
		c.Strategy.Watchlist = []string{"AAPL"}
	})
	f.placeHand("test-hold", phoneAddr, "own-a", handSide, "buy", handSymbol, "KO", handShares, "1")
	f.placeHand("test-hold", phoneAddr, "own-b", handSide, "buy", handSymbol, "MSFT", handShares, "1")
	var got []string
	for _, o := range f.ordersFor("2026-11-17") {
		got = append(got, o.Symbol+" "+string(o.State))
	}
	if strings.Join(got, "|") != "KO approved|MSFT blocked" {
		t.Fatalf("orders %q, want KO placed and MSFT refused", got)
	}
	wantIn(t, f.page(f.next), "MSFT is not on test-hold&#39;s own list or the watchlist, and is not held.")
}
