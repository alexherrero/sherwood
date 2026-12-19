package research

import (
	"slices"
	"time"

	"github.com/shopspring/decimal"

	"github.com/alexherrero/sherwood/internal/rules"
)

// A measure is one figure sherwood reads, with the concepts that may carry
// it, in order of preference: companies tag the same figure differently,
// and some changed tags over the years.
type measure struct {
	concepts []string
	unit     string
	instant  bool
}

var (
	mRevenue = measure{concepts: []string{
		"us-gaap:Revenues",
		"us-gaap:RevenueFromContractWithCustomerExcludingAssessedTax",
		"us-gaap:RevenueFromContractWithCustomerIncludingAssessedTax",
		"us-gaap:SalesRevenueNet",
	}, unit: "USD"}
	mNetIncome = measure{concepts: []string{"us-gaap:NetIncomeLoss",
		// Some companies file only the income left for common shareholders
		// after preferred dividends. It is never more than the usual figure,
		// so it errs toward a lower return on equity, never a higher one.
		"us-gaap:NetIncomeLossAvailableToCommonStockholdersBasic"}, unit: "USD"}
	mGrossProfit     = measure{concepts: []string{"us-gaap:GrossProfit"}, unit: "USD"}
	mOperatingIncome = measure{concepts: []string{"us-gaap:OperatingIncomeLoss"}, unit: "USD"}
	mEPS             = measure{concepts: []string{"us-gaap:EarningsPerShareDiluted", "us-gaap:EarningsPerShareBasic",
		// A company with no dilution files one figure for both.
		"us-gaap:EarningsPerShareBasicAndDiluted"}, unit: "USD/shares"}
	mOperatingCash = measure{concepts: []string{"us-gaap:NetCashProvidedByUsedInOperatingActivities",
		// A company that spun a business off files some years for its
		// continuing operations only.
		"us-gaap:NetCashProvidedByUsedInOperatingActivitiesContinuingOperations"}, unit: "USD"}
	mCapitalSpending = measure{concepts: []string{
		"us-gaap:PaymentsToAcquirePropertyPlantAndEquipment",
		"us-gaap:PaymentsToAcquireProductiveAssets",
		// Some companies file their capital spending under this one, such
		// as one that names it "capital expenditures (including software)".
		// It comes last, so a company that files either of the others is
		// read from those.
		"us-gaap:PaymentsToAcquireOtherProductiveAssets",
	}, unit: "USD"}
	mEquity = measure{concepts: []string{
		"us-gaap:StockholdersEquity",
		"us-gaap:StockholdersEquityIncludingPortionAttributableToNoncontrollingInterest",
	}, unit: "USD", instant: true}
	mDebt           = measure{concepts: []string{"us-gaap:LongTermDebt"}, unit: "USD", instant: true}
	mDebtNoncurrent = measure{concepts: []string{"us-gaap:LongTermDebtNoncurrent",
		// Debt filed together with finance leases: it counts the leases
		// as debt, which errs toward more debt, never less.
		"us-gaap:LongTermDebtAndCapitalLeaseObligations"}, unit: "USD", instant: true}
	mDebtCurrent = measure{concepts: []string{"us-gaap:LongTermDebtCurrent",
		"us-gaap:LongTermDebtAndCapitalLeaseObligationsCurrent"}, unit: "USD", instant: true}
	mShares = measure{concepts: []string{"dei:EntityCommonStockSharesOutstanding"}, unit: "shares", instant: true}

	allMeasures = []measure{mRevenue, mNetIncome, mGrossProfit, mOperatingIncome, mEPS, mOperatingCash,
		mCapitalSpending, mEquity, mDebt, mDebtNoncurrent, mDebtCurrent, mShares}
)

// Concepts returns every concept sherwood keeps, in a fixed order.
func Concepts() []string {
	var out []string
	for _, m := range allMeasures {
		for _, c := range m.concepts {
			if !slices.Contains(out, c) {
				out = append(out, c)
			}
		}
	}
	return out
}

// Split is a stock split: New shares per old share from ExDate on.
type Split struct {
	ExDate time.Time
	Factor decimal.Decimal
}

// splitsAfter is the product of the factors of every split after t: what a
// per-share figure on t's basis is divided by to put it on the latest
// basis, the one the stored bars are on.
func splitsAfter(splits []Split, t time.Time) decimal.Decimal {
	f := decimal.NewFromInt(1)
	for _, s := range splits {
		if dateOnly(s.ExDate).After(dateOnly(t)) {
			f = f.Mul(s.Factor)
		}
	}
	return f
}

// perShareDigits is how many decimal places a per-share figure keeps after
// it is divided for a split.
const perShareDigits = 10

func dateOnly(t time.Time) time.Time {
	y, m, d := t.Date()
	return time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
}

type period struct{ start, end time.Time }

// book is the facts known as of one date, by concept and period: the latest
// filed value of each.
type book struct {
	by     map[string]map[period]Fact
	splits []Split
}

func newBook(facts []Fact, splits []Split) *book {
	b := &book{by: map[string]map[period]Fact{}, splits: splits}
	for _, f := range facts {
		m := b.by[f.Concept]
		if m == nil {
			m = map[period]Fact{}
			b.by[f.Concept] = m
		}
		k := period{f.Start, f.End}
		if old, ok := m[k]; !ok || !f.Filed.Before(old.Filed) {
			m[k] = f
		}
	}
	return b
}

// value is a measure's value for a period, with the filing it rests on: the
// first concept, in order, that has the period. A per-share value is put on
// the latest share basis.
func (b *book) value(m measure, p period) (decimal.Decimal, bool) {
	for _, c := range m.concepts {
		f, ok := b.by[c][p]
		if !ok || f.Unit != m.unit {
			continue
		}
		if m.unit == "USD/shares" {
			return f.Value.DivRound(splitsAfter(b.splits, f.Filed), perShareDigits), true
		}
		return f.Value, true
	}
	return decimal.Decimal{}, false
}

// durations lists a measure's periods of time, from any of its concepts.
func (b *book) durations(m measure) []period {
	var out []period
	for _, c := range m.concepts {
		for p, f := range b.by[c] {
			if !p.start.IsZero() && f.Unit == m.unit && !slices.Contains(out, p) {
				out = append(out, p)
			}
		}
	}
	slices.SortFunc(out, func(a, b period) int {
		if c := a.end.Compare(b.end); c != 0 {
			return c
		}
		return a.start.Compare(b.start)
	})
	return out
}

func span(p period) time.Duration { return p.end.Sub(p.start) }

const day = 24 * time.Hour

// annual reports whether a period is a fiscal year: 52 or 53 weeks, give or
// take, or a calendar year.
func annual(p period) bool { return span(p) >= 350*day && span(p) <= 380*day }

func near(a, b time.Time) bool { return a.Sub(b).Abs() <= 15*day }

// annuals lists a measure's fiscal years, oldest first, one per end.
func (b *book) annuals(m measure) []period {
	var out []period
	for _, p := range b.durations(m) {
		if !annual(p) {
			continue
		}
		if n := len(out); n > 0 && out[n-1].end.Equal(p.end) {
			continue
		}
		out = append(out, p)
	}
	return out
}

// ttm is a measure over the last twelve months: its latest fiscal year,
// plus the latest year-to-date period after it, less the same year-to-date
// a year before. It also returns the end of the period it covers.
func (b *book) ttm(m measure) (*decimal.Decimal, time.Time) {
	years := b.annuals(m)
	if len(years) == 0 {
		return nil, time.Time{}
	}
	a := years[len(years)-1]
	total, _ := b.value(m, a)
	end := a.end
	var ytd *period
	for _, p := range b.durations(m) {
		if span(p) < 350*day && p.start.After(a.end) && !p.start.After(a.end.Add(15*day)) {
			q := p
			ytd = &q
		}
	}
	if ytd != nil {
		for _, p := range b.durations(m) {
			if near(p.start, a.start) && near(p.end, ytd.end.AddDate(-1, 0, 0)) && (span(p)-span(*ytd)).Abs() <= 15*day {
				now, ok1 := b.value(m, *ytd)
				before, ok2 := b.value(m, p)
				if ok1 && ok2 {
					total = total.Add(now).Sub(before)
					end = ytd.end
				}
				break
			}
		}
	}
	return &total, end
}

// latest is a measure's latest balance-sheet value, with its date.
func (b *book) latest(m measure) (*decimal.Decimal, time.Time) {
	var best *Fact
	for _, c := range m.concepts {
		for p, f := range b.by[c] {
			if !p.start.IsZero() || f.Unit != m.unit {
				continue
			}
			if best == nil || f.End.After(best.End) {
				ff := f
				best = &ff
			}
		}
	}
	if best == nil {
		return nil, time.Time{}
	}
	v := best.Value
	return &v, best.End
}

// at is a balance-sheet measure's value on a date.
func (b *book) at(m measure, t time.Time) *decimal.Decimal {
	if v, ok := b.value(m, period{end: t}); ok {
		return &v
	}
	return nil
}

// latestDebt is long-term debt on the latest balance-sheet date, at or
// before t, that gives it, and that date.
func (b *book) latestDebt(t time.Time) (*decimal.Decimal, time.Time) {
	var dates []time.Time
	for _, m := range []measure{mDebt, mDebtNoncurrent} {
		for _, c := range m.concepts {
			for p, f := range b.by[c] {
				if p.start.IsZero() && f.Unit == m.unit && !p.end.After(t) && !slices.ContainsFunc(dates, p.end.Equal) {
					dates = append(dates, p.end)
				}
			}
		}
	}
	slices.SortFunc(dates, func(a, b time.Time) int { return b.Compare(a) })
	for _, d := range dates {
		if v := b.debtAt(d); v != nil {
			return v, d
		}
	}
	return nil, time.Time{}
}

// debtAt is long-term debt on a date: the total where filed, otherwise its
// non-current part plus any current part.
func (b *book) debtAt(t time.Time) *decimal.Decimal {
	if v := b.at(mDebt, t); v != nil {
		return v
	}
	nc := b.at(mDebtNoncurrent, t)
	if nc == nil {
		return nil
	}
	sum := *nc
	if c := b.at(mDebtCurrent, t); c != nil {
		sum = sum.Add(*c)
	}
	return &sum
}

func ptr(d decimal.Decimal) *decimal.Decimal { return &d }

func minus(a, b *decimal.Decimal) *decimal.Decimal {
	if a == nil || b == nil {
		return nil
	}
	return ptr(a.Sub(*b))
}

// maxYears is how many fiscal years Compute keeps.
const maxYears = 10

// Compute works out a company's figures from the facts filed on or before
// asOf. Per-share figures are put on the latest share basis with splits.
// It returns nil when no fact was filed by then.
func Compute(facts []Fact, splits []Split, asOf time.Time) *rules.Fundamentals {
	asOf = dateOnly(asOf)
	var known []Fact
	var filed time.Time
	for _, f := range facts {
		if !f.Filed.After(asOf) {
			known = append(known, f)
			if f.Filed.After(filed) {
				filed = f.Filed
			}
		}
	}
	if len(known) == 0 {
		return nil
	}
	return compute(newBook(known, splits), filed)
}

func compute(b *book, filed time.Time) *rules.Fundamentals {
	out := &rules.Fundamentals{Filed: filed}
	var end time.Time
	later := func(t time.Time) {
		if t.After(end) {
			end = t
		}
	}
	ends := &out.Ends
	for _, x := range []struct {
		m   measure
		dst **decimal.Decimal
		end *time.Time
	}{
		{mRevenue, &out.Revenue, &ends.Revenue}, {mNetIncome, &out.NetIncome, &ends.NetIncome},
		{mGrossProfit, &out.GrossProfit, &ends.GrossProfit}, {mOperatingIncome, &out.OperatingIncome, &ends.OperatingIncome},
		{mOperatingCash, &out.OperatingCashFlow, &ends.OperatingCashFlow},
		{mCapitalSpending, &out.CapitalSpending, &ends.CapitalSpending}, {mEPS, &out.EPS, &ends.EPS},
	} {
		v, e := b.ttm(x.m)
		*x.dst, *x.end = v, e
		later(e)
	}
	out.FreeCashFlow = minus(out.OperatingCashFlow, out.CapitalSpending)
	if eq, e := b.latest(mEquity); eq != nil {
		out.Equity, ends.Equity = eq, e
		later(e)
		if d, at := b.latestDebt(e); d != nil {
			out.LongTermDebt, ends.LongTermDebt = d, at
			out.EquityAtDebt = b.at(mEquity, at)
		}
	}
	if n, e := b.latest(mShares); n != nil {
		// A cover-page count is on the share basis of its own date; put it
		// on the bars' basis, like the per-share figures.
		out.SharesOutstanding, ends.SharesOutstanding = ptr(n.Mul(splitsAfter(b.splits, e))), e
	}
	out.PeriodEnd = end
	out.Years = b.years()
	return out
}

// years lists the fiscal years, oldest first, at most maxYears: every year
// end that revenue, net income or operating cash flow is reported for.
func (b *book) years() []rules.FiscalYear {
	var ends []period
	for _, m := range []measure{mRevenue, mNetIncome, mOperatingCash} {
		for _, p := range b.annuals(m) {
			if !slices.ContainsFunc(ends, func(q period) bool { return q.end.Equal(p.end) }) {
				ends = append(ends, p)
			}
		}
	}
	slices.SortFunc(ends, func(a, b period) int { return a.end.Compare(b.end) })
	if len(ends) > maxYears {
		ends = ends[len(ends)-maxYears:]
	}
	out := make([]rules.FiscalYear, 0, len(ends))
	for _, p := range ends {
		y := rules.FiscalYear{End: p.end}
		get := func(m measure) *decimal.Decimal {
			for _, q := range b.annuals(m) {
				if q.end.Equal(p.end) {
					if v, ok := b.value(m, q); ok {
						return &v
					}
				}
			}
			return nil
		}
		y.Revenue, y.NetIncome, y.EPS = get(mRevenue), get(mNetIncome), get(mEPS)
		y.OperatingCashFlow, y.CapitalSpending = get(mOperatingCash), get(mCapitalSpending)
		y.FreeCashFlow = minus(y.OperatingCashFlow, y.CapitalSpending)
		out = append(out, y)
	}
	return out
}
