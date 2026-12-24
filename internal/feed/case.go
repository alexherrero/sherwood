package feed

import (
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/alexherrero/sherwood/internal/money"
)

// Fixed caps on a candidate's case. A candidate over one is dropped.
const (
	// MaxPoints is the most strengths, and the most weaknesses, a case lists.
	MaxPoints = 6
	// MaxPoint is the longest one of them, or Why, may be, in characters.
	MaxPoint = 500
	// MaxCashYears is the most fiscal years of free cash flow it lists.
	MaxCashYears = 10
)

// Case is the whole case for a candidate: what the app opens under it. Its
// facts rest on the item's sources.
//
// The research job is never told your strategies, which stay on the NAS. It
// gives the company's Figures, and the app holds them against each strategy's
// own tests.
type Case struct {
	// Why is why the stock came up now.
	Why string `json:"why"`
	// Strengths and Weaknesses are what the sources say is strong and weak
	// about it: at least one of each.
	Strengths  []string `json:"strengths"`
	Weaknesses []string `json:"weaknesses"`
	// Figures are the company's figures, or nil when it has none, such as a
	// fund.
	Figures *Figures `json:"figures,omitempty"`
}

// Figures are a company's figures as the research job found them, each as
// exact decimal text in US dollars, or empty when it found none. They are an
// AI's reading of public pages, so no rule that trades ever reads them.
type Figures struct {
	// Price is a recent closing price, and PriceDate its date (2006-01-02).
	Price     string `json:"price"`
	PriceDate string `json:"price_date"`
	// PeriodEnd is the end of the latest period the company's results below
	// cover.
	PeriodEnd string `json:"period_end"`
	// EPS is diluted earnings per share, and NetIncome net income, over the
	// twelve months to PeriodEnd.
	EPS       string `json:"eps,omitempty"`
	NetIncome string `json:"net_income,omitempty"`
	// Equity is shareholders' equity, and LongTermDebt long-term debt, on the
	// latest balance sheet.
	Equity       string `json:"equity,omitempty"`
	LongTermDebt string `json:"long_term_debt,omitempty"`
	// DividendTTM is the dividends per share of the last twelve months, "0"
	// for a company that pays none.
	DividendTTM string `json:"dividend_ttm,omitempty"`
	// DividendYears is how many years in a row it has paid a dividend, and
	// DividendYearsUncut how many it has gone without lowering it. Nil when
	// not found.
	DividendYears      *int `json:"dividend_years,omitempty"`
	DividendYearsUncut *int `json:"dividend_years_uncut,omitempty"`
	// FreeCashFlow is free cash flow for each of its latest fiscal years.
	FreeCashFlow []CashYear `json:"free_cash_flow,omitempty"`
}

// CashYear is one fiscal year's free cash flow: operating cash flow less
// capital spending.
type CashYear struct {
	// End is the last day of the fiscal year, as 2006-01-02.
	End    string `json:"end"`
	Amount string `json:"amount"`
}

// amountText is a figure: plain decimal digits, with no exponent, sign other
// than a minus, thousands separator or unit.
var amountText = regexp.MustCompile(`^-?[0-9]{1,15}(\.[0-9]{1,6})?$`)

// checkCase gives the reason a case makes its candidate dropped, or "".
func checkCase(c Case) string {
	if reason := checkPoint("why", c.Why); reason != "" {
		return reason
	}
	for _, list := range []struct {
		name   string
		points []string
	}{{"strengths", c.Strengths}, {"weaknesses", c.Weaknesses}} {
		if len(list.points) == 0 {
			return "the case lists no " + list.name
		}
		if len(list.points) > MaxPoints {
			return fmt.Sprintf("the case lists %d %s, more than %d", len(list.points), list.name, MaxPoints)
		}
		for _, p := range list.points {
			if reason := checkPoint(list.name, p); reason != "" {
				return reason
			}
		}
	}
	if c.Figures == nil {
		return ""
	}
	return checkFigures(*c.Figures)
}

func checkPoint(name, text string) string {
	if strings.TrimSpace(text) == "" {
		return fmt.Sprintf("the case has a blank %s", name)
	}
	if n := utf8.RuneCountInString(text); n > MaxPoint {
		return fmt.Sprintf("the case's %s is %d characters, more than %d", name, n, MaxPoint)
	}
	return ""
}

func checkFigures(f Figures) string {
	for _, d := range []struct{ name, value string }{{"price_date", f.PriceDate}, {"period_end", f.PeriodEnd}} {
		if reason := checkDate(d.name, d.value); reason != "" {
			return reason
		}
	}
	if p, err := money.ParsePrice(f.Price); err != nil || !amountText.MatchString(f.Price) || p.IsZero() {
		return fmt.Sprintf("the figure price is not a price above zero: %q", truncate(f.Price, 20))
	}
	if strings.HasPrefix(f.LongTermDebt, "-") || strings.HasPrefix(f.DividendTTM, "-") {
		return "a debt or dividend figure is below zero"
	}
	for _, a := range []struct{ name, value string }{
		{"eps", f.EPS}, {"net_income", f.NetIncome}, {"equity", f.Equity},
		{"long_term_debt", f.LongTermDebt}, {"dividend_ttm", f.DividendTTM},
	} {
		if a.value != "" && !amountText.MatchString(a.value) {
			return fmt.Sprintf("the figure %s is not a plain number: %q", a.name, truncate(a.value, 20))
		}
	}
	for _, y := range []struct {
		name  string
		value *int
	}{{"dividend_years", f.DividendYears}, {"dividend_years_uncut", f.DividendYearsUncut}} {
		if y.value != nil && (*y.value < 0 || *y.value > 250) {
			return fmt.Sprintf("the figure %s is %d years", y.name, *y.value)
		}
	}
	if len(f.FreeCashFlow) > MaxCashYears {
		return fmt.Sprintf("the case gives %d years of free cash flow, more than %d", len(f.FreeCashFlow), MaxCashYears)
	}
	last := ""
	for _, y := range f.FreeCashFlow {
		if reason := checkDate("free_cash_flow end", y.End); reason != "" {
			return reason
		}
		if y.End <= last {
			return "the free cash flow years are not oldest first"
		}
		last = y.End
		if !amountText.MatchString(y.Amount) {
			return fmt.Sprintf("the figure free_cash_flow is not a plain number: %q", truncate(y.Amount, 20))
		}
	}
	return ""
}

func checkDate(name, value string) string {
	if _, err := time.Parse(time.DateOnly, value); err != nil {
		return fmt.Sprintf("the figure %s is not a date: %q", name, truncate(value, 20))
	}
	return ""
}
