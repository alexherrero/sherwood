package research

import (
	"strings"
	"testing"

	"github.com/shopspring/decimal"

	"github.com/alexherrero/sherwood/internal/money"
	"github.com/alexherrero/sherwood/internal/rules"
)

func d(s string) decimal.Decimal { return decimal.RequireFromString(s) }

// TestAnOldFigureFailsBesideARecentOne checks a figure the company stopped
// tagging long ago fails its filter although a recent figure, here equity,
// makes the figures as a whole look current.
func TestAnOldFigureFailsBesideARecentOne(t *testing.T) {
	facts := []Fact{
		{Concept: "us-gaap:EarningsPerShareDiluted", Unit: "USD/shares", Start: ymd("2019-01-01"), End: ymd("2019-12-31"), Value: d("10"), Form: "10-K", Filed: ymd("2020-02-15")},
		{Concept: "us-gaap:StockholdersEquity", Unit: "USD", End: ymd("2025-09-30"), Value: d("1000"), Form: "10-Q", Filed: ymd("2025-11-01")},
	}
	f := Compute(facts, nil, ymd("2025-12-01"))
	in := rules.Input{Symbol: "AAAA", Bars: []rules.Bar{{Date: ymd("2025-12-01"), Close: mustPrice("100.00")}},
		Research: &rules.Research{Fundamentals: f}}
	ok, why := rules.MaxPE{Max: d("15")}.Pass(in)
	if ok || !strings.Contains(why, "earnings per share is for a period ending 2019-12-31") {
		t.Errorf("max_pe on a six-year-old EPS: %v %q", ok, why)
	}
}

// TestSharesOutstandingIsOnTheBarsBasis checks a split after the latest
// cover date moves the share count to the bars' basis, like EPS.
func TestSharesOutstandingIsOnTheBarsBasis(t *testing.T) {
	facts := []Fact{
		{Concept: "us-gaap:EarningsPerShareDiluted", Unit: "USD/shares", Start: ymd("2023-01-01"), End: ymd("2023-12-31"), Value: d("10"), Form: "10-K", Filed: ymd("2024-02-15")},
		{Concept: "dei:EntityCommonStockSharesOutstanding", Unit: "shares", End: ymd("2024-02-10"), Value: d("1000"), Form: "10-K", Filed: ymd("2024-02-15")},
	}
	splits := []Split{{ExDate: ymd("2024-06-10"), Factor: d("10")}}
	f := Compute(facts, splits, ymd("2024-07-01"))
	if f.EPS.String() != "1" {
		t.Fatalf("EPS=%s", f.EPS)
	}
	if f.SharesOutstanding.String() != "10000" {
		t.Errorf("shares outstanding = %s, on the pre-split basis while EPS and bars are post-split (want 10000)", f.SharesOutstanding)
	}
}

// TestEveryClassOfSharesIsCounted checks a company that gives one cover
// count per class of stock, in one filing, counts them all.
func TestEveryClassOfSharesIsCounted(t *testing.T) {
	body := []byte(`{"facts":{"dei":{"EntityCommonStockSharesOutstanding":{"units":{"shares":[
	 {"end":"2025-04-20","val":5800000000,"form":"10-Q","filed":"2025-04-25"},
	 {"end":"2025-04-20","val":860000000,"form":"10-Q","filed":"2025-04-25"},
	 {"end":"2025-04-20","val":5500000000,"form":"10-Q","filed":"2025-04-25"}]}}}}}`)
	facts, err := ParseCompanyFacts(body)
	if err != nil {
		t.Fatal(err)
	}
	f := Compute(facts, nil, ymd("2025-05-01"))
	if f.SharesOutstanding.String() != "12160000000" {
		t.Errorf("shares outstanding = %s, want all classes 12160000000 (kept %d of 3 facts)", f.SharesOutstanding, len(facts))
	}
}

func mustPrice(s string) money.Price {
	p, err := money.ParsePrice(s)
	if err != nil {
		panic(err)
	}
	return p
}
