package export_test

import (
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/nugweb/vitawatt/internal/driver"
	"github.com/nugweb/vitawatt/internal/export"
	"github.com/nugweb/vitawatt/internal/metric"
	"github.com/nugweb/vitawatt/internal/store"
)

func openDB(t *testing.T) *store.DB {
	t.Helper()
	dir := t.TempDir()
	db, err := store.Open(store.Path(dir, false))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if _, err := db.Migrate(context.Background(), filepath.Join(dir, "backups")); err != nil {
		t.Fatal(err)
	}
	return db
}

func TestDetailCSVHasBOMTwoHeaderRowsAndProtectedText(t *testing.T) {
	db := openDB(t)
	at := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	// A deliberately hostile metric key checks formula neutralization.
	payload, _ := json.Marshal(map[string]float64{"=evil()": 12.5, string(metric.PVPower): 800})
	if _, err := db.ExecContext(context.Background(),
		`INSERT INTO samples (at, source, origin, payload) VALUES (?, ?, ?, ?)`,
		at.UnixMilli(), "=cmd", "real", string(payload)); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	err := export.WriteCSV(context.Background(), &out, export.Options{
		DB: db, Origin: driver.OriginReal, From: at.Add(-time.Hour), To: at.Add(time.Hour), Kind: export.KindDetail,
		Headers: map[string]string{"timestamp": "Time", "source": "Source", "origin": "Origin", "metric": "Metric", "value": "Value", "unit": "Unit"},
	})
	if err != nil {
		t.Fatal(err)
	}
	raw := out.Bytes()
	if !bytes.HasPrefix(raw, []byte{0xef, 0xbb, 0xbf}) {
		t.Fatal("CSV must start with a UTF-8 BOM")
	}
	reader := csv.NewReader(bytes.NewReader(raw[3:]))
	rows, err := reader.ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 4 {
		t.Fatalf("rows = %d, want header + IDs + 2 metrics: %v", len(rows), rows)
	}
	if strings.Join(rows[0], "|") != "Time|Source|Origin|Metric|Value|Unit" {
		t.Errorf("localized header = %v", rows[0])
	}
	if strings.Join(rows[1], "|") != "timestamp|source|origin|metric|value|unit" {
		t.Errorf("technical IDs = %v", rows[1])
	}
	for _, row := range rows {
		if len(row) != 6 {
			t.Errorf("row has %d columns, want 6: %v", len(row), row)
		}
	}
	foundEvil, foundNumeric := false, false
	for _, row := range rows[2:] {
		if strings.HasPrefix(row[1], "=") || strings.HasPrefix(row[3], "=") {
			t.Errorf("formula-looking text cell was not neutralized: %v", row)
		}
		if row[1] != "'=cmd" {
			t.Errorf("source text was not neutralized with an apostrophe: %v", row)
		}
		if row[3] == "'=evil()" {
			foundEvil = true
		}
		if row[4] == "800" {
			foundNumeric = true
		}
	}
	if !foundEvil {
		t.Error("formula-looking metric key was not neutralized")
	}
	if !foundNumeric {
		t.Error("numeric metric value missing")
	}
}

func TestCSVKeepsAscendingChronologicalOrder(t *testing.T) {
	db := openDB(t)
	older := time.Date(2026, 12, 21, 8, 0, 0, 0, time.UTC)
	newer := older.Add(2 * time.Hour)
	// Insert newest first to prove the export orders by time, not insertion.
	for _, at := range []time.Time{newer, older} {
		payload, _ := json.Marshal(map[metric.ID]float64{metric.PVPower: 100})
		if _, err := db.ExecContext(context.Background(),
			`INSERT INTO samples (at, source, origin, payload) VALUES (?, ?, ?, ?)`,
			at.UnixMilli(), "inverter", "real", string(payload)); err != nil {
			t.Fatal(err)
		}
	}
	var out bytes.Buffer
	if err := export.WriteCSV(context.Background(), &out, export.Options{
		DB: db, Origin: driver.OriginReal, From: older.Add(-time.Hour), To: newer.Add(time.Hour), Kind: export.KindDetail,
	}); err != nil {
		t.Fatal(err)
	}
	rows, err := csv.NewReader(bytes.NewReader(out.Bytes()[3:])).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 4 {
		t.Fatalf("detail rows = %d, want header+ids+2 data rows: %v", len(rows), rows)
	}
	if !strings.HasPrefix(rows[2][0], "2026-12-21T08:00:00") || !strings.HasPrefix(rows[3][0], "2026-12-21T10:00:00") {
		t.Errorf("detail CSV is not oldest first: %v", rows[2:])
	}

	// Summary exports use the same oldest-first order.
	for _, start := range []time.Time{newer.Truncate(time.Hour), older.Truncate(time.Hour)} {
		if _, err := db.ExecContext(context.Background(), `
			INSERT INTO hourly_summary (hour_start, origin, samples, gaps, grid_outage_seconds,
				soc_min, soc_max, production_wh, consumption_wh, battery_charge_wh, battery_discharge_wh,
				grid_import_wh, metric_stats) VALUES (?, 'real', 12, 0, 0, 50, 60, 100, 100, 0, 0, 0, '{}')`,
			start.Unix()); err != nil {
			t.Fatal(err)
		}
	}
	out.Reset()
	if err := export.WriteCSV(context.Background(), &out, export.Options{
		DB: db, Origin: driver.OriginReal, From: older.Add(-time.Hour), To: newer.Add(time.Hour), Kind: export.KindHourly,
	}); err != nil {
		t.Fatal(err)
	}
	rows, err = csv.NewReader(bytes.NewReader(out.Bytes()[3:])).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 4 {
		t.Fatalf("summary rows = %d, want header+ids+2 data rows: %v", len(rows), rows)
	}
	if rows[2][0] >= rows[3][0] {
		t.Errorf("summary CSV is not oldest first: %q then %q", rows[2][0], rows[3][0])
	}
}

func TestSummaryCSVAndRangeValidation(t *testing.T) {
	db := openDB(t)
	day := time.Date(2026, 12, 21, 0, 0, 0, 0, time.UTC)
	if _, err := db.ExecContext(context.Background(), `
		INSERT INTO hourly_summary (hour_start, origin, samples, gaps, grid_outage_seconds,
			soc_min, soc_max, production_wh, consumption_wh, battery_charge_wh, battery_discharge_wh,
			grid_import_wh, metric_stats)
		VALUES (?, ?, 12, 1, 120, 40.5, 80.25, 1000, 2000, 300, 0, NULL, '{}')`,
		day.Unix(), "=bad"); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	err := export.WriteCSV(context.Background(), &out, export.Options{
		DB: db, Origin: driver.Origin("=bad"), From: day, To: day.Add(time.Hour), Kind: export.KindHourly,
		Headers: map[string]string{"start": "Period start", "origin": "Origin"},
	})
	if err != nil {
		t.Fatal(err)
	}
	rows, err := csv.NewReader(bytes.NewReader(out.Bytes()[3:])).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 3 {
		t.Fatalf("rows = %d, want 3: %v", len(rows), rows)
	}
	if len(rows[0]) != len(export.SummaryColumns) || len(rows[1]) != len(export.SummaryColumns) || len(rows[2]) != len(export.SummaryColumns) {
		t.Fatalf("inconsistent column count: %d/%d/%d", len(rows[0]), len(rows[1]), len(rows[2]))
	}
	if !strings.HasPrefix(rows[2][1], "'=") {
		t.Errorf("origin formula was not neutralized: %v", rows[2])
	}
	if rows[2][6] != "" {
		t.Errorf("NULL grid import should be empty, got %q", rows[2][6])
	}
	if err := export.ValidateRange(export.KindDetail, day, day.Add(32*24*time.Hour)); !errors.Is(err, export.ErrRangeTooLong) {
		t.Errorf("detail range > 31d = %v, want ErrRangeTooLong", err)
	}
	if err := export.ValidateRange(export.KindDaily, day, day.Add(6*365*24*time.Hour)); !errors.Is(err, export.ErrRangeTooLong) {
		t.Errorf("summary range > 5y = %v, want ErrRangeTooLong", err)
	}
	if err := export.ValidateRange(export.KindDetail, day, day); !errors.Is(err, export.ErrInvalidRange) {
		t.Errorf("empty range = %v, want ErrInvalidRange", err)
	}
}

func TestDetailExportStreamsManyRows(t *testing.T) {
	db := openDB(t)
	start := time.Date(2026, 12, 21, 0, 0, 0, 0, time.UTC)
	// Enough rows that loading them all as maps and rows would cost far more
	// than the bounded live memory checked below. The writer discards bytes so
	// the test itself never buffers the export.
	payload := `{"pv.power":123.5,"output.power":456.25,"grid.present":1,"battery.soc":62,"inverter.mode":1}`
	const sampleCount = 3000
	tx, err := db.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < sampleCount; i++ {
		at := start.Add(time.Duration(i) * 5 * time.Second)
		if _, err := tx.ExecContext(context.Background(),
			`INSERT INTO samples (at, source, origin, payload) VALUES (?, 'inverter', 'real', ?)`,
			at.UnixMilli(), payload); err != nil {
			_ = tx.Rollback()
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	runtime.GC()
	var before runtime.MemStats
	runtime.ReadMemStats(&before)
	w := &countingWriter{}
	err = export.WriteCSV(context.Background(), w, export.Options{
		DB: db, Origin: driver.OriginReal, From: start, To: start.Add(5 * time.Hour), Kind: export.KindDetail,
	})
	if err != nil {
		t.Fatal(err)
	}
	runtime.GC()
	var after runtime.MemStats
	runtime.ReadMemStats(&after)
	// 2 header rows + 3000 samples * 5 metrics.
	if w.lines != 15002 {
		t.Errorf("output lines = %d, want 15002", w.lines)
	}
	if after.HeapAlloc > before.HeapAlloc+8<<20 {
		t.Errorf("streaming export retained too much memory: before=%d after=%d", before.HeapAlloc, after.HeapAlloc)
	}
}

type countingWriter struct {
	lines int
	bytes int
}

func (w *countingWriter) Write(p []byte) (int, error) {
	w.bytes += len(p)
	w.lines += bytes.Count(p, []byte("\n"))
	return len(p), nil
}
