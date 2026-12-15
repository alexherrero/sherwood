package backtest

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/shopspring/decimal"

	"github.com/alexherrero/sherwood/internal/clock"
	"github.com/alexherrero/sherwood/internal/money"
	"github.com/alexherrero/sherwood/internal/prices"
)

// Every price and amount here is made up.

// A coin is replayed on its daily closes at 00:00 UTC, every day of the
// week, in fractional quantities, and each fill pays the fee table's rate
// at the tier of the strategy's own trailing 30-day volume: the third fill
// comes after more than $10,000 has traded, so it pays the $10K-50K tier's
// 0.75% where the first two paid 0.95%.
func TestACoinsDailyReplayChargesFeesByTier(t *testing.T) {
	s := strategyFile(t, 5, `  - name: test-coin
    capital: "20000.00"
    stocks: [CRYPTO:BTC]
    runs: ["09:25"]
    days: every_day
    rules:
      - type: breakout
        settings:
          days: 2
          exit_days: 2
      - type: size_fixed_amount
        settings:
          amount: "6000.00"
`)
	flat := [4]string{"50000.00", "50000.00", "50000.00", "50000.00"}
	btc := bars(t, "CRYPTO:BTC", flat, flat, flat, flat, flat, flat, flat, flat, flat,
		[4]string{"50000.00", "52000.00", "50000.00", "52000.00"}, // a breakout
		[4]string{"52100.00", "52200.00", "52000.00", "52100.00"}, // the buy fills at the open
		[4]string{"52000.00", "52000.00", "49000.00", "49000.00"}, // an exit
		[4]string{"49500.00", "49600.00", "49000.00", "49000.00"}, // a Saturday: the sell fills at the open
		[4]string{"49000.00", "49000.00", "49000.00", "49000.00"},
		[4]string{"49000.00", "49000.00", "49000.00", "49000.00"},
		[4]string{"49000.00", "52000.00", "49000.00", "52000.00"}, // another breakout
		[4]string{"52100.00", "52200.00", "52000.00", "52100.00"}, // the buy fills
		[4]string{"52100.00", "52100.00", "52100.00", "52100.00"},
	)
	if wd := btc[12].Date.Weekday(); wd != time.Saturday {
		t.Fatalf("day 12 is a %s", wd)
	}
	rep, err := Run(Config{Strategy: s, Bars: map[string][]prices.Bar{"CRYPTO:BTC": btc}})
	if err != nil {
		t.Fatal(err)
	}
	r := rep.Results[0]
	if r.Days != 18 || len(r.Trades) != 3 {
		t.Fatalf("days %d, trades %+v", r.Days, r.Trades)
	}
	rates := []string{"0.0095", "0.0095", "0.0075"}
	tiers := []string{"tier $0-10K", "tier $0-10K", "tier $10K-50K"}
	var total money.Money
	for i, tr := range r.Trades {
		want := money.FromDecimal(tr.Value.Decimal().Mul(decimal.RequireFromString(rates[i])).Round(2))
		if !tr.Fee.Equal(want) || !strings.Contains(tr.Why, tiers[i]) {
			t.Errorf("trade %d: fee %s (%s), want %s at %s", i, tr.Fee, tr.Why, want, tiers[i])
		}
		total = total.Add(tr.Fee)
	}
	// 6000.00 at the 52520.00 limit, to BTC's eight places.
	if q := r.Trades[0].Quantity.String(); q != "0.11424219" {
		t.Errorf("bought %s BTC", q)
	}
	if !r.Fees.Equal(total) {
		t.Errorf("fees %s, trades' fees %s", r.Fees, total)
	}
	// Cash and the holding at the last close: the fees are paid out of it.
	held := money.MustParsePrice("52100.00").Mul(r.Trades[2].Quantity)
	cash := money.MustParseMoney("20000.00").Sub(r.Trades[0].Value).Sub(r.Trades[0].Fee).
		Add(r.Trades[1].Value).Sub(r.Trades[1].Fee).Sub(r.Trades[2].Value).Sub(r.Trades[2].Fee)
	if !r.Final.Equal(cash.Add(held)) {
		t.Errorf("final value %s, want %s", r.Final, cash.Add(held))
	}
	var out bytes.Buffer
	if err := rep.Write(&out, true); err != nil || !strings.Contains(out.String(), "Crypto fees:") {
		t.Errorf("report:\n%s", out.String())
	}
}

// intradayBTC is five-minute BTC bars from Sunday 2025-03-02 to Wednesday's
// close: 50000.00 in the regular session, 50500.00 outside it.
func intradayBTC(t *testing.T) []prices.IntradayBar {
	t.Helper()
	var out []prices.IntradayBar
	from := time.Date(2025, 3, 2, 0, 0, 0, 0, time.UTC)
	to := time.Date(2025, 3, 6, 0, 0, 0, 0, time.UTC)
	for at := from; at.Before(to); at = at.Add(5 * time.Minute) {
		et := at.In(clock.Eastern)
		tod := et.Hour()*60 + et.Minute()
		p := decimal.RequireFromString("50500.00")
		if tod >= 9*60+30 && tod < 16*60 {
			p = decimal.RequireFromString("50000.00")
		}
		out = append(out, prices.IntradayBar{Symbol: "CRYPTO:BTC", At: at, Open: p, High: p, Low: p, Close: p})
	}
	return out
}

// A coin held overnight, replayed on intraday bars at its run times: the
// 15:50 run decides the buy, it goes out at 15:55 and fills at the 16:00
// run's price; the next morning's 09:20 run decides the sell, which goes out
// at 09:25 and fills at the 09:30 run's price. Each fill pays its fee.
func TestAnOvernightHoldReplaysAtRunTimes(t *testing.T) {
	s := strategyFile(t, 5, `  - name: test-overnight
    capital: "5000.00"
    stocks: [CRYPTO:BTC]
    runs: ["09:20", "09:25", "09:30", "15:50", "15:55", "16:00"]
    rules:
      - type: overnight_hold
        settings:
          buy_at: "15:50"
          sell_at: "09:20"
      - type: size_fixed_amount
        settings:
          amount: "1000.00"
`)
	rep, err := Run(Config{Strategy: s, Intraday: map[string][]prices.IntradayBar{"CRYPTO:BTC": intradayBTC(t)},
		From: time.Date(2025, 3, 3, 0, 0, 0, 0, clock.Eastern)})
	if err != nil {
		t.Fatal(err)
	}
	r := rep.Results[0]
	if r.Days != 3 || r.Runs != 18 {
		t.Errorf("days %d, runs %d; want 3 trading days of 6 runs", r.Days, r.Runs)
	}
	want := []string{
		"2025-03-03 16:00 buy 50000.00",
		"2025-03-04 09:30 sell 50500.00",
		"2025-03-04 16:00 buy 50000.00",
		"2025-03-05 09:30 sell 50500.00",
		"2025-03-05 16:00 buy 50000.00",
	}
	var got []string
	for _, tr := range r.Trades {
		got = append(got, tr.Date.In(clock.Eastern).Format("2006-01-02 15:04")+" "+string(tr.Side)+" "+tr.Price.String())
		if !tr.Fee.IsPositive() {
			t.Errorf("a fill with no fee: %+v", tr)
		}
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("trades:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	// 1000.00 at the 15:50 limit of 50500.00, to eight places.
	if q := r.Trades[0].Quantity.String(); q != "0.01980198" {
		t.Errorf("bought %s BTC", q)
	}
	// Each night made 0.01980198 × 500.00 = 9.90 before fees of about
	// 2 × 9.50: a loss once the fees are paid.
	if p := r.Trades[1].Profit; !p.IsNegative() {
		t.Errorf("the first night's profit after fees is %s", p)
	}
	var out bytes.Buffer
	if err := rep.Write(&out, true); err != nil || !strings.Contains(out.String(), "Runs:             18") ||
		!strings.Contains(out.String(), "2025-03-04 09:30 sell") {
		t.Errorf("report:\n%s", out.String())
	}
}

// A bars folder may hold a coin's intraday bars, headed Time, beside daily
// bars; each is read in its own shape.
func TestLoadBarsDirReadsIntradayFiles(t *testing.T) {
	dir := t.TempDir()
	write := func(name, text string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("CRYPTO:BTC.csv", "Time,Open,High,Low,Close,Volume\n"+
		"2025-03-03T14:30:00Z,50000.123,50100.5,49900,50050.25,1.5\n"+
		"2025-03-03T15:00:00Z,50050.25,50060,50000,50010,0.25\n")
	write("AAA.csv", "Date,Open,High,Low,Close\n2025-03-03,10.00,11.00,9.00,10.50\n")
	daily, intraday, err := LoadBarsDir(dir, []string{"AAA", "CRYPTO:BTC"})
	if err != nil {
		t.Fatal(err)
	}
	if len(daily["AAA"]) != 1 || len(intraday["CRYPTO:BTC"]) != 2 {
		t.Fatalf("daily %v, intraday %v", daily, intraday)
	}
	if b := intraday["CRYPTO:BTC"][0]; b.Open.String() != "50000.123" || !b.At.Equal(time.Date(2025, 3, 3, 14, 30, 0, 0, time.UTC)) {
		t.Errorf("first bar %+v", b)
	}
	for name, text := range map[string]string{
		"a bad time":     "Time,Open,High,Low,Close\n2025-03-03 14:30,1,1,1,1\n",
		"out of order":   "Time,Open,High,Low,Close\n2025-03-03T15:00:00Z,1,1,1,1\n2025-03-03T14:30:00Z,1,1,1,1\n",
		"a high too low": "Time,Open,High,Low,Close\n2025-03-03T15:00:00Z,2,1,1,1\n",
	} {
		if _, err := ReadIntradayCSV("CRYPTO:BTC", strings.NewReader(text)); err == nil {
			t.Errorf("%s was read", name)
		}
	}
}
