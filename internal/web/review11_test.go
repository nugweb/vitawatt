package web

import (
	"net/http"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/nugweb/vitawatt/internal/metric"
)

// TestReview11ChartDataTableMarkup checks that every "Show data table" wrapper
// is a keyboard-scrollable region with an accessible name, and that the time
// column uses a row header for the sticky column styling.
func TestReview11ChartDataTableMarkup(t *testing.T) {
	h := newSimHarness(t)
	h.setupAdmin()
	cookie := h.loginCookie("admin", "correct horse battery")
	now := time.Now().UTC().Truncate(time.Second)
	seedRecentBMS(t, h, now)
	for _, at := range []time.Time{now.Add(-45 * time.Minute), now.Add(-10 * time.Minute)} {
		insertSample(t, h.db, at, metric.Inverter, map[metric.ID]float64{
			metric.PVPower: 300, metric.OutputPower: 120, metric.GridPresent: 1, metric.InvBattSOC: 60,
		})
	}

	pages := map[string]string{
		"/battery":          h.request(http.MethodGet, "http://example.test/battery", nil, cookie).Body.String(),
		"/history?range=1h": h.request(http.MethodGet, "http://example.test/history?range=1h", nil, cookie).Body.String(),
	}
	wrapRe := regexp.MustCompile(`<div class="table-wrap table-wrap--data"([^>]*)>`)
	for name, body := range pages {
		wraps := wrapRe.FindAllStringSubmatch(body, -1)
		if len(wraps) == 0 {
			t.Fatalf("%s: no data table wrappers found", name)
		}
		summaries := strings.Count(body, `<summary>Show data table</summary>`)
		if len(wraps) != summaries {
			t.Errorf("%s: %d data table wrappers for %d data table summaries", name, len(wraps), summaries)
		}
		for i, m := range wraps {
			attrs := m[1]
			for _, want := range []string{
				`tabindex="0"`, `role="region"`, `aria-label="Data table for `,
			} {
				if !strings.Contains(attrs, want) {
					t.Errorf("%s wrapper %d missing %s: %s", name, i, want, attrs)
				}
			}
		}
		// Every data table row starts with a row header for the time column.
		for _, card := range strings.Split(body, `<details>`)[1:] {
			table := card
			if end := strings.Index(table, "</details>"); end >= 0 {
				table = table[:end]
			}
			if !strings.Contains(table, `<th scope="row">`) {
				t.Errorf("%s data table has no row header time cell", name)
			}
			if regexp.MustCompile(`<tr>\s*<td>`).MatchString(table) {
				t.Errorf("%s data table starts a row with a plain cell instead of a row header", name)
			}
		}
	}
}
