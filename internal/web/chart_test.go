package web

import (
	"strconv"
	"strings"
	"testing"

	"github.com/alexherrero/sherwood/internal/money"
)

// Every price below is made up.

func closesOf(t *testing.T, ss ...string) []money.Price {
	t.Helper()
	out := make([]money.Price, len(ss))
	for i, s := range ss {
		out[i] = money.MustParsePrice(s)
	}
	return out
}

func TestTheChartHasOnePointPerClose(t *testing.T) {
	c, ok := drawChart(closesOf(t, "10.00", "12.00", "11.00", "14.00", "13.00"), nil)
	if !ok {
		t.Fatal("five closes were not enough to draw")
	}
	if got := strings.Count(c.Line, "M") + strings.Count(c.Line, "L"); got != 5 {
		t.Errorf("the line %q has %d points, want 5", c.Line, got)
	}
	// The first close is at the left edge, the last at the right, the highest
	// at the top padding and the lowest at the bottom padding.
	if want := "M0," + strconv.Itoa(chartHeight-chartPad); !strings.HasPrefix(c.Line, want) {
		t.Errorf("the line %q does not start at %s", c.Line, want)
	}
	if !strings.Contains(c.Line, "L750,"+strconv.Itoa(chartPad)) {
		t.Errorf("the line %q does not put the high of 14.00 at the top", c.Line)
	}
	if c.Last.X != chartWidth {
		t.Errorf("the last close is at x=%d, want the right edge %d", c.Last.X, chartWidth)
	}
	if c.Trend != chartUp {
		t.Errorf("trend %q, want up: 13.00 ended above 10.00", c.Trend)
	}
	if !strings.HasPrefix(c.Area, c.Line) || !strings.HasSuffix(c.Area, "Z") {
		t.Errorf("the area %q does not close the line along the bottom", c.Area)
	}
	if c.ViewBox() != "0 0 1000 320" {
		t.Errorf("viewBox %q", c.ViewBox())
	}
}

func TestAFlatChartIsALevelLine(t *testing.T) {
	c, ok := drawChart(closesOf(t, "20.00", "20.00", "20.00"), nil)
	if !ok {
		t.Fatal("three closes were not enough to draw")
	}
	mid := strconv.Itoa(chartHeight / 2)
	if want := "M0," + mid + "L500," + mid + "L1000," + mid; c.Line != want {
		t.Errorf("line %q, want %q", c.Line, want)
	}
	if c.Trend != chartFlat {
		t.Errorf("trend %q, want flat", c.Trend)
	}
}

func TestAFallingChartTrendsDown(t *testing.T) {
	c, _ := drawChart(closesOf(t, "30.00", "29.99"), nil)
	if c.Trend != chartDown {
		t.Errorf("trend %q, want down", c.Trend)
	}
}

func TestTheChartRangeTakesInItsMarks(t *testing.T) {
	// The stop at 8.00 is below every close, so it sets the bottom and the
	// lowest close sits above it.
	c, _ := drawChart(closesOf(t, "10.00", "12.00"), []chartRef{
		{Price: money.MustParsePrice("8.00"), Label: "Stop $8.00", Class: "chart-ref--stop"},
		{Price: money.MustParsePrice("11.00"), Label: "Avg cost $11.00", Class: "chart-ref--cost"},
	})
	if len(c.Marks) != 2 {
		t.Fatalf("%d marks, want 2", len(c.Marks))
	}
	stop, cost := c.Marks[0], c.Marks[1]
	if stop.Y != chartHeight-chartPad {
		t.Errorf("the stop is at y=%d, want the bottom padding %d", stop.Y, chartHeight-chartPad)
	}
	if stop.Label != "Stop $8.00" || stop.Class != "chart-ref--stop" {
		t.Errorf("stop mark %+v", stop)
	}
	// 11.00 is three quarters of the way up from 8.00 to 12.00.
	if want := chartPad + (chartHeight-2*chartPad)/4; cost.Y != want {
		t.Errorf("the average cost is at y=%d, want %d", cost.Y, want)
	}
	if want := "M0," + strconv.Itoa(chartPad+(chartHeight-2*chartPad)/2); !strings.HasPrefix(c.Line, want) {
		t.Errorf("the line %q does not start halfway up, at %s", c.Line, want)
	}
}

func TestOneCloseIsNotEnoughToDraw(t *testing.T) {
	for _, closes := range [][]money.Price{nil, closesOf(t, "10.00")} {
		if _, ok := drawChart(closes, nil); ok {
			t.Errorf("%d closes drew a chart", len(closes))
		}
		if _, ok := drawSparkline(closes); ok {
			t.Errorf("%d closes drew a sparkline", len(closes))
		}
	}
}

func TestASparklineIsSmallWithNoMarks(t *testing.T) {
	c, ok := drawSparkline(closesOf(t, "5.00", "6.00", "5.50"))
	if !ok {
		t.Fatal("three closes were not enough to draw")
	}
	if c.Width != sparkWidth || c.Height != sparkHeight || c.Last.X != sparkWidth || len(c.Marks) != 0 {
		t.Errorf("sparkline %+v", c)
	}
}

func TestCloseMarksDoNotShareALabelLine(t *testing.T) {
	c, _ := drawChart(closesOf(t, "10.00", "20.00"), []chartRef{
		{Price: money.MustParsePrice("12.00"), Label: "Avg cost $12.00"},
		{Price: money.MustParsePrice("11.80"), Label: "Stop $11.80"},
	})
	cost, stop := c.Marks[0], c.Marks[1]
	if cost.LabelY >= cost.Y {
		t.Errorf("the first label is at y=%d, want above its line at y=%d", cost.LabelY, cost.Y)
	}
	if stop.LabelY <= stop.Y {
		t.Errorf("the second label is at y=%d, want below its line at y=%d, clear of the first", stop.LabelY, stop.Y)
	}
}
