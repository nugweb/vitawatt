package web

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/nugweb/vitawatt/internal/events"
)

func TestBatteryTrendResponsiveVariantsLegendAndEventList(t *testing.T) {
	h := newSimHarness(t)
	h.setupAdmin()
	cookie := h.loginCookie("admin", "correct horse battery")
	now := time.Now().UTC().Truncate(time.Second)
	seedRecentBMS(t, h, now)
	insertTrendEvent(t, h, events.CodeGridOutage, now.Add(-3*time.Hour), 90*time.Minute, nil)
	insertTrendEvent(t, h, events.CodeBatteryFull, now.Add(-2*time.Hour), 0, nil)

	rec := h.request(http.MethodGet, "http://example.test/battery", nil, cookie)
	if rec.Code != http.StatusOK {
		t.Fatalf("battery = %d body=%s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()

	for _, want := range []string{
		`class="chart chart--battery chart--narrow"`,
		`viewBox="0 0 320 250"`,
		`class="chart chart--battery chart--wide"`,
		`viewBox="0 0 720 300"`,
		`id="battery-trend-soc-narrow-title"`,
		`id="battery-trend-soc-title"`,
		`chart-grid--vertical`,
		`chart-axis-text--tick`,
		`class="trend-event-legend"`,
		`class="marker-icon"`,
		`chart-marker-shape--square`,
		`chart-marker-shape--circle`,
		"Grid outage", "Battery full",
		`class="event-stack"`,
		`class="event-item__head"`,
		`class="event-item__time"`,
		`class="event-item__sentence"`,
		`class="event-item__duration"`,
		`class="table-wrap event-table"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("battery page missing %q", want)
		}
	}
	for _, absent := range []string{"Battery low", "BMS alarm", "Cells out of balance"} {
		if strings.Contains(body, absent) {
			t.Errorf("legend should only show event types in range, found %q", absent)
		}
	}

	// The visible summary and alternative table are not duplicated with the
	// two SVG variants.
	socStart := strings.Index(body, `id="battery-trend-soc-heading"`)
	if socStart < 0 {
		t.Fatal("SOC chart card not found")
	}
	socRest := body[socStart:]
	socEnd := strings.Index(socRest, "</section>")
	if socEnd < 0 {
		t.Fatal("SOC chart card end not found")
	}
	socCard := socRest[:socEnd]
	if got := strings.Count(socCard, `class="chart-card__summary"`); got != 1 {
		t.Errorf("SOC card summaries = %d, want 1", got)
	}
	if got := strings.Count(socCard, "<details>"); got != 1 {
		t.Errorf("SOC card tables = %d, want 1", got)
	}

	// Health sentence appears once; the old duplicated bold label is gone.
	if got := strings.Count(body, "State of health is 98%"); got != 1 {
		t.Errorf("health sentence occurrences = %d, want 1", got)
	}
	if strings.Contains(body, "State of health:</strong>") {
		t.Error("health card still repeats the state-of-health label")
	}

	css := readAsset(t, "css/chart.css")
	for _, want := range []string{
		".chart--narrow", ".chart--wide",
		"min-width: 40rem", ".event-stack", ".event-table",
	} {
		if !strings.Contains(css, want) {
			t.Errorf("chart.css missing %q", want)
		}
	}
}

func TestBatteryPageIndonesianTermsAndConciseHealth(t *testing.T) {
	h := newSimHarness(t)
	admin := h.setupAdmin()
	if _, err := h.svc.UpdatePreferences(context.Background(), admin, "id", "UTC", time.Now(), "127.0.0.1"); err != nil {
		t.Fatal(err)
	}
	cookie := h.loginCookie("admin", "correct horse battery")
	now := time.Now().UTC().Truncate(time.Second)
	seedRecentBMS(t, h, now)
	body := h.request(http.MethodGet, "http://example.test/battery", nil, cookie).Body.String()

	for _, want := range []string{
		"dari sistem manajemen baterai (BMS)",
		"Sumber: data dari sistem manajemen baterai (BMS).",
		"Tegangan paket",
		`<span class="stat-row__label">Penyeimbang</span>`,
		"Kesehatan baterai 98%",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("Indonesian battery page missing %q", want)
		}
	}
	for _, absent := range []string{
		"battery management system", "baterai management system",
		"Kesehatan baterai:</strong>", "Tegangan pack", ">Balancer<",
	} {
		if strings.Contains(body, absent) {
			t.Errorf("Indonesian battery page contains old wording %q", absent)
		}
	}
}
