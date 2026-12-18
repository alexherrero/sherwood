package feed

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/shopspring/decimal"

	"github.com/alexherrero/sherwood/internal/coins"
	"github.com/alexherrero/sherwood/internal/research"
	"github.com/alexherrero/sherwood/internal/rules"
)

// ExportDividends is how many of a stock's latest dividends the export
// carries: two years of quarterly payments.
const ExportDividends = 8

// ExportResearch is a stock's research figures in the export: public facts
// about the company and its dividends, never anything about your account.
// Dates are 2006-01-02 and numbers exact decimal text; a figure the
// filings do not give is left out.
type ExportResearch struct {
	// DividendTTM is the dividends per share over the last year, on the
	// latest share basis; "0" for a stock that has not paid in a year.
	DividendTTM string `json:"dividend_ttm"`
	// DividendYears is how many years in a row it has paid.
	DividendYears int `json:"dividend_years"`
	// DividendsFrom is how far back the dividend record reaches.
	DividendsFrom string `json:"dividends_from,omitempty"`
	// Dividends are the latest dividends, newest first.
	Dividends []ExportDividend `json:"dividends"`
	// Fundamentals are the SEC figures over the last twelve months, or
	// nil; NoFundamentals then says why.
	Fundamentals   *ExportFundamentals `json:"fundamentals"`
	NoFundamentals string              `json:"no_fundamentals,omitempty"`
}

// ExportDividend is one dividend per share, split-adjusted.
type ExportDividend struct {
	ExDate string `json:"ex_date"`
	Amount string `json:"amount"`
}

// ExportFundamentals are a company's figures from its SEC filings, in US
// dollars, over the twelve months to PeriodEnd; balance-sheet figures are
// at PeriodEnd.
type ExportFundamentals struct {
	PeriodEnd         string       `json:"period_end"`
	Filed             string       `json:"filed"`
	Revenue           string       `json:"revenue,omitempty"`
	NetIncome         string       `json:"net_income,omitempty"`
	GrossProfit       string       `json:"gross_profit,omitempty"`
	OperatingIncome   string       `json:"operating_income,omitempty"`
	OperatingCashFlow string       `json:"operating_cash_flow,omitempty"`
	CapitalSpending   string       `json:"capital_spending,omitempty"`
	FreeCashFlow      string       `json:"free_cash_flow,omitempty"`
	EPS               string       `json:"eps,omitempty"`
	Equity            string       `json:"equity,omitempty"`
	LongTermDebt      string       `json:"long_term_debt,omitempty"`
	SharesOutstanding string       `json:"shares_outstanding,omitempty"`
	Years             []ExportYear `json:"years"`
}

// ExportYear is one fiscal year's figures.
type ExportYear struct {
	End          string `json:"end"`
	Revenue      string `json:"revenue,omitempty"`
	NetIncome    string `json:"net_income,omitempty"`
	EPS          string `json:"eps,omitempty"`
	FreeCashFlow string `json:"free_cash_flow,omitempty"`
}

// primarySource is the primary price source of the latest checked day, or
// "" when there is none; its dividends are the ones exported.
func primarySource(ctx context.Context, q Querier) (string, error) {
	var s string
	err := q.QueryRowContext(ctx, `SELECT primary_source FROM price_days ORDER BY trading_date DESC LIMIT 1`).Scan(&s)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("feed: reading the primary source: %w", err)
	}
	return s, nil
}

// researchOf is a stock's research figures as of date, or nil for a coin.
func researchOf(ctx context.Context, q Querier, source, sym string, date time.Time) (*ExportResearch, error) {
	if coins.IsSymbol(sym) {
		return nil, nil
	}
	all, err := research.Load(ctx, q, source, []string{sym})
	if err != nil {
		return nil, err
	}
	d := all[sym]
	r := d.View(date)
	out := &ExportResearch{
		DividendTTM:   rules.TrailingDividend(r, date).String(),
		DividendYears: rules.YearsPaid(r, date),
		DividendsFrom: dateText(d.DividendsFrom),
		Dividends:     []ExportDividend{},
	}
	for i := len(r.Dividends) - 1; i >= 0 && len(out.Dividends) < ExportDividends; i-- {
		x := r.Dividends[i]
		out.Dividends = append(out.Dividends, ExportDividend{ExDate: dateText(x.ExDate), Amount: x.Amount.String()})
	}
	f := r.Fundamentals
	if f == nil {
		out.NoFundamentals = r.NoFundamentals
		return out, nil
	}
	out.Fundamentals = &ExportFundamentals{
		PeriodEnd: dateText(f.PeriodEnd), Filed: dateText(f.Filed),
		Revenue: num(f.Revenue), NetIncome: num(f.NetIncome), GrossProfit: num(f.GrossProfit),
		OperatingIncome: num(f.OperatingIncome), OperatingCashFlow: num(f.OperatingCashFlow),
		CapitalSpending: num(f.CapitalSpending), FreeCashFlow: num(f.FreeCashFlow), EPS: num(f.EPS),
		Equity: num(f.Equity), LongTermDebt: num(f.LongTermDebt), SharesOutstanding: num(f.SharesOutstanding),
		Years: []ExportYear{},
	}
	for _, y := range f.Years {
		out.Fundamentals.Years = append(out.Fundamentals.Years, ExportYear{End: dateText(y.End),
			Revenue: num(y.Revenue), NetIncome: num(y.NetIncome), EPS: num(y.EPS), FreeCashFlow: num(y.FreeCashFlow)})
	}
	return out, nil
}

func num(d *decimal.Decimal) string {
	if d == nil {
		return ""
	}
	return d.String()
}

func dateText(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.DateOnly)
}
