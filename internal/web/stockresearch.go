package web

import (
	"context"
	"database/sql"
	"strings"
	"time"

	"github.com/shopspring/decimal"

	"github.com/alexherrero/sherwood/internal/money"
	"github.com/alexherrero/sherwood/internal/research"
	"github.com/alexherrero/sherwood/internal/rules"
)

// researchView is the Stock Detail view's Dividends and Fundamentals cards.
type researchView struct {
	// Dividends card.
	Paying      bool
	Yield       string // "" when there is no close to measure against
	Trailing    string // per share over the last year
	YearsPaid   int
	RecordFrom  string // how far back the record reaches
	Latest      []factLine
	DividendsNo string // why the card is empty, when it is

	// Fundamentals card.
	Figures     []factLine
	Years       []yearLine
	PeriodEnd   string
	Filed       string
	Company     string
	FiguresNone string // why there are none, when there are none
}

// factLine is one labeled figure.
type factLine struct{ Label, Value string }

// yearLine is one fiscal year's figures.
type yearLine struct{ End, Revenue, NetIncome, EPS, FreeCash string }

// latestShown is how many recent dividends the card lists.
const latestShown = 4

// researchOf reads a stock's research data and sets out its two cards.
// source is the primary price source, whose dividends are read; closing is
// the latest close, or nil.
func researchOf(ctx context.Context, tx *sql.Tx, sym, source string, closing *money.Price, date time.Time) (*researchView, error) {
	all, err := research.Load(ctx, tx, source, []string{sym})
	if err != nil {
		return nil, err
	}
	d := all[sym]
	r := d.View(date)
	v := &researchView{}
	if !d.DividendsFrom.IsZero() {
		v.RecordFrom = dateOnly(d.DividendsFrom)
	}

	trailing := rules.TrailingDividend(r, date)
	switch {
	case len(r.Dividends) == 0 && d.Reach.Outcome == research.Failed:
		v.DividendsNo = sentence("fetching its dividend record failed: " + d.Reach.Detail)
	case len(r.Dividends) == 0:
		v.DividendsNo = "No dividends on record."
	case trailing.IsZero():
		v.DividendsNo = "Has not paid a dividend in the past year."
	default:
		v.Paying = true
		v.Trailing = perShare(trailing)
		v.YearsPaid = rules.YearsPaid(r, date)
		if closing != nil {
			v.Yield = rules.Yield(trailing, closing.Decimal())
		}
	}
	for i := len(r.Dividends) - 1; i >= 0 && len(v.Latest) < latestShown; i-- {
		x := r.Dividends[i]
		v.Latest = append(v.Latest, factLine{Label: dateOnly(x.ExDate), Value: perShare(x.Amount)})
	}

	f := r.Fundamentals
	if f == nil {
		v.FiguresNone = sentence(r.NoFundamentals)
		return v, nil
	}
	if d.Company != nil {
		v.Company = d.Company.Name
	}
	v.PeriodEnd, v.Filed = dateOnly(f.PeriodEnd), dateOnly(f.Filed)
	add := func(label string, val *decimal.Decimal, show func(decimal.Decimal) string) {
		if val != nil {
			v.Figures = append(v.Figures, factLine{Label: label, Value: show(*val)})
		}
	}
	share := func(a *decimal.Decimal) func(decimal.Decimal) string {
		return func(b decimal.Decimal) string {
			if a == nil {
				return ""
			}
			return rules.Percent(*a, b)
		}
	}
	add("Revenue", f.Revenue, bigDollars)
	add("Net income", f.NetIncome, bigDollars)
	if f.Revenue != nil && f.Revenue.IsPositive() {
		for _, m := range []struct {
			label string
			val   *decimal.Decimal
		}{{"Gross margin", f.GrossProfit}, {"Operating margin", f.OperatingIncome}, {"Net margin", f.NetIncome}} {
			if m.val != nil {
				v.Figures = append(v.Figures, factLine{Label: m.label, Value: rules.Percent(*m.val, *f.Revenue)})
			}
		}
	}
	add("Free cash flow", f.FreeCashFlow, bigDollars)
	add("Earnings per share", f.EPS, perShare)
	if f.Equity != nil && f.Equity.IsPositive() {
		add("Return on equity", f.NetIncome, func(n decimal.Decimal) string { return share(&n)(*f.Equity) })
	}
	if eq := f.DebtRatioEquity(); eq != nil && eq.IsPositive() {
		add("Debt to equity", f.LongTermDebt, func(debt decimal.Decimal) string {
			return debt.DivRound(*eq, 4).Round(2).String()
		})
	}
	if f.EPS != nil && f.EPS.IsPositive() && closing != nil {
		v.Figures = append(v.Figures, factLine{Label: "Price to earnings",
			Value: closing.Decimal().DivRound(*f.EPS, 4).Round(1).String()})
	}
	if f.EPS != nil && f.EPS.IsPositive() && trailing.IsPositive() {
		v.Figures = append(v.Figures, factLine{Label: "Payout ratio", Value: rules.PayoutRatio(trailing, *f.EPS)})
	}
	for i := len(f.Years) - 1; i >= 0; i-- {
		y := f.Years[i]
		v.Years = append(v.Years, yearLine{End: y.End.Format("Jan 2006"), Revenue: orDash(y.Revenue, bigDollars),
			NetIncome: orDash(y.NetIncome, bigDollars), EPS: orDash(y.EPS, perShare), FreeCash: orDash(y.FreeCashFlow, bigDollars)})
	}
	return v, nil
}

// dateOnly writes a research date, which is a calendar date held at UTC
// midnight, as "Mon 16 Nov 2026" without moving it to Eastern time.
func dateOnly(t time.Time) string { return t.UTC().Format("Mon 2 Jan 2006") }

// sentence starts a reason with a capital and ends it with a full stop.
func sentence(s string) string {
	if s == "" {
		return s
	}
	s = strings.ToUpper(s[:1]) + s[1:]
	if !strings.HasSuffix(s, ".") {
		s += "."
	}
	return s
}

func orDash(d *decimal.Decimal, show func(decimal.Decimal) string) string {
	if d == nil {
		return "—"
	}
	return show(*d)
}

// perShare writes a per-share amount to the cent, or to four places when
// it is under a dollar, such as "$0.2475".
func perShare(d decimal.Decimal) string {
	if d.Abs().LessThan(decimal.NewFromInt(1)) {
		return signed(d.Abs().Round(4).StringFixed(4), d.IsNegative())
	}
	return signed(d.Abs().Round(2).StringFixed(2), d.IsNegative())
}

// bigDollars writes a company-sized amount in billions, millions or
// thousands, such as "$1.25B" or "−$40.0M".
func bigDollars(d decimal.Decimal) string {
	a := d.Abs()
	for _, u := range []struct {
		exp    int32
		suffix string
	}{{9, "B"}, {6, "M"}, {3, "K"}} {
		if a.Cmp(decimal.New(1, u.exp)) >= 0 {
			return signed(a.Shift(-u.exp).Round(2).StringFixed(2)+u.suffix, d.IsNegative())
		}
	}
	return signed(a.StringFixed(0), d.IsNegative())
}

func signed(s string, negative bool) string {
	s = "$" + strings.TrimSpace(s)
	if negative {
		return "−" + s
	}
	return s
}
