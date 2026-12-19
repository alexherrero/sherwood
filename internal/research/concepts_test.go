package research

import (
	"testing"

	"github.com/shopspring/decimal"
)

// Every company and figure here is made up.

func dec(s string) decimal.Decimal { return decimal.RequireFromString(s) }

// TestComputeReadsTheOtherNamesCompaniesFileUnder checks the figures come
// out for a company that files each one under its less common name: net
// income left for common shareholders, one earnings per share for basic
// and diluted, operating cash flow for its
// continuing operations, capital spending as other productive assets, and
// long-term debt filed together with finance leases.
func TestComputeReadsTheOtherNamesCompaniesFileUnder(t *testing.T) {
	year := func(concept, unit, start, end, val, filed string) Fact {
		return Fact{Concept: concept, Unit: unit, Start: ymd(start), End: ymd(end), Value: dec(val), Form: "10-K", Filed: ymd(filed)}
	}
	instant := func(concept, end, val, filed string) Fact {
		return Fact{Concept: concept, Unit: "USD", End: ymd(end), Value: dec(val), Form: "10-K", Filed: ymd(filed)}
	}
	facts := []Fact{
		year("us-gaap:EarningsPerShareBasicAndDiluted", "USD/shares", "2024-01-01", "2024-12-31", "4.50", "2025-02-20"),
		year("us-gaap:NetIncomeLossAvailableToCommonStockholdersBasic", "USD", "2024-01-01", "2024-12-31", "450", "2025-02-20"),
		year("us-gaap:NetCashProvidedByUsedInOperatingActivitiesContinuingOperations", "USD", "2023-01-01", "2023-12-31", "700", "2024-02-20"),
		year("us-gaap:NetCashProvidedByUsedInOperatingActivities", "USD", "2024-01-01", "2024-12-31", "800", "2025-02-20"),
		year("us-gaap:PaymentsToAcquireOtherProductiveAssets", "USD", "2023-01-01", "2023-12-31", "600", "2024-02-20"),
		year("us-gaap:PaymentsToAcquireOtherProductiveAssets", "USD", "2024-01-01", "2024-12-31", "650", "2025-02-20"),
		instant("us-gaap:StockholdersEquity", "2024-12-31", "2000", "2025-02-20"),
		instant("us-gaap:LongTermDebtAndCapitalLeaseObligations", "2024-12-31", "900", "2025-02-20"),
		instant("us-gaap:LongTermDebtAndCapitalLeaseObligationsCurrent", "2024-12-31", "100", "2025-02-20"),
	}
	f := Compute(facts, nil, ymd("2025-03-01"))
	if f == nil {
		t.Fatal("no figures")
	}
	for k, c := range map[string][2]string{
		"eps": {text(f.EPS), "4.5"}, "capex": {text(f.CapitalSpending), "650"}, "fcf": {text(f.FreeCashFlow), "150"},
		"debt": {text(f.LongTermDebt), "1000"}, "net income": {text(f.NetIncome), "450"},
	} {
		if c[0] != c[1] {
			t.Errorf("%s = %s, want %s", k, c[0], c[1])
		}
	}
	if len(f.Years) != 2 || text(f.Years[0].OperatingCashFlow) != "700" || text(f.Years[0].FreeCashFlow) != "100" {
		t.Errorf("years = %+v, want 2023 with operating cash 700 and free cash 100", f.Years)
	}
}

// TestComputePrefersTheUsualNames checks a company that files net income,
// capital spending and debt under both names is read from the usual one, so the
// added names never change a figure that read before.
func TestComputePrefersTheUsualNames(t *testing.T) {
	facts := []Fact{
		{Concept: "us-gaap:PaymentsToAcquirePropertyPlantAndEquipment", Unit: "USD", Start: ymd("2024-01-01"), End: ymd("2024-12-31"), Value: dec("500"), Form: "10-K", Filed: ymd("2025-02-20")},
		{Concept: "us-gaap:PaymentsToAcquireOtherProductiveAssets", Unit: "USD", Start: ymd("2024-01-01"), End: ymd("2024-12-31"), Value: dec("20"), Form: "10-K", Filed: ymd("2025-02-20")},
		{Concept: "us-gaap:NetCashProvidedByUsedInOperatingActivities", Unit: "USD", Start: ymd("2024-01-01"), End: ymd("2024-12-31"), Value: dec("800"), Form: "10-K", Filed: ymd("2025-02-20")},
		{Concept: "us-gaap:StockholdersEquity", Unit: "USD", End: ymd("2024-12-31"), Value: dec("2000"), Form: "10-K", Filed: ymd("2025-02-20")},
		{Concept: "us-gaap:LongTermDebtNoncurrent", Unit: "USD", End: ymd("2024-12-31"), Value: dec("700"), Form: "10-K", Filed: ymd("2025-02-20")},
		{Concept: "us-gaap:LongTermDebtAndCapitalLeaseObligations", Unit: "USD", End: ymd("2024-12-31"), Value: dec("750"), Form: "10-K", Filed: ymd("2025-02-20")},
		{Concept: "us-gaap:NetIncomeLoss", Unit: "USD", Start: ymd("2024-01-01"), End: ymd("2024-12-31"), Value: dec("300"), Form: "10-K", Filed: ymd("2025-02-20")},
		{Concept: "us-gaap:NetIncomeLossAvailableToCommonStockholdersBasic", Unit: "USD", Start: ymd("2024-01-01"), End: ymd("2024-12-31"), Value: dec("290"), Form: "10-K", Filed: ymd("2025-02-20")},
	}
	f := Compute(facts, nil, ymd("2025-03-01"))
	if text(f.CapitalSpending) != "500" || text(f.LongTermDebt) != "700" || text(f.NetIncome) != "300" {
		t.Errorf("capex %s, debt %s, net income %s; want 500, 700 and 300, from the usual names",
			text(f.CapitalSpending), text(f.LongTermDebt), text(f.NetIncome))
	}
}

// TestComputeTakesDebtFromTheLatestReportThatGivesIt checks a company that
// gives its debt only in the annual report still has a debt figure after a
// quarter's report, with that report's date and equity beside it.
func TestComputeTakesDebtFromTheLatestReportThatGivesIt(t *testing.T) {
	instant := func(concept, end, val, filed, form string) Fact {
		return Fact{Concept: concept, Unit: "USD", End: ymd(end), Value: dec(val), Form: form, Filed: ymd(filed)}
	}
	facts := []Fact{
		instant("us-gaap:StockholdersEquity", "2024-12-31", "2000", "2025-02-20", "10-K"),
		instant("us-gaap:LongTermDebtAndCapitalLeaseObligations", "2024-12-31", "900", "2025-02-20", "10-K"),
		instant("us-gaap:LongTermDebtCurrent", "2024-12-31", "100", "2025-02-20", "10-K"),
		instant("us-gaap:StockholdersEquity", "2025-03-31", "2100", "2025-05-01", "10-Q"),
	}
	f := Compute(facts, nil, ymd("2025-06-01"))
	if text(f.LongTermDebt) != "1000" || f.Ends.LongTermDebt != ymd("2024-12-31") || text(f.EquityAtDebt) != "2000" || text(f.Equity) != "2100" {
		t.Errorf("debt %s at %s against equity %s, latest equity %s; want 1000 at 2024-12-31 against 2000, latest 2100",
			text(f.LongTermDebt), f.Ends.LongTermDebt.Format("2006-01-02"), text(f.EquityAtDebt), text(f.Equity))
	}
}

// TestParseCompanyFactsKeepsTheOtherNames checks the SEC response's facts
// under the added names are kept, not dropped as unread.
func TestParseCompanyFactsKeepsTheOtherNames(t *testing.T) {
	body := []byte(`{"facts":{"us-gaap":{
	 "EarningsPerShareBasicAndDiluted":{"units":{"USD/shares":[{"start":"2024-01-01","end":"2024-12-31","val":4.5,"form":"10-K","filed":"2025-02-20"}]}},
	 "NetCashProvidedByUsedInOperatingActivitiesContinuingOperations":{"units":{"USD":[{"start":"2024-01-01","end":"2024-12-31","val":700,"form":"10-K","filed":"2025-02-20"}]}},
	 "PaymentsToAcquireOtherProductiveAssets":{"units":{"USD":[{"start":"2024-01-01","end":"2024-12-31","val":650,"form":"10-K","filed":"2025-02-20"}]}},
	 "LongTermDebtAndCapitalLeaseObligations":{"units":{"USD":[{"end":"2024-12-31","val":900,"form":"10-K","filed":"2025-02-20"}]}},
	 "LongTermDebtAndCapitalLeaseObligationsCurrent":{"units":{"USD":[{"end":"2024-12-31","val":100,"form":"10-K","filed":"2025-02-20"}]}},
	 "NetIncomeLossAvailableToCommonStockholdersBasic":{"units":{"USD":[{"start":"2024-01-01","end":"2024-12-31","val":450,"form":"10-K","filed":"2025-02-20"}]}}}}}`)
	facts, err := ParseCompanyFacts(body)
	if err != nil {
		t.Fatal(err)
	}
	if len(facts) != 6 {
		t.Errorf("kept %d facts, want all 6", len(facts))
	}
}
