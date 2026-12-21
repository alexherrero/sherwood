package web

import (
	"context"
	"database/sql"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alexherrero/sherwood/internal/config"
	"github.com/alexherrero/sherwood/internal/holdings"
	"github.com/alexherrero/sherwood/internal/money"
	"github.com/alexherrero/sherwood/internal/orders"
	"github.com/alexherrero/sherwood/internal/signals"
)

// Every symbol, price and amount here is made up, and nothing here is
// financial advice.

// holdStrategy is the example strategy file with a buy-and-hold strategy
// buying 100.00 of each of two stocks.
func holdStrategy(t *testing.T) *config.Strategy {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "strategy.example.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	b = append(b, `
  - name: test-hold
    capital: "500.00"
    stocks: [AAPL, KO]
    limits:
      max_holdings: 5
    rules:
      - type: buy_and_hold
        settings: {rebuy_after_days: 60}
      - type: size_fixed_amount
        settings: {amount: "100.00"}
`...)
	s, err := config.ParseStrategy(b)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// holdFixture is a fixture over holdStrategy with test-hold given 500.00 of
// the 1000.00 imported on Monday 16 November.
func holdFixture(t *testing.T) *fixture {
	t.Helper()
	f := newFixtureWith(t, config.ModePaper, func(_ *fixture, c *Config) { c.Strategy = holdStrategy(t) })
	f.recordHoldings("2026-11-16T14:00:00Z", "1000.00")
	ctx := context.Background()
	if err := orders.Update(ctx, f.store, func(tx *sql.Tx) error {
		bk, err := holdings.ReadBook(ctx, tx)
		if err != nil {
			return err
		}
		if err := bk.MoveCash(holdings.Unassigned, "test-hold", money.MustParseMoney("500.00")); err != nil {
			return err
		}
		return bk.WriteMoves(ctx, tx)
	}); err != nil {
		t.Fatal(err)
	}
	return f
}

// runRules records Monday's closes and runs the rules on them, as the
// after-close run does.
func (f *fixture) runRules() {
	f.t.Helper()
	f.recordPrices("2026-11-16",
		priceCheck{symbol: "AAPL", outcome: "agreed", close: "10.00"},
		priceCheck{symbol: "KO", outcome: "agreed", close: "20.00"})
	ctx := context.Background()
	books, err := holdings.CurrentBooks(ctx, f.store.Reader())
	if err != nil {
		f.t.Fatal(err)
	}
	runner := &signals.Runner{Store: f.store, Clock: f.clock, Log: f.srv.logger}
	if _, err := runner.RunBooks(ctx, date(f.t, "2026-11-16"), f.srv.strategy, books); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) allOrders() []orders.Order {
	f.t.Helper()
	list, err := orders.ForDate(context.Background(), f.store.Reader(), date(f.t, "2026-11-17"))
	if err != nil {
		f.t.Fatal(err)
	}
	return list
}

func (f *fixture) proposeNow(addr string) *http.Response {
	f.t.Helper()
	c, token := f.session()
	w := f.postSwitch(proposePath, token, c, fromAddr(addr))
	return w.Result()
}

// TestProposeNowProposesTheLatestSignalsBuys checks Propose now turns the
// latest recorded signals into buys waiting for approval for the next
// session, says so once, and finds them the second time.
func TestProposeNowProposesTheLatestSignalsBuys(t *testing.T) {
	f := holdFixture(t)
	f.setNow(t, "2026-11-16 20:00")
	f.runRules()
	wantIn(t, f.page(approvalsPath), "Propose now", "the signals recorded for Mon 16 Nov into orders for Tue 17 Nov")

	if r := f.proposeNow(phoneAddr); r.StatusCode != http.StatusSeeOther || r.Header.Get("Location") != approvalsPath+"?result=proposed" {
		t.Fatalf("status %d, Location %q", r.StatusCode, r.Header.Get("Location"))
	}
	list := f.allOrders()
	if len(list) != 2 {
		t.Fatalf("orders %+v, want AAPL and KO", list)
	}
	for _, o := range list {
		if o.State != orders.AwaitingApproval || o.Kind != signals.KindBuy || o.Strategy != "test-hold" {
			t.Errorf("order %+v, want a test-hold buy waiting for approval", o)
		}
	}
	body := f.page(approvalsPath + "?result=proposed")
	wantIn(t, body, "Proposed 2 orders for the session of Tue 17 Nov.", "2 waiting for your approval",
		"Approve them below before 9:35 am ET on Tue 17 Nov.")
	// The outcome is shown once.
	if b := f.page(approvalsPath + "?result=proposed"); strings.Contains(b, "Proposed 2 orders") {
		t.Error("the outcome was shown twice")
	}

	f.proposeNow(phoneAddr)
	if n := len(f.allOrders()); n != 2 {
		t.Errorf("%d orders after a second press, want 2", n)
	}
	wantIn(t, f.page(approvalsPath+"?result=proposed"), "Those orders were already proposed.", "2 already proposed earlier")
}

// TestProposeNowProposesNothingForASessionThatHasOpened checks the guard
// for an opened session still holds.
func TestProposeNowProposesNothingForASessionThatHasOpened(t *testing.T) {
	f := holdFixture(t)
	f.setNow(t, "2026-11-16 20:00")
	f.runRules()
	f.setNow(t, "2026-11-17 09:31")
	f.proposeNow(phoneAddr)
	if n := len(f.allOrders()); n != 0 {
		t.Errorf("%d orders, want none", n)
	}
	wantIn(t, f.page(approvalsPath+"?result=proposed"), "No orders were made.", "has already opened")
}

func TestProposeNowWithNoSignals(t *testing.T) {
	f := holdFixture(t)
	if strings.Contains(f.page(approvalsPath), "Propose now") {
		t.Error("the card shows with no signals recorded")
	}
	f.proposeNow(phoneAddr)
	wantIn(t, f.page(approvalsPath+"?result=proposed"), "Nothing to propose.")
}

func TestProposeNowNeedsAnApprovalDevice(t *testing.T) {
	f := holdFixture(t)
	f.setNow(t, "2026-11-16 20:00")
	f.runRules()
	if r := f.proposeNow(laptopAddr); r.StatusCode != http.StatusForbidden {
		t.Errorf("status %d from a device that is not an approval device, want 403", r.StatusCode)
	}
	if n := len(f.allOrders()); n != 0 {
		t.Errorf("%d orders, want none", n)
	}
}
