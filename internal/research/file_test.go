package research

import (
	"bytes"
	"strings"
	"testing"

	"github.com/shopspring/decimal"
)

func TestResearchFileRoundTrips(t *testing.T) {
	d := &Data{Symbol: "WIDG", DividendsFrom: ymd("2001-06-01"),
		Dividends: []Dividend{{ExDate: ymd("2025-02-10"), Amount: decimal.RequireFromString("0.50")}},
		Splits:    []Split{{ExDate: ymd("2025-06-01"), Factor: decimal.NewFromInt(2)}},
		Company:   &Company{CIK: 1111111, Name: "Example Widgets Inc"},
		Facts:     fixtureFacts(t)}
	var buf bytes.Buffer
	if err := WriteFile(&buf, d); err != nil {
		t.Fatal(err)
	}
	got, err := ReadFile("WIDG", &buf)
	if err != nil {
		t.Fatal(err)
	}
	if got.DividendsFrom != d.DividendsFrom || len(got.Dividends) != 1 || len(got.Splits) != 1 ||
		len(got.Facts) != len(d.Facts) || got.Company.Name != "Example Widgets Inc" {
		t.Errorf("read back %+v", got)
	}
	if text(got.View(ymd("2025-07-01")).Fundamentals.EPS) != "1.6" {
		t.Error("the figures differ after the round trip")
	}

	var none bytes.Buffer
	if err := WriteFile(&none, &Data{Symbol: "EXFD", SEC: Status{Detail: "the SEC lists no company under EXFD"}}); err != nil {
		t.Fatal(err)
	}
	ex, err := ReadFile("EXFD", &none)
	if err != nil {
		t.Fatal(err)
	}
	if r := ex.View(ymd("2025-07-01")); !strings.Contains(r.NoFundamentals, "the SEC lists no company under EXFD") {
		t.Errorf("no-facts reason = %q", r.NoFundamentals)
	}
}

func TestReadFileRefusesBadFiles(t *testing.T) {
	ok := `{"version":1,"symbol":"WIDG","dividends_from":"","dividends":[],"splits":[],"company":null,"no_facts":"","facts":[]}`
	if _, err := ReadFile("WIDG", strings.NewReader(ok)); err != nil {
		t.Fatalf("a good file was refused: %v", err)
	}
	for name, body := range map[string]string{
		"other symbol":   strings.Replace(ok, `"WIDG"`, `"GADG"`, 1),
		"version":        strings.Replace(ok, `"version":1`, `"version":2`, 1),
		"unknown field":  strings.Replace(ok, `"splits":[]`, `"splits":[],"extra":1`, 1),
		"zero dividend":  strings.Replace(ok, `"dividends":[]`, `"dividends":[{"date":"2025-01-02","value":"0"}]`, 1),
		"bad date":       strings.Replace(ok, `"dividends":[]`, `"dividends":[{"date":"2025-13-02","value":"1"}]`, 1),
		"out of order":   strings.Replace(ok, `"dividends":[]`, `"dividends":[{"date":"2025-03-02","value":"1"},{"date":"2025-01-02","value":"1"}]`, 1),
		"unread concept": strings.Replace(ok, `"facts":[]`, `"facts":[{"concept":"us-gaap:Goodwill","unit":"USD","start":"","end":"2025-01-01","value":"1","form":"10-K","filed":"2025-02-01"}]`, 1),
		"no company":     strings.Replace(ok, `"facts":[]`, `"facts":[{"concept":"us-gaap:NetIncomeLoss","unit":"USD","start":"2024-01-01","end":"2024-12-31","value":"1","form":"10-K","filed":"2025-02-01"}]`, 1),
	} {
		if _, err := ReadFile("WIDG", strings.NewReader(body)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}
