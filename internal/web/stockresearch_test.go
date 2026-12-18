package web

import (
	"testing"

	"github.com/shopspring/decimal"

	"github.com/alexherrero/sherwood/internal/config"
	"github.com/alexherrero/sherwood/internal/feed"
)

// Every company, figure and dividend below is made up.

// withResearch stores a dividend record for sym (25 cents a quarter for
// two years, with a 2-for-1 split in 2025) and SEC figures for its last
// fiscal year.
func withResearch(t *testing.T, f *fixture, sym string) {
	t.Helper()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := f.store.Writer().Exec(q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	at := "2026-11-16T14:00:00.000000000Z"
	for _, d := range []string{"2024-12-01", "2025-03-01"} {
		exec(`INSERT INTO dividends (symbol, ex_date, amount, source, fetched_at) VALUES (?, ?, '0.50', 'primary', ?)`, sym, d, at)
	}
	for _, d := range []string{"2025-09-01", "2025-12-01", "2026-03-01", "2026-06-01", "2026-09-01"} {
		exec(`INSERT INTO dividends (symbol, ex_date, amount, source, fetched_at) VALUES (?, ?, '0.25', 'primary', ?)`, sym, d, at)
	}
	exec(`INSERT INTO splits (symbol, ex_date, factor, source, fetched_at) VALUES (?, '2025-06-02', '2', 'primary', ?)`, sym, at)
	exec(`INSERT INTO research_status (symbol, kind, outcome, detail, checked_at, stored_at, reach_from)
	      VALUES (?, 'dividends', 'stored', '', ?, ?, '2001-11-16')`, sym, at, at)
	exec(`INSERT INTO sec_companies (symbol, cik, name) VALUES (?, 1111111, 'Example Widgets Inc')`, sym)
	for _, x := range []struct{ concept, unit, start, end, value string }{
		{"us-gaap:Revenues", "USD", "2025-01-01", "2025-12-31", "2500000000"},
		{"us-gaap:NetIncomeLoss", "USD", "2025-01-01", "2025-12-31", "250000000"},
		{"us-gaap:GrossProfit", "USD", "2025-01-01", "2025-12-31", "1000000000"},
		{"us-gaap:OperatingIncomeLoss", "USD", "2025-01-01", "2025-12-31", "340000000"},
		{"dei:EntityCommonStockSharesOutstanding", "shares", "", "2026-01-31", "119000000"},
		{"us-gaap:EarningsPerShareDiluted", "USD/shares", "2025-01-01", "2025-12-31", "2.10"},
		{"us-gaap:NetCashProvidedByUsedInOperatingActivities", "USD", "2025-01-01", "2025-12-31", "400000000"},
		{"us-gaap:PaymentsToAcquirePropertyPlantAndEquipment", "USD", "2025-01-01", "2025-12-31", "100000000"},
		{"us-gaap:StockholdersEquity", "USD", "", "2025-12-31", "1250000000"},
		{"us-gaap:LongTermDebt", "USD", "", "2025-12-31", "500000000"},
	} {
		exec(`INSERT INTO sec_facts (symbol, concept, unit, period_start, period_end, value, form, filed)
		      VALUES (?, ?, ?, ?, ?, ?, '10-K', '2026-02-15')`, sym, x.concept, x.unit, x.start, x.end, x.value)
	}
	exec(`INSERT INTO research_status (symbol, kind, outcome, detail, checked_at, stored_at, reach_from)
	      VALUES (?, 'sec', 'stored', '', ?, ?, NULL)`, sym, at, at)
}

func TestStockDetailShowsDividendsAndFundamentals(t *testing.T) {
	f := stockFixture(t)
	withResearch(t, f, "AAAA")
	body := f.page("/stock/AAAA")
	wantIn(t, body,
		`<h2 class="card-title" id="dividends">Dividends</h2>`,
		// Four quarters of 25 cents on a $21.00 close.
		"<dt>Yield</dt><dd>4.76%</dd>", "<dt>Past year</dt><dd>$1.00 a share</dd>",
		"Ex-date Tue 1 Sep 2026", "The record reaches back to Fri 16 Nov 2001.",
		`<h2 class="card-title" id="fundamentals">Fundamentals</h2>`, "Twelve months to Wed 31 Dec 2025",
		"<dt>Revenue</dt><dd>$2.50B</dd>", "<dt>Net margin</dt><dd>10%</dd>", "<dt>Gross margin</dt><dd>40%</dd>", "<dt>Operating margin</dt><dd>13.6%</dd>",
		"<dt>Free cash flow</dt><dd>$300.00M</dd>", "<dt>Return on equity</dt><dd>20%</dd>",
		"<dt>Debt to equity</dt><dd>0.4</dd>", "<dt>Price to earnings</dt><dd>10</dd>",
		"<dt>Payout ratio</dt><dd>48%</dd>",
		"From Example Widgets Inc's SEC filings, the latest filed Sun 15 Feb 2026.")
}

func TestStockDetailSaysWhyResearchIsMissing(t *testing.T) {
	f := stockFixture(t)
	body := f.page("/stock/BBBB")
	wantIn(t, body, "No dividends on record.", "Its SEC figures have not been fetched.")
	wantNotIn(t, body, "<dt>Yield</dt>")
}

func TestStockDetailOpensForAStockOnlyAStrategyLists(t *testing.T) {
	f := newFixtureWith(t, config.ModePaper, func(_ *fixture, cfg *Config) {
		cfg.Strategy = &config.Strategy{Strategies: []config.StrategyDef{{Name: "example-income", Stocks: []string{"DDDD"}}}}
	})
	wantIn(t, f.page("/stock/DDDD"), "<h1>DDDD</h1>", "Not held. DDDD is on a strategy's list")
}

func TestBigDollarsAndPerShare(t *testing.T) {
	for in, want := range map[string]string{
		"2500000000": "$2.50B", "-40000000": "−$40.00M", "1500": "$1.50K", "999": "$999",
	} {
		if got := bigDollars(decimal.RequireFromString(in)); got != want {
			t.Errorf("bigDollars(%s) = %s, want %s", in, got, want)
		}
	}
	for in, want := range map[string]string{"0.2475": "$0.2475", "2.1": "$2.10", "-0.5": "−$0.5000"} {
		if got := perShare(decimal.RequireFromString(in)); got != want {
			t.Errorf("perShare(%s) = %s, want %s", in, got, want)
		}
	}
}

// TestTheExportCarriesAStockOnlyAStrategyLists checks a stock a strategy
// lists, neither held nor watched, reaches the research job with its
// figures.
func TestTheExportCarriesAStockOnlyAStrategyLists(t *testing.T) {
	f := newFixtureWith(t, config.ModePaper, func(_ *fixture, cfg *Config) {
		cfg.Strategy = &config.Strategy{Strategies: []config.StrategyDef{{Name: "example-income", Stocks: []string{"DDDD"}}}}
	})
	f.recordPrices("2026-11-13", priceCheck{symbol: "DDDD", outcome: "agreed", close: "21.00"})
	withResearch(t, f, "DDDD")
	e, err := feed.DecodeExport(f.export().Body.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	if len(e.Symbols) != 1 {
		t.Fatalf("symbols = %+v", e.Symbols)
	}
	s := e.Symbols[0]
	if s.Symbol != "DDDD" || s.Held || s.Watched || s.Research == nil || s.Research.Fundamentals == nil ||
		s.Research.Fundamentals.Revenue != "2500000000" || len(s.Research.Dividends) != 7 || s.Research.Dividends[6].Amount != "0.25" {
		t.Errorf("DDDD = %+v, research %+v", s, s.Research)
	}
}
