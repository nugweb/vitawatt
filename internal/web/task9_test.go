package web

import (
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nugweb/vitawatt/internal/auth"
	"github.com/nugweb/vitawatt/internal/driver"
	"github.com/nugweb/vitawatt/internal/history"
	"github.com/nugweb/vitawatt/internal/i18n"
	"github.com/nugweb/vitawatt/internal/metric"
	"github.com/nugweb/vitawatt/internal/store"
)

func newSimHarness(t *testing.T) *webHarness {
	t.Helper()
	dir := t.TempDir()
	db, err := store.Open(store.Path(dir, true))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if _, err := db.Migrate(context.Background(), filepath.Join(dir, "backups")); err != nil {
		t.Fatal(err)
	}
	svc := auth.NewService(db, auth.Options{})
	rt, err := NewRouter(Options{
		Location: time.UTC,
		Log:      slog.New(slog.NewTextHandler(io.Discard, nil)),
		Auth:     svc,
	})
	if err != nil {
		t.Fatal(err)
	}
	return &webHarness{t: t, h: rt, router: rt, svc: svc, db: db, dir: dir}
}

func insertSample(t *testing.T, db *store.DB, at time.Time, source metric.Source, values map[metric.ID]float64) {
	t.Helper()
	raw, err := json.Marshal(values)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(context.Background(),
		`INSERT OR REPLACE INTO samples (at, source, origin, payload) VALUES (?, ?, ?, ?)`,
		at.UTC().UnixMilli(), string(source), string(driver.OriginSimulator), string(raw)); err != nil {
		t.Fatal(err)
	}
}

func TestHistoryRangesDetailHourlyDailyAndGaps(t *testing.T) {
	h := newSimHarness(t)
	h.setupAdmin()
	cookie := h.loginCookie("admin", "correct horse battery")
	now := time.Now().UTC().Truncate(time.Second)

	// Detail range: one run near now and one isolated earlier sample, with a
	// gap between them.
	start := now.Add(-2 * time.Minute)
	for i := 0; i < 6; i++ {
		at := start.Add(time.Duration(i) * 5 * time.Second)
		insertSample(t, h.db, at, metric.Inverter, map[metric.ID]float64{
			metric.PVPower: 100, metric.OutputPower: 50, metric.GridPresent: 1, metric.InvBattSOC: 60,
		})
		insertSample(t, h.db, at, metric.BMS, map[metric.ID]float64{metric.BMSSOC: 60})
	}
	insertSample(t, h.db, now.Add(-30*time.Minute), metric.Inverter, map[metric.ID]float64{
		metric.PVPower: 300, metric.OutputPower: 100, metric.GridPresent: 1, metric.InvBattSOC: 55,
	})
	rec := h.request(http.MethodGet, "http://example.test/history?range=1h", nil, cookie)
	if rec.Code != http.StatusOK {
		t.Fatalf("history 1h = %d body=%s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, "Show data table") || !strings.Contains(body, "No data") {
		t.Error("detail history page should contain the table and a gap row")
	}
	if strings.Count(body, `<svg class="chart`) < 4 {
		t.Errorf("history page should have four charts, got %d", strings.Count(body, `<svg class="chart`))
	}
	if !strings.Contains(body, "In this period the panels made") {
		t.Error("history totals sentence missing")
	}
	// The totals come from the same history API as the rest of the app.
	wantTotals, err := history.EnergyBetween(context.Background(), h.db, now.Add(-time.Hour), now, driver.OriginSimulator, history.DefaultInterval)
	if err != nil {
		t.Fatal(err)
	}
	prodText := i18n.MustDefault().For("en", time.UTC).Energy(wantTotals.Production.Wh)
	if !strings.Contains(body, prodText) {
		t.Errorf("history totals missing production %q", prodText)
	}

	// Seed an hourly summary on a day without detail samples and a daily
	// summary for the year so long ranges use both summary tables without
	// colliding with the day ensure-summaries builds from the samples above.
	hourStart := now.Truncate(24 * time.Hour).Add(-24*time.Hour + 12*time.Hour)
	stats, err := json.Marshal(map[metric.ID]history.MetricStat{
		metric.PVPower:     {Count: 12, Min: 100, Max: 500, Sum: 3600, First: 100, Last: 500},
		metric.OutputPower: {Count: 12, Min: 80, Max: 200, Sum: 1680, First: 80, Last: 200},
		metric.InvBattSOC:  {Count: 12, Min: 40, Max: 80, Sum: 720, First: 40, Last: 80},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.db.ExecContext(context.Background(), `
		INSERT OR REPLACE INTO hourly_summary (hour_start, origin, samples, gaps, grid_outage_seconds,
			soc_min, soc_max, production_wh, consumption_wh, battery_charge_wh, battery_discharge_wh,
			grid_import_wh, metric_stats) VALUES (?, ?, 12, 0, 0, 40, 80, 600, 400, 0, 0, 100, ?)`,
		hourStart.Unix(), string(driver.OriginSimulator), string(stats)); err != nil {
		t.Fatal(err)
	}
	rec = h.request(http.MethodGet, "http://example.test/history?range=24h", nil, cookie)
	if rec.Code != http.StatusOK {
		t.Fatalf("history 24h = %d body=%s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "Solar production") {
		t.Error("24h history page missing chart content")
	}
	dayStart := now.Truncate(24*time.Hour).AddDate(0, 0, -10)
	if _, err := h.db.ExecContext(context.Background(), `
		INSERT OR REPLACE INTO daily_summary (day_start, origin, samples, gaps, grid_outage_seconds,
			soc_min, soc_max, production_wh, consumption_wh, battery_charge_wh, battery_discharge_wh,
			grid_import_wh, metric_stats) VALUES (?, ?, 24, 0, 300, 30, 90, 2400, 1800, 0, 0, 300, ?)`,
		dayStart.Unix(), string(driver.OriginSimulator), string(stats)); err != nil {
		t.Fatal(err)
	}
	rec = h.request(http.MethodGet, "http://example.test/history?range=1y", nil, cookie)
	if rec.Code != http.StatusOK {
		t.Fatalf("history 1y = %d body=%s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "3.00 kWh") {
		t.Error("yearly history totals should include hourly and daily summary energy")
	}
}

func TestBatteryPageCellsAndSections(t *testing.T) {
	h := newSimHarness(t)
	h.setupAdmin()
	cookie := h.loginCookie("admin", "correct horse battery")
	now := time.Now().UTC()
	values := map[metric.ID]float64{
		metric.BMSSOC: 62, metric.BMSRemainingAh: 124, metric.BMSCapacityAh: 200,
		metric.BMSVoltage: 25.8, metric.BMSCellDelta: 0.030,
		metric.BMSSOH: 98, metric.BMSCycles: 120,
		metric.BMSTempMOSFET: 31.5, metric.BMSTempBalancer: 29.2, metric.BMSTempPack1: 30, metric.BMSTempPack2: 30.4,
		metric.BMSChargeMOSFET: 1, metric.BMSDischMOSFET: 1, metric.BMSBalancing: 0,
	}
	cellVoltages := []float64{3.24, 3.25, 3.26, 3.27, 3.23, 3.25, 3.24, 3.26}
	for i, v := range cellVoltages {
		values[metric.CellVoltage(i+1)] = v
	}
	insertSample(t, h.db, now, metric.BMS, values)
	rec := h.request(http.MethodGet, "http://example.test/battery", nil, cookie)
	if rec.Code != http.StatusOK {
		t.Fatalf("battery = %d body=%s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if got := strings.Count(body, `class="cell-item"`); got != 8 {
		t.Errorf("battery cells = %d, want 8", got)
	}
	for _, want := range []string{
		"Cell 1", "Cell 8", "Cell difference 0.030 V: cells are balanced.",
		"8 cells reported", "Warmest sensor", "State of health is 98%", "120 charge cycles",
		"Allowed", "Cells are not being balanced.",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("battery page missing %q", want)
		}
	}

	// Partial BMS data: only cells and no other sections.
	values2 := map[metric.ID]float64{}
	for i := 1; i <= 4; i++ {
		values2[metric.CellVoltage(i)] = 3.2 + float64(i)*0.01
	}
	h2 := newSimHarness(t)
	h2.setupAdmin()
	cookie2 := h2.loginCookie("admin", "correct horse battery")
	insertSample(t, h2.db, now, metric.BMS, values2)
	body2 := h2.request(http.MethodGet, "http://example.test/battery", nil, cookie2).Body.String()
	if got := strings.Count(body2, `class="cell-item"`); got != 4 {
		t.Errorf("partial battery cells = %d, want 4", got)
	}
	for _, absent := range []string{"Temperatures", "Health", "Switches and balancing"} {
		if strings.Contains(body2, absent) {
			t.Errorf("unsupported battery section %q should be hidden", absent)
		}
	}
}

func TestExportPageAndDownloadAsViewer(t *testing.T) {
	h := newSimHarness(t)
	admin := h.setupAdmin()
	viewer, err := h.svc.CreateUser(context.Background(), admin, auth.NewUserInput{
		Username: "viewer9", Password: "viewer9 passphrase!!", Role: auth.RoleViewer,
	}, time.Now(), "127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	cookie := h.loginCookie("viewer9", "viewer9 passphrase!!")
	rec := h.rawRequest(http.MethodGet, "http://example.test/export", nil)
	if rec.Code != http.StatusFound || !strings.HasPrefix(rec.Header().Get("Location"), "/login") {
		t.Errorf("unauthenticated export = %d %q", rec.Code, rec.Header().Get("Location"))
	}
	for _, path := range []string{"/history", "/battery"} {
		r := h.rawRequest(http.MethodGet, "http://example.test"+path, nil)
		if r.Code != http.StatusFound || !strings.HasPrefix(r.Header().Get("Location"), "/login") {
			t.Errorf("unauthenticated %s = %d %q", path, r.Code, r.Header().Get("Location"))
		}
	}
	page := h.request(http.MethodGet, "http://example.test/export", nil, cookie)
	if page.Code != http.StatusOK || !strings.Contains(page.Body.String(), "Download CSV") || !strings.Contains(page.Body.String(), "From date") {
		t.Fatalf("export page = %d body=%s", page.Code, page.Body.String())
	}
	bad := h.request(http.MethodGet, "http://example.test/export?kind=detail&from=not-a-date&to=2026-12-21", nil, cookie)
	if bad.Code != http.StatusBadRequest || !strings.Contains(bad.Body.String(), "YYYY-MM-DD") {
		t.Errorf("bad date export = %d body=%s", bad.Code, bad.Body.String())
	}
	tooLong := h.request(http.MethodGet, "http://example.test/export/download?kind=detail&from=2020-01-01&to=2026-12-21", nil, cookie)
	if tooLong.Code != http.StatusBadRequest || !strings.Contains(tooLong.Body.String(), "too long") {
		t.Errorf("too long export = %d body=%s", tooLong.Code, tooLong.Body.String())
	}

	day := time.Date(2026, 12, 21, 0, 0, 0, 0, time.UTC)
	insertSample(t, h.db, day.Add(10*time.Hour), metric.Inverter, map[metric.ID]float64{
		metric.PVPower: 800, metric.OutputPower: 300, metric.GridPresent: 1,
	})
	if _, err := h.svc.UpdatePreferences(context.Background(), viewer, "id", "UTC", time.Now(), "127.0.0.1"); err != nil {
		t.Fatal(err)
	}
	dl := h.request(http.MethodGet, "http://example.test/export/download?kind=detail&from=2026-12-21&to=2026-12-21", nil, cookie)
	if dl.Code != http.StatusOK {
		t.Fatalf("download = %d body=%s", dl.Code, dl.Body.String())
	}
	if !strings.HasPrefix(dl.Header().Get("Content-Type"), "text/csv") {
		t.Errorf("content type = %q", dl.Header().Get("Content-Type"))
	}
	if !strings.Contains(dl.Header().Get("Content-Disposition"), "attachment; filename=") {
		t.Errorf("content disposition = %q", dl.Header().Get("Content-Disposition"))
	}
	raw := dl.Body.Bytes()
	if !bytes.HasPrefix(raw, []byte{0xef, 0xbb, 0xbf}) {
		t.Fatal("downloaded CSV is missing the UTF-8 BOM")
	}
	reader := csv.NewReader(bytes.NewReader(raw[3:]))
	header, err := reader.Read()
	if err != nil {
		t.Fatal(err)
	}
	ids, err := reader.Read()
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(header[:3], "|") != "Waktu|Sumber|Asal" {
		t.Errorf("localized CSV header = %v", header)
	}
	if strings.Join(ids, "|") != "timestamp|source|origin|metric|value|unit" {
		t.Errorf("technical CSV header = %v", ids)
	}
	for {
		row, err := reader.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if len(row) != len(ids) {
			t.Errorf("inconsistent CSV row columns: %v", row)
			break
		}
	}
}
