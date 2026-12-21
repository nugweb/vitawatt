package web

import (
	"context"
	"net/http"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/nugweb/vitawatt/internal/auth"
	"github.com/nugweb/vitawatt/internal/events"
	"github.com/nugweb/vitawatt/internal/history"
	"github.com/nugweb/vitawatt/internal/i18n"
	"github.com/nugweb/vitawatt/internal/metric"
)

func trendPoint(at time.Time, v float64) history.TrendPoint {
	return history.TrendPoint{At: at, Value: v, Min: v, Max: v, MaxAt: at, MinAt: at, Count: 1, Valid: true}
}

func TestBatteryTrendSummarySentencesEnAndID(t *testing.T) {
	start := time.Date(2026, 12, 21, 8, 0, 0, 0, time.UTC)
	end := start.Add(6*time.Hour + 10*time.Minute)
	cases := []struct {
		lang string
		want []string
	}{
		{"en", []string{"Battery charge fell from 84% to 52% over 6 hours 10 minutes", "about 5.2% per hour"}},
		{"id", []string{"Isi baterai turun dari 84% menjadi 52% dalam 6 jam 10 menit", "sekitar 5,2% per jam"}},
	}
	for _, tc := range cases {
		l := i18n.MustDefault().For(tc.lang, time.UTC)
		pts := []history.TrendPoint{trendPoint(start, 84), trendPoint(end, 52)}
		text := socSummary(l, pts, start, end)
		for _, want := range tc.want {
			if !strings.Contains(text, want) {
				t.Errorf("%s SOC down summary %q missing %q", tc.lang, text, want)
			}
		}
	}
	en := i18n.MustDefault().For("en", time.UTC)
	id := i18n.MustDefault().For("id", time.UTC)
	up := socSummary(en, []history.TrendPoint{trendPoint(start, 52), trendPoint(end, 84)}, start, end)
	if !strings.Contains(up, "rose from 52% to 84%") {
		t.Errorf("SOC up summary = %q", up)
	}
	upID := socSummary(id, []history.TrendPoint{trendPoint(start, 52), trendPoint(end, 84)}, start, end)
	if !strings.Contains(upID, "naik dari 52% menjadi 84%") {
		t.Errorf("SOC up summary id = %q", upID)
	}
	flat := socSummary(en, []history.TrendPoint{trendPoint(start, 52), trendPoint(end, 52)}, start, end)
	if !strings.Contains(flat, "did not change at 52%") {
		t.Errorf("SOC flat summary = %q", flat)
	}
	flatID := socSummary(id, []history.TrendPoint{trendPoint(start, 52), trendPoint(end, 52)}, start, end)
	if !strings.Contains(flatID, "tidak berubah di 52%") {
		t.Errorf("SOC flat summary id = %q", flatID)
	}

	vPtsDown := []history.TrendPoint{trendPoint(start, 27.2), trendPoint(end, 25.4)}
	if got := voltageSummary(en, vPtsDown, start, end); !strings.Contains(got, "Pack voltage fell from 27.2 V to 25.4 V") {
		t.Errorf("voltage down summary = %q", got)
	}
	if got := voltageSummary(id, vPtsDown, start, end); !strings.Contains(got, "Tegangan pack turun dari 27,2 V menjadi 25,4 V") {
		t.Errorf("voltage down summary id = %q", got)
	}
	if got := voltageSummary(en, []history.TrendPoint{trendPoint(start, 25.4), trendPoint(end, 27.2)}, start, end); !strings.Contains(got, "rose from 25.4 V to 27.2 V") {
		t.Errorf("voltage up summary = %q", got)
	}
	if got := voltageSummary(en, []history.TrendPoint{trendPoint(start, 25.4), trendPoint(end, 25.4)}, start, end); !strings.Contains(got, "did not change at 25.4 V") {
		t.Errorf("voltage flat summary = %q", got)
	}

	tempPts := []history.TrendPoint{{At: start, Value: 30, Min: 28, Max: 34, MaxAt: start.Add(2 * time.Hour), Count: 5, Valid: true}}
	if got := tempSummary(en, []history.TrendSeries{{Metric: metric.BMSTempMOSFET, Points: tempPts}}, 55); !strings.Contains(got, "Highest temperature 34 °C at 10:00 AM, below the 55 °C limit.") {
		t.Errorf("temp below summary = %q", got)
	}
	tempHot := []history.TrendPoint{{At: start, Value: 30, Min: 28, Max: 58, MaxAt: start.Add(2 * time.Hour), Count: 5, Valid: true}}
	if got := tempSummary(id, []history.TrendSeries{{Metric: metric.BMSTempMOSFET, Points: tempHot}}, 55); !strings.Contains(got, "Suhu tertinggi 58 °C pada 10.00, di atas batas 55 °C.") {
		t.Errorf("temp above summary id = %q", got)
	}
	cellBalanced := []history.TrendPoint{{At: start, Value: 0.010, Min: 0.005, Max: 0.012, MaxAt: start.Add(time.Hour), Count: 3, Valid: true}}
	if got := cellsSummary(en, history.TrendSeries{Metric: metric.BMSCellDelta, Points: cellBalanced}, 0.1); !strings.Contains(got, "Largest cell difference 12 mV, cells are balanced.") {
		t.Errorf("cells balanced summary = %q", got)
	}
	cellBad := []history.TrendPoint{{At: start, Value: 0.08, Min: 0.05, Max: 0.13, MaxAt: start.Add(time.Hour), Count: 3, Valid: true}}
	if got := cellsSummary(id, history.TrendSeries{Metric: metric.BMSCellDelta, Points: cellBad}, 0.1); !strings.Contains(got, "Selisih sel paling besar 130 mV pada 09.00, di atas batas 100 mV; sel tidak seimbang.") {
		t.Errorf("cells imbalanced summary id = %q", got)
	}
	idFlat := buildHealthTrendItem(id, "battery-trend-soh", "Kesehatan baterai",
		history.TrendSeries{Metric: metric.BMSSOH, Points: []history.TrendPoint{trendPoint(start, 98), trendPoint(start.Add(7*24*time.Hour), 98)}},
		7*24*time.Hour, start, start.Add(7*24*time.Hour), 0.05, func(v float64) string { return id.Quantity(v, 0, "%") })
	if idFlat == nil || !strings.Contains(idFlat.Summary, "tidak berubah di 98%") || idFlat.HasSVG {
		t.Errorf("id stable health = %+v", idFlat)
	}
	enPower := powerSummary(en,
		history.TrendSeries{Metric: metric.BMSCurrent, Points: []history.TrendPoint{trendPoint(start, 10), trendPoint(end, -5)}},
		history.TrendSeries{Metric: metric.BMSPower, Points: []history.TrendPoint{trendPoint(start, 250), trendPoint(end, -120)}},
		true, true, start, end)
	if !strings.Contains(enPower, "charged up to 10.0 A (250 W)") || !strings.Contains(enPower, "discharged up to 5.0 A (120 W)") {
		t.Errorf("power summary = %q", enPower)
	}
	idPower := powerSummary(id,
		history.TrendSeries{Metric: metric.BMSCurrent, Points: []history.TrendPoint{trendPoint(start, -5)}},
		history.TrendSeries{}, true, false, start, end)
	if !strings.Contains(idPower, "hanya terpakai") || !strings.Contains(idPower, "5,0 A") {
		t.Errorf("power single summary id = %q", idPower)
	}
	for _, lang := range []string{"en", "id"} {
		b := i18n.MustDefault()
		for _, key := range []string{
			"battery.trend.soc.up", "battery.trend.soc.down", "battery.trend.soc.flat",
			"battery.trend.voltage.up", "battery.trend.voltage.down", "battery.trend.voltage.flat",
			"battery.trend.temp.below", "battery.trend.temp.above",
			"battery.trend.cells.balanced", "battery.trend.cells.imbalanced",
			"battery.trend.soh.flat", "battery.trend.cycles.flat",
		} {
			if strings.ContainsRune(b.T(lang, key, "from", "a", "to", "b", "duration", "d", "rate", "r", "value", "v", "min", "m", "max", "M", "temp", "t", "time", "T", "limit", "L"), '—') {
				t.Errorf("%s/%s contains an em dash", lang, key)
			}
		}
	}
}

func TestBatteryTrendEventMarkerMapping(t *testing.T) {
	required := []string{
		events.CodeGridOutage, events.CodeBatteryLow, events.CodeBatteryCritical,
		events.CodeBatteryFull, events.CodeCellImbalance, events.CodeHighTemp,
		events.CodeDeviceDisconnected, events.CodeBMSProtection,
	}
	shapes := map[string]string{}
	for code, spec := range eventMarkerSpecs {
		if spec.Class == "" || spec.Shape == "" || spec.Icon == "" || len(spec.Charts) == 0 {
			t.Errorf("%s has incomplete marker spec: %+v", code, spec)
		}
		if other, dup := shapes[spec.Shape]; dup {
			t.Errorf("%s and %s reuse marker shape %q", code, other, spec.Shape)
		}
		shapes[spec.Shape] = code
	}
	for _, code := range required {
		if _, ok := eventMarkerSpecs[code]; !ok {
			t.Errorf("missing marker spec for %s", code)
		}
	}
}

func insertTrendEvent(t *testing.T, h *webHarness, code string, at time.Time, period time.Duration, params map[string]any) {
	t.Helper()
	ev, err := events.Record(context.Background(), h.db, events.RecordInput{Code: code, At: at, Params: params})
	if err != nil {
		t.Fatal(err)
	}
	if period > 0 {
		if _, err := h.db.ExecContext(context.Background(), `UPDATE events SET ended_at = ? WHERE id = ?`, at.Add(period).UTC().UnixMilli(), ev.ID); err != nil {
			t.Fatal(err)
		}
	}
}

func seedRecentBMS(t *testing.T, h *webHarness, now time.Time) {
	t.Helper()
	// Two historical points plus the current reading so summaries and current
	// values are both populated.
	for i, at := range []time.Time{now.Add(-5 * time.Hour), now.Add(-4 * time.Hour), now.Add(-10 * time.Minute)} {
		soc := 84.0
		switch i {
		case 1:
			soc = 60
		case 2:
			soc = 52
		}
		temp := 34.0 + float64(i)*6
		delta := 0.010
		if i == 2 {
			delta = 0.150
		}
		insertSample(t, h.db, at, metric.BMS, map[metric.ID]float64{
			metric.BMSSOC: soc, metric.BMSVoltage: 25.4 + float64(i)*0.4,
			metric.BMSCurrent: -5.0 + float64(i)*3, metric.BMSPower: -130 + float64(i)*100,
			metric.BMSTempMOSFET: temp, metric.BMSTempBalancer: temp - 1,
			metric.BMSTempPack1: temp - 2, metric.BMSTempPack2: temp - 1.5,
			metric.BMSCellDelta: delta, metric.BMSSOH: 98 - float64(i)*0.2, metric.BMSCycles: 120,
		})
	}
}

func TestBatteryTrendPageChartsEventsAndMarkup(t *testing.T) {
	h := newSimHarness(t)
	h.setupAdmin()
	cookie := h.loginCookie("admin", "correct horse battery")
	now := time.Now().UTC().Truncate(time.Second)
	seedRecentBMS(t, h, now)
	ctx := context.Background()
	if err := h.db.SetSetting(ctx, events.SettingBMSTempC, "45"); err != nil {
		t.Fatal(err)
	}
	if err := h.db.SetSetting(ctx, events.SettingCellDeltaMV, "90"); err != nil {
		t.Fatal(err)
	}
	insertTrendEvent(t, h, events.CodeGridOutage, now.Add(-3*time.Hour), 90*time.Minute, nil)
	insertTrendEvent(t, h, events.CodeBatteryFull, now.Add(-2*time.Hour), 0, nil)
	insertTrendEvent(t, h, events.CodeHighTemp, now.Add(-90*time.Minute), 30*time.Minute, map[string]any{"temperature": 50.0, "sensor": "bms"})
	insertTrendEvent(t, h, events.CodeCellImbalance, now.Add(-60*time.Minute), 20*time.Minute, map[string]any{"delta_v": 0.15})

	rec := h.request(http.MethodGet, "http://example.test/battery", nil, cookie)
	if rec.Code != http.StatusOK {
		t.Fatalf("battery = %d body=%s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	for _, want := range []string{
		"Battery trends", `/battery?range=6h`, `/battery?range=24h`, `/battery?range=7d`, `/battery?range=30d`,
		`aria-current="true">24 hours`,
		"Battery charge (SOC)", "Pack voltage", "Current and power", "Temperature", "Cell difference", "Health (SOH) and cycles",
		`role="img"`, `aria-labelledby="battery-trend-soc-title battery-trend-soc-desc"`,
		`<title id="battery-trend-soc-title">Battery charge (SOC)</title>`,
		`<desc id="battery-trend-soc-desc">Battery charge fell from 84% to 52%`,
		`Source: data from the battery management system (BMS).`,
		`chart-band chart-band--grid_outage`, `chart-band--high_temp`, `chart-band--cell_imbalance`,
		`chart-marker chart-marker--battery_full chart-marker-shape--circle`,
		`chart-threshold chart-threshold--danger`, `45 °C`, `90 mV`,
		"above the 45 °C limit", "above the 90 mV limit; cells are out of balance",
		"Events in this range", "The grid went out", "1 hour 30 minutes", "Battery full",
		`<details>`, `table-wrap`, `<th scope="col">Time</th>`,
		`trend-legend`, `Current (A)`, `Power (W)`, `Temperature (°C)`, `Cell difference (mV)`,
		`href="/static/css/chart.css`, `src="/static/js/chart.js`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("battery trend page missing %q", want)
		}
	}
	if strings.Contains(body, "<style") || regexp.MustCompile(`\sstyle=`).MatchString(body) {
		t.Error("battery page contains inline style")
	}
	for _, m := range regexp.MustCompile(`<script\b([^>]*)>(.*?)</script>`).FindAllStringSubmatch(body, -1) {
		if !strings.Contains(m[1], "src=") || strings.TrimSpace(m[2]) != "" {
			t.Errorf("battery page contains an inline script: <script%s>%s</script>", m[1], m[2])
		}
	}
	external := regexp.MustCompile(`(?i)(?:href|src|action|poster|srcset)\s*=\s*["']?\s*(?:https?:)?//`)
	if m := external.FindString(body); m != "" {
		t.Errorf("battery page references an external host: %q", m)
	}
	// Legend has four temperature series and a threshold entry.
	for _, label := range []string{"MOSFET", "Balancer", "Pack sensor 1", "Pack sensor 2", "Battery temperature limit 45 °C", "Cell difference limit 90 mV"} {
		if !strings.Contains(body, label) {
			t.Errorf("legend missing %q", label)
		}
	}
}

func TestBatteryTrendHiddenMetricsAndAccessibleMarkup(t *testing.T) {
	h := newSimHarness(t)
	h.setupAdmin()
	cookie := h.loginCookie("admin", "correct horse battery")
	now := time.Now().UTC().Truncate(time.Second)
	for _, at := range []time.Time{now.Add(-2 * time.Hour), now.Add(-10 * time.Minute)} {
		insertSample(t, h.db, at, metric.BMS, map[metric.ID]float64{metric.BMSSOC: 60, metric.BMSVoltage: 25.6})
	}
	rec := h.request(http.MethodGet, "http://example.test/battery?range=6h", nil, cookie)
	if rec.Code != http.StatusOK {
		t.Fatalf("battery = %d body=%s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	for _, want := range []string{
		"Battery charge (SOC)", "Pack voltage", "SOC (%)", "Voltage (V)",
		`role="img"`, `<title id="battery-trend-soc-title">`, `<desc id="battery-trend-soc-desc">`,
		`<summary>Show data table</summary>`, `<th scope="col">Time</th>`, `<th scope="col" class="num">Value</th>`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("battery page missing %q", want)
		}
	}
	for _, absent := range []string{"Current and power", "Temperature", "Cell difference", "Health (SOH) and cycles"} {
		if strings.Contains(body, absent) {
			t.Errorf("unsupported metric chart %q should be hidden", absent)
		}
	}
}

func TestBatteryTrendRangeValidationAndViewerAccess(t *testing.T) {
	h := newSimHarness(t)
	admin := h.setupAdmin()
	now := time.Now().UTC().Truncate(time.Second)
	insertSample(t, h.db, now, metric.BMS, map[metric.ID]float64{metric.BMSSOC: 60})
	if _, err := h.svc.CreateUser(context.Background(), admin, auth.NewUserInput{
		Username: "viewer7", Password: "viewer7 passphrase!!", Role: auth.RoleViewer,
	}, time.Now(), "127.0.0.1"); err != nil {
		t.Fatal(err)
	}
	viewer := h.loginCookie("viewer7", "viewer7 passphrase!!")
	if rec := h.request(http.MethodGet, "http://example.test/battery?range=7d", nil, viewer); rec.Code != http.StatusOK {
		t.Fatalf("viewer battery = %d body=%s", rec.Code, rec.Body.String())
	}
	for _, bad := range []string{"2d", "bad"} {
		rec := h.request(http.MethodGet, "http://example.test/battery?range="+bad, nil, viewer)
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "Choose a range") {
			t.Errorf("invalid range %q = %d body=%s", bad, rec.Code, rec.Body.String())
		}
	}
}

func TestBatteryTrendHealthStableAndChanging(t *testing.T) {
	// Stable over 7 days: no line, explicit stable sentence.
	h := newSimHarness(t)
	h.setupAdmin()
	cookie := h.loginCookie("admin", "correct horse battery")
	now := time.Now().UTC().Truncate(time.Second)
	for _, at := range []time.Time{now.Add(-6 * 24 * time.Hour), now.Add(-1 * 24 * time.Hour), now.Add(-10 * time.Minute)} {
		insertSample(t, h.db, at, metric.BMS, map[metric.ID]float64{
			metric.BMSSOC: 60, metric.BMSSOH: 98, metric.BMSCycles: 120,
		})
	}
	body := h.request(http.MethodGet, "http://example.test/battery?range=7d", nil, cookie).Body.String()
	if !strings.Contains(body, "State of health did not change at 98% over 7 days.") ||
		!strings.Contains(body, "Charge cycles did not change at 120 over 7 days.") {
		t.Errorf("stable health sentence missing: %s", body)
	}
	if strings.Contains(body, `id="battery-trend-soh-title"`) || strings.Contains(body, `id="battery-trend-cycles-title"`) {
		t.Error("stable health must not draw a flat trend line")
	}

	// Changing over 7 days: small trend chart appears.
	h2 := newSimHarness(t)
	h2.setupAdmin()
	cookie2 := h2.loginCookie("admin", "correct horse battery")
	now2 := time.Now().UTC().Truncate(time.Second)
	for i, at := range []time.Time{now2.Add(-6 * 24 * time.Hour), now2.Add(-1 * 24 * time.Hour), now2.Add(-10 * time.Minute)} {
		insertSample(t, h2.db, at, metric.BMS, map[metric.ID]float64{
			metric.BMSSOC: 60, metric.BMSSOH: 99 - float64(i), metric.BMSCycles: 120 + float64(i),
		})
	}
	body2 := h2.request(http.MethodGet, "http://example.test/battery?range=7d", nil, cookie2).Body.String()
	if !strings.Contains(body2, `id="battery-trend-soh-title"`) || !strings.Contains(body2, "State of health fell from 99% to 97%") {
		t.Errorf("changing SOH trend missing: %s", body2)
	}
	if !strings.Contains(body2, `id="battery-trend-cycles-title"`) || !strings.Contains(body2, "Charge cycles rose from 120 to 122") {
		t.Errorf("changing cycles trend missing: %s", body2)
	}
}

func TestHistorySOCSourcePrefersBMSAndFallsBackToInverter(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	// BMS-only setup.
	h := newSimHarness(t)
	h.setupAdmin()
	cookie := h.loginCookie("admin", "correct horse battery")
	insertSample(t, h.db, now.Add(-10*time.Minute), metric.BMS, map[metric.ID]float64{metric.BMSSOC: 70})
	body := h.request(http.MethodGet, "http://example.test/history?range=1h", nil, cookie).Body.String()
	if !strings.Contains(body, "Battery charge (SOC)") || !strings.Contains(body, "Source: battery data from the BMS.") {
		t.Errorf("BMS SOC history missing: %s", body)
	}
	if strings.Contains(body, "Source: battery data from the inverter.") {
		t.Error("BMS-only history should not claim the inverter source")
	}

	// Inverter-only setup falls back and says so.
	h2 := newSimHarness(t)
	h2.setupAdmin()
	cookie2 := h2.loginCookie("admin", "correct horse battery")
	insertSample(t, h2.db, now.Add(-10*time.Minute), metric.Inverter, map[metric.ID]float64{metric.InvBattSOC: 65})
	body2 := h2.request(http.MethodGet, "http://example.test/history?range=1h", nil, cookie2).Body.String()
	if !strings.Contains(body2, "Source: battery data from the inverter.") {
		t.Errorf("inverter fallback source missing: %s", body2)
	}
	if strings.Contains(body2, `id="chart-battery-title"`) && strings.Contains(body2, "Source: battery data from the BMS.") {
		t.Error("inverter-only history should not claim the BMS source")
	}
}

func TestBatteryTrendDetailRangeQueryIsBounded(t *testing.T) {
	h := newSimHarness(t)
	h.setupAdmin()
	cookie := h.loginCookie("admin", "correct horse battery")
	now := time.Now().UTC().Truncate(time.Second)
	// 48h of 5 minute samples for the 24h detail chart, plus a spike.
	for i := 0; i < 48*12; i++ {
		at := now.Add(-48*time.Hour + time.Duration(i)*5*time.Minute)
		v := 50.0 + 10*float64(i%12)
		insertSample(t, h.db, at, metric.BMS, map[metric.ID]float64{
			metric.BMSSOC: v, metric.BMSVoltage: 25 + v/50,
			metric.BMSTempMOSFET: 30 + v/10,
		})
	}
	rec := h.request(http.MethodGet, "http://example.test/battery?range=24h", nil, cookie)
	if rec.Code != http.StatusOK {
		t.Fatalf("battery 24h = %d", rec.Code)
	}
	body := rec.Body.String()
	if got := strings.Count(body, `<svg class="chart`); got < 3 {
		t.Errorf("trend charts = %d, want at least 3", got)
	}
	// A 5 minute bucket chart must not explode into 17k points per series.
	if got := strings.Count(body, `<polyline class=`); got > 3000 {
		t.Errorf("polyline fragments = %d, want bounded output", got)
	}
}
