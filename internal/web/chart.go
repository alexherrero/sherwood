package web

import (
	"strconv"
	"strings"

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
