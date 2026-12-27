package web

import (
	"strconv"
	"strings"
	"time"

	"github.com/alexherrero/sherwood/internal/money"
)

// A chart is drawn on the server as inline SVG, because the page allows no
// script but its own and no inline style. The maths is whole numbers only:
// every price becomes a count of cents, and every coordinate a whole number of
// SVG units on a fixed canvas that the browser scales to fit.

// The full chart's canvas, in SVG units. The padding keeps the line and the
// last close's dot inside the canvas at the highest and lowest prices.
const (
	chartWidth  = 1000
	chartHeight = 320
	chartPad    = 16
)

// A sparkline's canvas, in SVG units.
const (
	sparkWidth  = 120
	sparkHeight = 36
	sparkPad    = 3
)

// Which way a chart's range went, as a class name.
const (
	chartUp   = "chart--up"
	chartDown = "chart--down"
	chartFlat = "chart--flat"
)

// chartRef is a level to mark across a chart, such as the average cost or a
// stop price.
type chartRef struct {
	Price money.Price
	// Label is what the mark says, such as "Avg cost $212.00".
	Label string
	// Class styles the mark, such as "chart-ref--cost".
	Class string
}

// chartPoint is a point on the canvas.
type chartPoint struct{ X, Y int }

// chartMark is a chartRef placed on the canvas: a line across it at Y. Its
// label goes under the chart, where no price line runs through it.
type chartMark struct {
	Y     int
	X2    int
	Label string
	Class string
}

// chartView is a drawn chart, ready for a template.
type chartView struct {
	Width, Height int
	// Line is the closes' path, and Area the same path closed along the
	// bottom edge, for the shading beneath it.
	Line string
	Area string
	Last chartPoint
	// Trend is chartUp, chartDown or chartFlat: the last close against the
	// first.
	Trend string
	Marks []chartMark
	// Read is the points for the script to read out under a finger (see
	// chartRead), or "" for a sparkline.
	Read string
	// Axis is what the width covers; empty for a sparkline.
	Axis chartAxis

	points []chartPoint
}

// ViewBox is the SVG viewBox attribute's value.
func (c chartView) ViewBox() string {
	return "0 0 " + strconv.Itoa(c.Width) + " " + strconv.Itoa(c.Height)
}

// drawChart draws the closes, oldest first, with each ref marked across them.
// The vertical range covers the closes and the refs, so every mark sits at
// its true level. It reports false when there are fewer than two closes,
// which is not enough to draw a line.
func drawChart(closes []money.Price, refs []chartRef) (chartView, bool) {
	return draw(closes, refs, nil, chartWidth, chartHeight, chartPad)
}

// drawChartOver is drawChart with each close placed by its time, for a range
// that starts at from (see timeAxis).
func drawChartOver(closes []money.Price, refs []chartRef, dates []time.Time, from time.Time) (chartView, bool) {
	xs, axis, ok := timeAxis(dates, from, chartWidth, day)
	if !ok {
		return chartView{}, false
	}
	v, ok := draw(closes, refs, xs, chartWidth, chartHeight, chartPad)
	v.Axis = axis
	return v, ok
}

// drawSparkline draws the closes, oldest first, small and with no marks.
func drawSparkline(closes []money.Price) (chartView, bool) {
	return draw(closes, nil, nil, sparkWidth, sparkHeight, sparkPad)
}

// draw places each close at its x in xs, or evenly when xs is nil.
func draw(closes []money.Price, refs []chartRef, xs []int, width, height, pad int) (chartView, bool) {
	if len(closes) < 2 {
		return chartView{}, false
	}
	if xs == nil {
		xs = evenAxis(len(closes), width)
	}
	c := make([]int64, len(closes))
	for i, p := range closes {
		c[i] = priceCents(p)
	}
	lo, hi := c[0], c[0]
	widen := func(v int64) {
		lo, hi = min(lo, v), max(hi, v)
	}
	for _, v := range c {
		widen(v)
	}
	for _, r := range refs {
		widen(priceCents(r.Price))
	}
	h := int64(height - 2*pad)
	y := func(v int64) int {
		if hi == lo {
			return height / 2
		}
		return pad + int((hi-v)*h/(hi-lo))
	}
	last := len(c) - 1

	v := chartView{Width: width, Height: height, Trend: chartFlat}
	var b strings.Builder
	for i, cents := range c {
		if i == 0 {
			b.WriteByte('M')
		} else {
			b.WriteByte('L')
		}
		b.WriteString(strconv.Itoa(xs[i]))
		b.WriteByte(',')
		b.WriteString(strconv.Itoa(y(cents)))
		v.points = append(v.points, chartPoint{X: xs[i], Y: y(cents)})
	}
	v.Line = b.String()
	v.Area = v.Line + "L" + strconv.Itoa(xs[last]) + "," + strconv.Itoa(height) + "L" + strconv.Itoa(xs[0]) + "," + strconv.Itoa(height) + "Z"
	v.Last = chartPoint{X: xs[last], Y: y(c[last])}
	switch {
	case c[last] > c[0]:
		v.Trend = chartUp
	case c[last] < c[0]:
		v.Trend = chartDown
	}
	for _, r := range refs {
		v.Marks = append(v.Marks, chartMark{Y: y(priceCents(r.Price)), X2: width, Label: r.Label, Class: r.Class})
	}
	return v, true
}

// priceCents is a price as a whole number of cents. A Price always has two
// places, so nothing is lost.
func priceCents(p money.Price) int64 {
	return p.Decimal().Shift(money.CentPlaces).IntPart()
}

// The Strategies chart draws one line per strategy on the full chart's
// canvas, each as its change from its own first value in the range, so
// every line starts at 0%. Each line ends in its strategy's name, so the
// chart needs no legend and no color to tell the lines apart.

// lineSeries is one strategy's line: its points in date order.
type lineSeries struct {
	Name string
	// Total is true for the whole account's line, drawn heavier and in its
	// own stroke so it stands apart from the strategies'.
	Total  bool
	points []linePoint
}

// linePoint is one date's change from the line's first value, in basis
// points (1% is 100).
type linePoint struct {
	date time.Time
	bp   int64
	// value is the line's value in words, or "" for a line that shows only
	// its change; move is the change in words, or "" for bp as a percentage.
	value, move string
}

// lineView is one line drawn: its path and its end. Its name is on the page
// beside a sample of the line, not on the chart, where names collide.
type lineView struct {
	Name string
	Path string
	// Class picks the line's stroke, one of chartSeries.
	Class string
	Last  chartPoint
}

// linesView is a drawn Strategies chart, ready for a template.
type linesView struct {
	Width, Height int
	// Zero is the height of the 0% line.
	Zero  int
	Lines []lineView
	// Read is the points for the script to read out under a finger.
	Read string
	// Axis is what the width covers.
	Axis chartAxis
}

// ViewBox is the SVG viewBox attribute's value.
func (c linesView) ViewBox() string {
	return "0 0 " + strconv.Itoa(c.Width) + " " + strconv.Itoa(c.Height)
}

// chartSeries are the line classes, in turn; past the last they repeat.
var chartSeries = []string{"chart-series--1", "chart-series--2", "chart-series--3", "chart-series--4", "chart-series--5"}

// chartTotal is the whole account's line class.
const chartTotal = "chart-series--total"

// chartPlot is the lines chart's width without the pad that keeps the last
// dot inside.
const chartPlot = chartWidth - chartPad

// drawLinesOver is drawLines with each date placed by its time, for a range
// that starts at from (see timeAxis).
func drawLinesOver(lines []lineSeries, dates []time.Time, from time.Time, words func(time.Time) string) (linesView, bool) {
	xs, axis, ok := timeAxis(dates, from, chartPlot, words)
	if !ok {
		return linesView{}, false
	}
	return linesAt(lines, dates, xs, axis, words)
}

// drawLines draws the lines against dates, evenly spaced, the chart's x axis
// in order. A line missing a date is drawn straight across it. words says each date when
// the chart is read under a finger. It reports false when there are fewer than
// two dates or no line.
func drawLines(lines []lineSeries, dates []time.Time, words func(time.Time) string) (linesView, bool) {
	if len(dates) < 2 {
		return linesView{}, false
	}
	return linesAt(lines, dates, evenAxis(len(dates), chartPlot), chartAxis{From: words(dates[0]), To: words(dates[len(dates)-1])}, words)
}

// linesAt draws the lines with each of dates at its x in xs.
func linesAt(lines []lineSeries, dates []time.Time, xs []int, axis chartAxis, words func(time.Time) string) (linesView, bool) {
	if len(lines) == 0 {
		return linesView{}, false
	}
	lo, hi := int64(0), int64(0)
	for _, l := range lines {
		for _, p := range l.points {
			lo, hi = min(lo, p.bp), max(hi, p.bp)
		}
	}
	width, height, pad := chartWidth, chartHeight, chartPad
	h := int64(height - 2*pad)
	y := func(v int64) int {
		if hi == lo {
			return height / 2
		}
		return pad + int((hi-v)*h/(hi-lo))
	}
	index := make(map[time.Time]int, len(dates))
	for i, d := range dates {
		index[d] = i
	}
	x := func(d time.Time) int { return xs[index[d]] }

	v := linesView{Width: width, Height: height, Zero: y(0), Axis: axis}
	var read chartRead
	for _, d := range dates {
		read.X = append(read.X, x(d))
		read.When = append(read.When, words(d))
	}
	n := 0
	for _, l := range lines {
		var b strings.Builder
		rl := readLine{Name: l.Name, Y: make([]int, len(dates)), Move: make([]string, len(dates))}
		for j := range rl.Y {
			rl.Y[j] = noPoint
		}
		if l.Total {
			rl.Value = make([]string, len(dates))
		}
		for j, p := range l.points {
			rl.Y[index[p.date]], rl.Move[index[p.date]] = y(p.bp), p.move
			if p.move == "" {
				rl.Move[index[p.date]] = bpWords(p.bp)
			}
			if l.Total {
				rl.Value[index[p.date]] = p.value
			}
			if j == 0 {
				b.WriteByte('M')
			} else {
				b.WriteByte('L')
			}
			b.WriteString(strconv.Itoa(x(p.date)))
			b.WriteByte(',')
			b.WriteString(strconv.Itoa(y(p.bp)))
		}
		end := l.points[len(l.points)-1]
		class := chartTotal
		if !l.Total {
			class = chartSeries[n%len(chartSeries)]
			n++
		}
		rl.Class = class
		read.Lines = append(read.Lines, rl)
		v.Lines = append(v.Lines, lineView{Name: l.Name, Path: b.String(), Class: class,
			Last: chartPoint{X: x(end.date), Y: y(end.bp)}})
	}
	v.Read = read.String()
	return v, true
}
