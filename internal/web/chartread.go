package web

import (
	"encoding/json"
	"net/http"

	"github.com/shopspring/decimal"

	"github.com/alexherrero/sherwood/internal/money"
)

// Touching a chart reads the point under the finger. The page carries what to
// say for every point, worked out here in exact decimals, so the script only
// finds the nearest one and never does money maths.

// chartRead is a chart's points for the script, as JSON in the page: where
// each point is across the canvas, when it was, and each line's height and
// words there.
type chartRead struct {
	X     []int      `json:"x"`
	When  []string   `json:"t"`
	Lines []readLine `json:"l"`
}

// readLine is one line's points. A point the line has no value for has the
// height noPoint and no words.
type readLine struct {
	Name string `json:"n,omitempty"`
	// Class is the line's stroke, so the mark on it takes its color.
	Class string `json:"c,omitempty"`
	Y     []int  `json:"y"`
	// Value is what the line was worth, and Move its change since the start
	// of the range.
	Value []string `json:"v,omitempty"`
	Move  []string `json:"p"`
}

const noPoint = -1

// String is the points as JSON, for the page's data-read attribute.
func (c chartRead) String() string {
	b, err := json.Marshal(c)
	if err != nil {
		return "" // whole numbers and text always marshal
	}
	return string(b)
}

// read fills the points of a chart of one line: when each close was, what it
// is in words, and its change since the first.
func (c *chartView) read(when, values, moves []string) {
	x, y := make([]int, len(c.points)), make([]int, len(c.points))
	for i, p := range c.points {
		x[i], y[i] = p.X, p.Y
	}
	c.Read = chartRead{X: x, When: when, Lines: []readLine{{Y: y, Value: values, Move: moves}}}.String()
}

// bpWords is a change in basis points as a signed percentage to one place.
func bpWords(bp int64) string {
	p := decimal.New(bp, -2).Round(1)
	switch {
	case p.IsPositive():
		return "+" + p.StringFixed(1) + "%"
	case p.IsNegative():
		return minus + p.Abs().StringFixed(1) + "%"
	}
	return "0.0%"
}

// moveWords is a change in dollars, such as "+$3.20". A short range reads its
// moves so: over a day a percentage is mostly 0.0%.
func moveWords(value, base money.Money) string {
	g := value.Sub(base).RoundCents()
	if g.IsPositive() {
		return "+" + cents(g)
	}
	return cents(g)
}

// rangeCookie keeps the range you last picked on any chart, so the next page
// opens on it. The script sets it; it holds one of the ranges' keys and
// nothing else.
const rangeCookie = "range"

// askedRange is the range the address asks for, else the one last picked, and
// "" for neither.
func askedRange(r *http.Request) string {
	if k := r.URL.Query().Get("range"); k != "" {
		return k
	}
	if c, err := r.Cookie(rangeCookie); err == nil {
		return c.Value
	}
	return ""
}
