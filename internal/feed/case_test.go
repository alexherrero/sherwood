package feed

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/alexherrero/sherwood/internal/store"
)

func years(n int) *int { return &n }

// goodCase is a made-up whole case with every figure.
func goodCase() *Case {
	return &Case{
		Why:        "A made-up reason.",
		Strengths:  []string{"Sales rose.", "Debt fell."},
		Weaknesses: []string{"One <b>large</b> customer."},
		Figures: &Figures{Price: "52.10", PriceDate: "2026-11-13", PeriodEnd: "2026-09-30",
			EPS: "-2.35", NetIncome: "410000000", Equity: "2300000000", LongTermDebt: "0", DividendTTM: "0.88",
			DividendYears: years(14), DividendYearsUncut: years(0),
			FreeCashFlow: []CashYear{{End: "2024-12-31", Amount: "-5"}, {End: "2025-12-31", Amount: "390000000"}}},
	}
}

func withCase(edit func(*Case)) Item {
	c := goodCase()
	edit(c)
	return Item{Kind: Candidate, Symbol: "FAKEW", Text: "A made-up case.", Case: c, Sources: src()}
}

func TestACaseIsStoredAndReadBackWhole(t *testing.T) {
	ctx := context.Background()
	s := openStore(t)
	items := []Item{withCase(func(*Case) {}), {Kind: Candidate, Symbol: "FAKEX", Text: "No case.", Sources: src()}}
	f, err := Check(fileJSON(t, items), testExport().Known())
	if err != nil || len(f.Dropped) != 0 {
		t.Fatalf("Check: %v, dropped %+v", err, f.Dropped)
	}
	if _, err := Save(ctx, s.Writer(), t0, f); err != nil {
		t.Fatal(err)
	}
	got, err := LatestCandidates(ctx, s.Reader())
	if err != nil || len(got) != 2 {
		t.Fatalf("candidates: %v, %v", got, err)
	}
	if !reflect.DeepEqual(got[0].Case, goodCase()) {
		t.Errorf("the case read back as %+v", got[0].Case)
	}
	if got[1].Case != nil {
		t.Errorf("a candidate without a case has %+v", got[1].Case)
	}
}

func TestCheckDropsABadCase(t *testing.T) {
	many := strings.Split(strings.Repeat("A point.,", MaxPoints+1), ",")[:MaxPoints+1]
	for name, tc := range map[string]struct {
		edit func(*Case)
		want string
	}{
		"no why":           {func(c *Case) { c.Why = " " }, "blank why"},
		"long why":         {func(c *Case) { c.Why = strings.Repeat("a", MaxPoint+1) }, "characters"},
		"no strengths":     {func(c *Case) { c.Strengths = nil }, "no strengths"},
		"no weaknesses":    {func(c *Case) { c.Weaknesses = []string{} }, "no weaknesses"},
		"many weaknesses":  {func(c *Case) { c.Weaknesses = many }, "more than"},
		"blank strength":   {func(c *Case) { c.Strengths[0] = "" }, "blank strengths"},
		"no price":         {func(c *Case) { c.Figures.Price = "" }, "price"},
		"zero price":       {func(c *Case) { c.Figures.Price = "0.00" }, "price"},
		"negative price":   {func(c *Case) { c.Figures.Price = "-4" }, "price"},
		"no price date":    {func(c *Case) { c.Figures.PriceDate = "" }, "price_date"},
		"odd period":       {func(c *Case) { c.Figures.PeriodEnd = "Q3 2026" }, "period_end"},
		"words in figure":  {func(c *Case) { c.Figures.NetIncome = "$410 million" }, "net_income"},
		"exponent":         {func(c *Case) { c.Figures.Equity = "1e999999999" }, "equity"},
		"negative debt":    {func(c *Case) { c.Figures.LongTermDebt = "-1" }, "below zero"},
		"negative years":   {func(c *Case) { c.Figures.DividendYears = years(-1) }, "dividend_years"},
		"cash years mixed": {func(c *Case) { c.Figures.FreeCashFlow[1].End = "2023-12-31" }, "oldest first"},
		"cash with commas": {func(c *Case) { c.Figures.FreeCashFlow[0].Amount = "1,000" }, "free_cash_flow"},
	} {
		f, err := Check(fileJSON(t, []Item{withCase(tc.edit)}), testExport().Known())
		if err != nil {
			t.Errorf("%s: refused the file: %v", name, err)
			continue
		}
		if len(f.Items) != 0 || len(f.Dropped) != 1 || !strings.Contains(f.Dropped[0].Reason, tc.want) {
			t.Errorf("%s: kept %d, dropped %+v; want a drop naming %q", name, len(f.Items), f.Dropped, tc.want)
		}
	}
	held := Item{Kind: HoldingNote, Symbol: "FAKEH", Text: "A note.", Case: goodCase(), Sources: src()}
	f, err := Check(fileJSON(t, []Item{held}), testExport().Known())
	if err != nil || len(f.Dropped) != 1 || f.Dropped[0].Reason != "only a candidate has a case" {
		t.Errorf("a note with a case: %v, %+v", err, f)
	}
}

func TestTheSchemaKeepsACaseToCandidates(t *testing.T) {
	ctx := context.Background()
	s := openStore(t)
	if _, err := s.Writer().ExecContext(ctx, `INSERT INTO feed_uploads (at, accepted, dropped) VALUES (?, 0, 0)`, store.FormatTime(t0)); err != nil {
		t.Fatal(err)
	}
	for _, row := range [][2]string{{"holding_note", `{}`}, {"candidate", `nope`}, {"candidate", `[]`}} {
		if _, err := s.Writer().ExecContext(ctx,
			`INSERT INTO feed_items (upload_id, kind, symbol, text, sources, whole_case) VALUES (1, ?, 'FAKEW', 't', '[{"url":"https://example.com/","title":"x"}]', ?)`,
			row[0], row[1]); err == nil {
			t.Errorf("stored a %s with the case %s", row[0], row[1])
		}
	}
}
