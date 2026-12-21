package chart_test

import (
	"strings"
	"testing"
	"time"

	"github.com/nugweb/vitawatt/internal/chart"
)

func TestMultiSeriesThresholdBandAndMarker(t *testing.T) {
	start := time.Date(2026, 12, 21, 0, 0, 0, 0, time.UTC)
	end := start.Add(6 * time.Hour)
	points := func(offset float64) []chart.Point {
		return []chart.Point{
			{At: start, Value: 20 + offset, Valid: true},
			{At: start.Add(3 * time.Hour), Value: 25 + offset, Valid: true},
			{At: end, Value: 30 + offset, Valid: true},
		}
	}
	svg := chart.Render(chart.Options{
		ID: "trend-temp", Title: "Temperature <test>", Description: "Summary & notes", Class: "temp",
		Series: []chart.Series{
			{Label: "A", Class: "temp-mosfet", Points: points(0)},
			{Label: "B", Class: "temp-balancer", Points: points(5), Dash: "dashed"},
		},
		Axes:       []chart.Axis{{Label: "Temperature (°C)", Format: func(v float64) string { return "x" }, Min: 0, Max: 60}},
		Thresholds: []chart.Threshold{{Value: 55, Label: "55 °C", Class: "danger"}},
		Bands:      []chart.Band{{From: start.Add(time.Hour), To: start.Add(2 * time.Hour), Label: "Hot <period>", Class: "high_temp"}},
		Markers:    []chart.Marker{{At: start.Add(90 * time.Minute), Label: "Full & ready", Class: "battery_full", Shape: "triangle"}},
		Start:      start, End: end,
	})
	for _, want := range []string{
		`role="img"`, `aria-labelledby="trend-temp-title trend-temp-desc"`,
		`<title id="trend-temp-title">Temperature &lt;test&gt;</title>`,
		`chart-line--temp-mosfet`, `chart-line--temp-balancer`, `chart-line--dashed`,
		`chart-axis-label chart-axis-label--0`, `Temperature (°C)`,
		`chart-threshold chart-threshold--danger`, `55 °C`,
		`chart-band chart-band--high_temp`, `Hot &lt;period&gt;`,
		`chart-marker chart-marker--battery_full chart-marker-shape--triangle`,
		`Full &amp; ready`,
	} {
		if !strings.Contains(svg, want) {
			t.Errorf("multi-series SVG missing %q", want)
		}
	}
	if strings.Contains(svg, "<test>") || strings.Contains(svg, "NaN") || strings.Contains(svg, "Inf") {
		t.Errorf("unsafe or invalid SVG output: %s", svg)
	}
	if got := strings.Count(svg, `class="chart-line chart-line--temp`); got != 2 {
		t.Errorf("series lines = %d, want 2", got)
	}
}

func TestSignedSeriesHasZeroLineAndShapeDistinctAreas(t *testing.T) {
	start := time.Date(2026, 12, 21, 0, 0, 0, 0, time.UTC)
	points := []chart.Point{
		{At: start, Value: -100, Valid: true},
		{At: start.Add(time.Hour), Value: 200, Valid: true},
		{At: start.Add(2 * time.Hour), Value: -50, Valid: true},
	}
	svg := chart.Render(chart.Options{
		ID: "trend-power", Title: "Power", Description: "Signed", Class: "power",
		Series: []chart.Series{{Label: "Power", Class: "power", Points: points, Fill: true, Dash: "dashed"}},
		Axes:   []chart.Axis{{Label: "Power (W)", Format: func(v float64) string { return "0" }, Symmetric: true}},
		Start:  start, End: start.Add(2 * time.Hour),
	})
	for _, want := range []string{
		`class="chart-zero"`, `class="chart-area chart-area--charge`, `class="chart-area chart-area--discharge`,
		`fill="url(#trend-power-discharge)"`, `<pattern id="trend-power-discharge"`,
		`chart-hatch-line`, `chart-line--power chart-line--dashed`,
	} {
		if !strings.Contains(svg, want) {
			t.Errorf("signed chart missing %q", want)
		}
	}
	empty := chart.Render(chart.Options{
		ID: "empty-multi", Title: "Empty", Description: "No data", EmptyText: "No data",
		Series: []chart.Series{{Label: "A", Points: []chart.Point{{At: start, Valid: false}}}},
		Axes:   []chart.Axis{{Label: "x"}},
	})
	if !strings.Contains(empty, "No data") || strings.Contains(empty, "chart-line") {
		t.Errorf("empty multi-series chart = %s", empty)
	}
}
