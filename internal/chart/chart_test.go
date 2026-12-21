package chart_test

import (
	"strings"
	"testing"
	"time"

	"github.com/nugweb/vitawatt/internal/chart"
)

func TestChartSplitsAtMissingDataGap(t *testing.T) {
	start := time.Date(2026, 12, 21, 0, 0, 0, 0, time.UTC)
	points := []chart.Point{
		{At: start, Value: 100, Valid: true},
		{At: start.Add(time.Hour), Value: 200, Valid: true},
		{At: start.Add(2 * time.Hour), Valid: false},
		{At: start.Add(3 * time.Hour), Value: 300, Valid: true},
		{At: start.Add(4 * time.Hour), Value: 400, Valid: true},
	}
	svg := chart.Render(chart.Options{
		ID: "solar", Title: "Solar", Description: "Solar production", Kind: "line", Points: points,
	})
	if got := strings.Count(svg, `<polyline class="chart-line"`); got != 2 {
		t.Errorf("polyline segments = %d, want 2 (gap must split the line)", got)
	}
	if !strings.Contains(svg, `role="img"`) || !strings.Contains(svg, `<title id="solar-title">Solar</title>`) || !strings.Contains(svg, `<desc id="solar-desc">Solar production</desc>`) {
		t.Error("chart must have role=img, title and description")
	}
	if strings.Contains(svg, "NaN") || strings.Contains(svg, "Inf") {
		t.Errorf("invalid coordinates in SVG: %s", svg)
	}
}

func TestBarChartSkipsGapsAndHasEmptyState(t *testing.T) {
	start := time.Date(2026, 12, 21, 0, 0, 0, 0, time.UTC)
	svg := chart.Render(chart.Options{
		ID: "grid", Title: "Grid <outage>", Description: "Outage & seconds", Kind: "bar",
		Points: []chart.Point{
			{At: start, Value: 10, Valid: true},
			{At: start.Add(time.Hour), Valid: false},
			{At: start.Add(2 * time.Hour), Value: 20, Valid: true},
		},
	})
	if got := strings.Count(svg, `<rect class="chart-bar"`); got != 2 {
		t.Errorf("bars = %d, want 2", got)
	}
	if strings.Contains(svg, "<outage>") || !strings.Contains(svg, "&lt;outage&gt;") {
		t.Error("chart text must be escaped")
	}
	empty := chart.Render(chart.Options{ID: "empty", Title: "Empty", Description: "No data", EmptyText: "No data in this range."})
	if !strings.Contains(empty, "No data in this range.") || strings.Contains(empty, "chart-line") {
		t.Errorf("empty chart = %s", empty)
	}
}
