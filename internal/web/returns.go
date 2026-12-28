package web

import (
	"slices"
	"time"

	"github.com/shopspring/decimal"

	"github.com/alexherrero/sherwood/internal/books"
	"github.com/alexherrero/sherwood/internal/clock"
	"github.com/alexherrero/sherwood/internal/holdings"
	"github.com/alexherrero/sherwood/internal/money"
)

// Moving capital into a strategy or out of it changes what its book is worth,
// not how it has done. Every return, worst drop and line on a page leaves it
// out (books.Yields); the values shown beside them are the book's own.

// add puts the book's value v at the end of the row's record.
func (row *strategyRow) add(v books.Value, moves books.CapitalMoves) {
	row.series = append(row.series, point{date: v.Date, value: v.Value})
	row.yields = append(row.yields, row.chain.Add(v.Value, moves.Into(row.Name, v.Counts)))
	row.stood = append(row.stood, v)
}

// replaceLast puts v in place of the last value, for the same date. The return
// still runs through the one replaced, so capital moved between the two is
// measured from it.
func (row *strategyRow) replaceLast(v books.Value, moves books.CapitalMoves) {
	n := len(row.series) - 1
	row.series[n].value = v.Value
	row.yields[n] = row.chain.Add(v.Value, moves.Into(row.Name, v.Counts))
	row.stood[n] = v
}

// sinceStart puts the return since the first value above zero on a valued
// row, and whether capital has moved since.
func (row *strategyRow) sinceStart() {
	first := firstPositive(row.series)
	if !row.Valued || len(first) < 2 {
		return
	}
	ys := yieldsOf(first, row.yields)
	row.Since = yieldPill(ys)
	row.Moved = slices.ContainsFunc(ys, func(y books.Yield) bool { return !y.Put.Equal(ys[0].Put) || !y.Base.Equal(ys[0].Base) })
}

// evenOut puts right the account's total on a date when only one side of a
// move between books had been valued since it was made: the evening run
// values the unassigned money hours before a book holding a coin. rows are the
// ones total was added up from.
func evenOut(total []point, rows []strategyRow, moves books.CapitalMoves) {
	// counts reports whether the book's newest value on or before date does,
	// and valued whether it has one.
	counts := func(row *strategyRow, date time.Time, m books.CapitalMove) (counted, valued bool) {
		for _, v := range slices.Backward(row.stood) {
			if !v.Date.After(date) {
				return v.Counts(m), true
			}
		}
		return false, false
	}
	find := func(name string) *strategyRow {
		for i := range rows {
			if rows[i].Name == name {
				return &rows[i]
			}
		}
		return nil
	}
	spare := find(holdings.Unassigned)
	if spare == nil {
		return
	}
	for i, p := range total {
		for _, m := range moves {
			// Days before a move may stand in for a strategy replaced since.
			if clock.DateOf(m.At).After(p.date) {
				continue
			}
			row := find(m.Strategy)
			if row == nil {
				continue
			}
			in, _ := counts(row, p.date, m)
			out, valued := counts(spare, p.date, m)
			switch {
			case !valued || in == out:
			case out:
				total[i].value = total[i].value.Add(m.Amount)
			default:
				total[i].value = total[i].value.Sub(m.Amount)
			}
		}
	}
}

// yieldsOf is how the book did at each of ps, the last points of its record,
// against the first of them. all is the whole record's.
func yieldsOf(ps []point, all []books.Yield) []books.Yield {
	if len(ps) == 0 {
		return nil
	}
	return books.Since(all[len(all)-len(ps):], ps[0].value)
}

// plainYields is yieldsOf for values no capital moves into or out of: the
// whole account's.
func plainYields(ps []point) []books.Yield {
	out := make([]books.Yield, len(ps))
	for i, p := range ps {
		out[i] = books.Yield{Value: p.value, Base: ps[0].value, Put: ps[0].value}
	}
	return out
}

// yieldPct is the return at the last point, such as "+4.5%".
func yieldPct(ys []books.Yield) string {
	last := ys[len(ys)-1]
	return pctOf(last.Value, last.Base)
}

// yieldPill is yieldPct as a pill.
func yieldPill(ys []books.Yield) *pill {
	last := ys[len(ys)-1]
	return pillOf(last.Value, last.Base)
}

// drawnAt is the height of point i on a book's own chart: its value, scaled as
// if no capital had moved since the first.
func drawnAt(ys []books.Yield, i int) decimal.Decimal {
	y, first := ys[i], ys[0].Base
	if y.Base.Equal(first) {
		return y.Value.Decimal()
	}
	return y.Value.Decimal().Mul(first.Decimal()).Div(y.Base.Decimal())
}

// gainWords says the last point against the first, such as "+$110.00, up
// 10.0%", and names the capital moved between them.
func gainWords(ys []books.Yield) string {
	first, last := ys[0], ys[len(ys)-1]
	moved := last.Put.Sub(first.Put)
	switch {
	case moved.IsPositive():
		return yieldPct(ys) + " without the " + cents(moved) + " moved in"
	case moved.IsNegative():
		return yieldPct(ys) + " without the " + cents(money.Money{}.Sub(moved)) + " moved out"
	case !last.Base.Equal(first.Base):
		return yieldPct(ys) + " without the money moved in and out"
	}
	return gainOf(last.Value, first.Value).Text
}
