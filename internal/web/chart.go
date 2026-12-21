package web

import (
	"slices"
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

// chartMark is a chartRef placed on the canvas: a line across it at Y, and
// its label ending at LabelX, just above the line or, near the top, below it.
type chartMark struct {
	Y      int
	X2     int
	LabelX int
	LabelY int
	Label  string
	Class  string
}

// markLabelGap is how far a mark's label sits from its line, in SVG units.
const markLabelGap = 10

// markLabelHeight is room for a label above its line; a line nearer the top
// than this has its label below it.
const markLabelHeight = 40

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
	return draw(closes, refs, chartWidth, chartHeight, chartPad)
}

// drawSparkline draws the closes, oldest first, small and with no marks.
func drawSparkline(closes []money.Price) (chartView, bool) {
	return draw(closes, nil, sparkWidth, sparkHeight, sparkPad)
}

func draw(closes []money.Price, refs []chartRef, width, height, pad int) (chartView, bool) {
	if len(closes) < 2 {
		return chartView{}, false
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
	x := func(i int) int { return i * width / last }

	v := chartView{Width: width, Height: height, Trend: chartFlat}
	var b strings.Builder
	for i, cents := range c {
		if i == 0 {
			b.WriteByte('M')
		} else {
			b.WriteByte('L')
		}
		b.WriteString(strconv.Itoa(x(i)))
		b.WriteByte(',')
		b.WriteString(strconv.Itoa(y(cents)))
	}
	v.Line = b.String()
	v.Area = v.Line + "L" + strconv.Itoa(width) + "," + strconv.Itoa(height) + "L0," + strconv.Itoa(height) + "Z"
	v.Last = chartPoint{X: x(last), Y: y(c[last])}
	switch {
	case c[last] > c[0]:
		v.Trend = chartUp
	case c[last] < c[0]:
		v.Trend = chartDown
	}
	for _, r := range refs {
		my := y(priceCents(r.Price))
		ly := my - markLabelGap
		if my < markLabelHeight {
			ly = my + markLabelHeight - markLabelGap
		}
		// A label that would overlap one already placed goes below its line.
		for _, m := range v.Marks {
			if abs(ly-m.LabelY) < markLabelHeight-markLabelGap {
				ly = my + markLabelHeight - markLabelGap
			}
		}
		v.Marks = append(v.Marks, chartMark{Y: my, X2: width, LabelX: width - pad/2, LabelY: ly, Label: r.Label, Class: r.Class})
	}
	return v, true
}

func abs(n int) int {
	if n < 0 {
		return -n
	}
	return n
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
}

// lineView is one line drawn: its path, its end and its name's place.
type lineView struct {
	Name string
	Path string
	// Class picks the line's stroke, one of chartSeries.
	Class          string
	Last           chartPoint
	LabelX, LabelY int
}

// linesView is a drawn Strategies chart, ready for a template.
type linesView struct {
	Width, Height int
	// Zero is the height of the 0% line.
	Zero  int
	Lines []lineView
}

// ViewBox is the SVG viewBox attribute's value.
func (c linesView) ViewBox() string {
	return "0 0 " + strconv.Itoa(c.Width) + " " + strconv.Itoa(c.Height)
}

// chartSeries are the line classes, in turn; past the last they repeat.
var chartSeries = []string{"chart-series--1", "chart-series--2", "chart-series--3", "chart-series--4", "chart-series--5"}

// chartTotal is the whole account's line class.
const chartTotal = "chart-series--total"

// lineLabelRoom is the room kept at the right for the names, in SVG units:
// about sixteen characters at the names' size.
const lineLabelRoom = 340

// drawLines draws the lines against dates, the chart's x axis in order. A
// line missing a date is drawn straight across it. It reports false when
// there are fewer than two dates or no line.
func drawLines(lines []lineSeries, dates []time.Time) (linesView, bool) {
	if len(dates) < 2 || len(lines) == 0 {
		return linesView{}, false
	}
	lo, hi := int64(0), int64(0)
	for _, l := range lines {
		for _, p := range l.points {
			lo, hi = min(lo, p.bp), max(hi, p.bp)
		}
	}
	width, height, pad := chartWidth, chartHeight, chartPad
	plot := int64(width - lineLabelRoom)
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
	last := int64(len(dates) - 1)
	x := func(d time.Time) int { return int(int64(index[d]) * plot / last) }

	v := linesView{Width: width, Height: height, Zero: y(0)}
	n := 0
	for _, l := range lines {
		var b strings.Builder
		for j, p := range l.points {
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
		lv := lineView{Name: l.Name, Path: b.String(), Class: class, Last: chartPoint{X: x(end.date), Y: y(end.bp)}}
		lv.LabelX = lv.Last.X + markLabelGap
		lv.LabelY = lv.Last.Y + markLabelGap
		v.Lines = append(v.Lines, lv)
	}
	spreadLabels(v.Lines, height)
	return v, true
}

// spreadLabels moves the names apart so no two overlap, keeping each as
// near its line's end as it can, and inside the canvas.
func spreadLabels(lines []lineView, height int) {
	gap := markLabelHeight - markLabelGap
	order := make([]int, len(lines))
	for i := range order {
		order[i] = i
	}
	slices.SortStableFunc(order, func(a, b int) int { return lines[a].LabelY - lines[b].LabelY })
	floor := gap
	for _, i := range order {
		lines[i].LabelY = max(lines[i].LabelY, floor)
		floor = lines[i].LabelY + gap
	}
	// Names pushed past the bottom move back up together, but never past
	// the top: with more names than fit, the lowest overlap instead.
	ceiling := height - markLabelGap
	for k := len(order) - 1; k >= 0; k-- {
		i := order[k]
		lines[i].LabelY = max(min(lines[i].LabelY, ceiling), gap)
		ceiling = lines[i].LabelY - gap
	}
}
