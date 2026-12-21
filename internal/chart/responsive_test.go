package chart_test

import (
	"strings"
	"testing"
	"time"

	"github.com/nugweb/vitawatt/internal/chart"
)

func TestResponsiveVariantsUseTheirOwnCoordinateSystem(t *testing.T) {
	start := time.Date(2026, 12, 20, 6, 0, 0, 0, time.UTC)
	end := start.Add(24 * time.Hour)
	base := chart.Options{
		ID: "trend-soc", Title: "SOC", Description: "Summary", Class: "battery",
		Series: []chart.Series{{
			Label: "SOC", Class: "soc",
			Points: []chart.Point{
				{At: start, Value: 80, Valid: true},
				{At: end, Value: 50, Valid: true},
			},
		}},
		Axes:  []chart.Axis{{Label: "SOC (%)", Min: 0, Max: 100}},
		Start: start, End: end,
		TimeTicks: []chart.TimeTick{
			{At: start.Add(6 * time.Hour), Label: "12:00"},
			{At: start.Add(12 * time.Hour), Label: "00:00", Sub: "Dec 21"},
		},
	}
	narrow := base
	narrow.Variant = "narrow"
	narrow.ID = "trend-soc-narrow"
	narrowSVG := chart.Render(narrow)
	wide := base
	wide.Variant = "wide"
	wideSVG := chart.Render(wide)

	for _, want := range []string{
		`class="chart chart--battery chart--narrow"`,
		`viewBox="0 0 320 250"`,
		`aria-labelledby="trend-soc-narrow-title trend-soc-narrow-desc"`,
		`chart-grid chart-grid--vertical`,
		`chart-axis-text--tick`,
		`chart-axis-text--sub`,
		`>Dec 21</text>`,
	} {
		if !strings.Contains(narrowSVG, want) {
			t.Errorf("narrow SVG missing %q", want)
		}
	}
	for _, want := range []string{
		`class="chart chart--battery chart--wide"`,
		`viewBox="0 0 720 300"`,
		`aria-labelledby="trend-soc-title trend-soc-desc"`,
	} {
		if !strings.Contains(wideSVG, want) {
			t.Errorf("wide SVG missing %q", want)
		}
	}
	if strings.Contains(narrowSVG, `viewBox="0 0 720 300"`) || strings.Contains(wideSVG, `viewBox="0 0 320 250"`) {
		t.Error("variants must not share one coordinate system")
	}
}

func TestMarkerIconMatchesChartShapeClasses(t *testing.T) {
	svg := chart.Render(chart.Options{
		ID: "trend-marker", Title: "Markers", Description: "Marker test",
		Series: []chart.Series{{Label: "SOC", Class: "soc", Points: []chart.Point{
			{At: time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC), Value: 50, Valid: true},
		}}},
		Axes:    []chart.Axis{{Label: "SOC (%)"}},
		Markers: []chart.Marker{{At: time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC), Label: "Full", Class: "battery_full", Shape: "diamond"}},
		Start:   time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC),
		End:     time.Date(2026, 12, 20, 1, 0, 0, 0, time.UTC),
	})
	icon := chart.MarkerIcon("diamond", "battery_full")
	for _, want := range []string{
		`class="chart-marker chart-marker--battery_full chart-marker-shape--diamond"`,
		`<polygon`,
		`aria-hidden="true"`,
	} {
		if !strings.Contains(icon, want) {
			t.Errorf("marker icon missing %q: %s", want, icon)
		}
	}
	for _, want := range []string{
		`chart-marker chart-marker--battery_full chart-marker-shape--diamond`,
	} {
		if !strings.Contains(svg, want) {
			t.Errorf("chart marker missing shared classes %q", want)
		}
	}
}
