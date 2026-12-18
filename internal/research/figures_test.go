package research

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/shopspring/decimal"
)

// Every company, ticker and figure in these tests is made up.

func fixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name)) //nolint:gosec // a fixed test file
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func ymd(s string) time.Time {
	t, err := time.ParseInLocation(time.DateOnly, s, time.UTC)
	if err != nil {
		panic(err)
	}
	return t
}

func fixtureFacts(t *testing.T) []Fact {
	t.Helper()
	facts, err := ParseCompanyFacts(fixture(t, "companyfacts.json"))
	if err != nil {
		t.Fatal(err)
	}
	return facts
}

func text(d *decimal.Decimal) string {
	if d == nil {
		return "none"
	}
	return d.String()
}

func TestParseCompanyFactsKeepsWhatSherwoodReads(t *testing.T) {
	facts := fixtureFacts(t)
	var revenue, goodwill, eightK int
	for _, f := range facts {
		switch {
		case f.Concept == "us-gaap:Goodwill":
			goodwill++
		case f.Form == "8-K":
			eightK++
		case f.Concept == "us-gaap:Revenues":
			revenue++
		}
	}
	if goodwill != 0 || eightK != 0 {
		t.Errorf("kept %d goodwill facts and %d 8-K facts", goodwill, eightK)
	}
	// Seven revenue rows: the 8-K is dropped, and two repeats of an
	// unchanged value are kept once each under the first filing.
	if revenue != 4 {
		t.Errorf("revenue facts = %d, want 4", revenue)
	}
	var restated int
	for _, f := range facts {
		if f.Concept == "us-gaap:NetIncomeLoss" && f.End.Equal(ymd("2024-12-31")) {
			restated++
		}
	}
	if restated != 2 {
		t.Errorf("a restated value should be kept beside the first: %d rows", restated)
	}
}

func TestParseCompanyFactsRefusesBadShapes(t *testing.T) {
	for _, body := range []string{
		`[]`,
		`{"facts":null}`,
		`{"facts":{"us-gaap":{"Revenues":{"units":{"USD":[{"start":"x","end":"2024-12-31","val":1,"form":"10-K","filed":"2025-01-01"}]}}}}}`,
		`{"facts":{"us-gaap":{"Revenues":{"units":{"USD":[{"end":"2024-12-31","val":"NaN","form":"10-K","filed":"2025-01-01"}]}}}}}`,
	} {
		if _, err := ParseCompanyFacts([]byte(body)); err == nil {
			t.Errorf("%s was accepted", body)
		}
	}
}

func TestParseTickers(t *testing.T) {
	c, err := ParseTickers(fixture(t, "company_tickers.json"))
	if err != nil {
		t.Fatal(err)
	}
	if c["WIDG"].CIK != 1111111 || c["WIDG"].Name != "Example Widgets Inc" {
		t.Errorf("WIDG = %+v (the first listing wins)", c["WIDG"])
	}
	if c["GADG.B"].CIK != 2222222 {
		t.Errorf("a share class is written with a dot: %+v", c)
	}
}

func TestComputeTrailingTwelveMonths(t *testing.T) {
	f := Compute(fixtureFacts(t), nil, ymd("2025-06-01"))
	if f == nil {
		t.Fatal("no figures")
	}
	// Revenue: 1200 for 2024, plus 330 for 2025's first quarter, less 280
	// for 2024's.
	got := map[string]string{
		"revenue": text(f.Revenue), "net income": text(f.NetIncome), "eps": text(f.EPS),
		"ocf": text(f.OperatingCashFlow), "capex": text(f.CapitalSpending), "fcf": text(f.FreeCashFlow),
		"equity": text(f.Equity), "debt": text(f.LongTermDebt), "shares": text(f.SharesOutstanding),
		"gross": text(f.GrossProfit), "period end": f.PeriodEnd.Format(time.DateOnly), "filed": f.Filed.Format(time.DateOnly),
	}
	want := map[string]string{
		// Net income uses the restated 140 for 2024: 140 + 40 - 30.
		"revenue": "1250", "net income": "150", "eps": "3.2",
		"ocf": "260", "capex": "300", "fcf": "-40",
		"equity": "1100", "debt": "550", "shares": "1000000",
		"gross": "none", "period end": "2025-03-31", "filed": "2025-05-01",
	}
	for k, w := range want {
		if got[k] != w {
			t.Errorf("%s = %s, want %s", k, got[k], w)
		}
	}
	if len(f.Years) != 2 || f.Years[0].End != ymd("2023-12-31") || text(f.Years[1].FreeCashFlow) != "-40" ||
		text(f.Years[0].FreeCashFlow) != "150" || text(f.Years[1].NetIncome) != "140" {
		t.Errorf("years = %+v", f.Years)
	}
}

// TestComputeIsPointInTime checks figures use only what was filed by the
// date: before the restatement the first value stands, and before the
// quarter's report the twelve months are the fiscal year's.
func TestComputeIsPointInTime(t *testing.T) {
	facts := fixtureFacts(t)
	f := Compute(facts, nil, ymd("2025-03-15"))
	if text(f.NetIncome) != "150" || f.PeriodEnd != ymd("2024-12-31") || text(f.Equity) != "1000" || f.LongTermDebt != nil {
		t.Errorf("as of 2025-03-15: net income %s, end %s, equity %s, debt %s",
			text(f.NetIncome), f.PeriodEnd, text(f.Equity), text(f.LongTermDebt))
	}
	f = Compute(facts, nil, ymd("2025-04-02"))
	if text(f.NetIncome) != "140" {
		t.Errorf("after the restatement: net income %s", text(f.NetIncome))
	}
	if Compute(facts, nil, ymd("2024-01-01")) != nil {
		t.Error("figures before the first filing")
	}
}

// TestComputePutsEarningsOnTheLatestShareBasis checks a split after the
// filing halves the earnings per share, as the bars are halved.
func TestComputePutsEarningsOnTheLatestShareBasis(t *testing.T) {
	split := []Split{{ExDate: ymd("2025-08-01"), Factor: decimal.NewFromInt(2)}}
	f := Compute(fixtureFacts(t), split, ymd("2025-06-01"))
	if text(f.EPS) != "1.6" {
		t.Errorf("eps = %s, want 1.6", text(f.EPS))
	}
}

func TestDataView(t *testing.T) {
	d := &Data{
		Symbol: "WIDG",
		Dividends: []Dividend{
			{ExDate: ymd("2025-02-10"), Amount: decimal.RequireFromString("0.50")},
			{ExDate: ymd("2025-08-10"), Amount: decimal.RequireFromString("0.30")},
		},
		Splits:        []Split{{ExDate: ymd("2025-06-01"), Factor: decimal.NewFromInt(2)}},
		DividendsFrom: ymd("2005-01-01"),
		Facts:         fixtureFacts(t),
	}
	r := d.View(ymd("2025-07-01"))
	if len(r.Dividends) != 1 || r.Dividends[0].Amount.String() != "0.25" {
		t.Errorf("dividends = %+v (split-adjusted, none after the date)", r.Dividends)
	}
	if r.Fundamentals == nil || text(r.Fundamentals.EPS) != "1.6" || r.DividendsFrom != ymd("2005-01-01") {
		t.Errorf("view = %+v", r)
	}
	// The cached figures follow a new filing.
	if d.View(ymd("2025-03-01")).Fundamentals.PeriodEnd != ymd("2024-12-31") {
		t.Error("the figures did not go back to the earlier filings")
	}
}

func TestNoFundamentalsSaysWhy(t *testing.T) {
	cases := []struct {
		d    Data
		want string
	}{
		{Data{}, "its SEC figures have not been fetched"},
		{Data{SEC: Status{Outcome: NotCovered, Detail: "the SEC lists no company under EXFD"}}, "no SEC figures: the SEC lists no company"},
		{Data{SEC: Status{Outcome: Failed, Detail: "timed out"}}, "fetching its SEC figures failed: timed out"},
	}
	for _, c := range cases {
		r := c.d.View(ymd("2025-06-01"))
		if r.Fundamentals != nil || !strings.HasPrefix(r.NoFundamentals, c.want) {
			t.Errorf("got %q, want %q", r.NoFundamentals, c.want)
		}
	}
}
