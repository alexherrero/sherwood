package web

import "time"

// A long range's width stands for its time: a year's chart is a year wide
// however little of it is recorded, so a short record is a short line at the
// right-hand end and each range looks different. The short ranges keep their
// points evenly spaced, because nights and weekends would be most of a line
// spaced by time.

// axisSlack is how far into a range its first point may be before the range
// counts as only partly recorded. A range that opens on a long weekend has its
// first value days later, with nothing missing.
const axisSlack = 5 * 24 * time.Hour

// chartAxis is what a chart's width covers, in words, for under the chart.
type chartAxis struct {
	From, To string
	// Since is the first point's date when the range starts well before it,
	// and "" when the points fill the range.
	Since string
}

// timeAxis places each of dates, oldest first, across width by when it was,
// for a chart from from to the last date. A zero from, or one with nothing
// missing after it, starts the chart at the first date. It reports false with
// fewer than two dates, or when they are all one moment.
func timeAxis(dates []time.Time, from time.Time, width int, words func(time.Time) string) ([]int, chartAxis, bool) {
	if len(dates) < 2 {
		return nil, chartAxis{}, false
	}
	first, last := dates[0], dates[len(dates)-1]
	if !last.After(first) {
		return nil, chartAxis{}, false
	}
	a := chartAxis{To: words(last)}
	if from.IsZero() || first.Sub(from) <= axisSlack {
		from = first
	} else {
		a.Since = words(first)
	}
	a.From = words(from)
	// Whole minutes: a year of them times the canvas is far inside an int64.
	span := int64(last.Sub(from) / time.Minute)
	if span == 0 {
		return nil, chartAxis{}, false
	}
	xs := make([]int, len(dates))
	for i, d := range dates {
		xs[i] = int(int64(d.Sub(from)/time.Minute) * int64(width) / span)
	}
	return xs, a, true
}

// evenAxis spaces n points evenly across width.
func evenAxis(n, width int) []int {
	xs := make([]int, n)
	for i := range xs {
		xs[i] = i * width / (n - 1)
	}
	return xs
}
