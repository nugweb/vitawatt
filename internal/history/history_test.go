package history_test

import (
	"context"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nugweb/vitawatt/internal/clock"
	"github.com/nugweb/vitawatt/internal/driver"
	"github.com/nugweb/vitawatt/internal/driver/simulator"
	"github.com/nugweb/vitawatt/internal/history"
	"github.com/nugweb/vitawatt/internal/metric"
	"github.com/nugweb/vitawatt/internal/store"
)

func openDB(t *testing.T, sim bool) (*store.DB, string) {
	t.Helper()
	dir := t.TempDir()
	path := store.Path(dir, sim)
	db, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if _, err := db.Migrate(context.Background(), filepath.Join(dir, "backups")); err != nil {
		t.Fatal(err)
	}
	return db, dir
}

func inverterReading(origin driver.Origin, at time.Time, values map[metric.ID]float64) driver.Reading {
	return driver.Reading{Device: "inv", Source: metric.Inverter, Origin: origin, At: at, Values: values}
}

func bmsReading(origin driver.Origin, at time.Time, values map[metric.ID]float64) driver.Reading {
	return driver.Reading{Device: "bms", Source: metric.BMS, Origin: origin, At: at, Values: values}
}

// TestThreeDaySimulationSummariesMatchReference checks the acceptance case:
// a fixed-seed three-day simulation produces hourly and daily summaries whose
// energy values match an independent trapezoid calculation.
func TestThreeDaySimulationSummariesMatchReference(t *testing.T) {
	ctx := context.Background()
	db, _ := openDB(t, true)
	start := time.Date(2026, 12, 21, 0, 0, 0, 0, time.UTC)
	interval := 5 * time.Minute
	world := simulator.NewWorld(simulator.Options{
		Seed:       1234,
		Clock:      clock.NewFake(start),
		Location:   time.UTC,
		InitialSOC: 0.5,
	})
	w, err := history.NewWriter(db, history.WriterOptions{Interval: interval, BatchSize: 1000})
	if err != nil {
		t.Fatal(err)
	}

	type reading struct {
		at     time.Time
		source metric.Source
		values map[metric.ID]float64
	}
	var all []reading
	for i := 0; i < 3*24*12; i++ {
		at := start.Add(time.Duration(i) * interval)
		s := world.Sample(at)
		inv := inverterReading(driver.OriginSimulator, at, s.Inverter)
		bms := bmsReading(driver.OriginSimulator, at, s.BMS)
		if err := w.Write(ctx, inv); err != nil {
			t.Fatal(err)
		}
		if err := w.Write(ctx, bms); err != nil {
			t.Fatal(err)
		}
		all = append(all, reading{at, metric.Inverter, s.Inverter}, reading{at, metric.BMS, s.BMS})
	}
	if err := w.Close(ctx); err != nil {
		t.Fatal(err)
	}

	hourly, err := history.HourlySummaries(ctx, db, start, start.Add(72*time.Hour), driver.OriginSimulator)
	if err != nil {
		t.Fatal(err)
	}
	if len(hourly) != 72 {
		t.Fatalf("hourly summaries = %d, want 72", len(hourly))
	}
	daily, err := history.DailySummaries(ctx, db, start, start.Add(72*time.Hour), driver.OriginSimulator)
	if err != nil {
		t.Fatal(err)
	}
	if len(daily) != 3 {
		t.Fatalf("daily summaries = %d, want 3", len(daily))
	}

	// Independent reference: integrate consecutive pairs of each stream and
	// attribute the interval to the bucket of the later sample.
	hourSince := func(t time.Time) int64 { return t.UTC().Truncate(time.Hour).Unix() }
	daySince := func(t time.Time) int64 { return t.UTC().Truncate(24 * time.Hour).Unix() }
	type intervalSeries struct {
		times  []time.Time
		powers []float64
	}
	streams := map[string]*intervalSeries{
		"production": {}, "consumption": {}, "batteryCharge": {}, "batteryDischarge": {}, "gridImport": {},
	}
	addPoint := func(name string, at time.Time, power float64) {
		s := streams[name]
		s.times = append(s.times, at)
		s.powers = append(s.powers, power)
	}
	for _, r := range all {
		if r.source == metric.Inverter {
			pv, _ := r.values[metric.PVPower]
			load, _ := r.values[metric.OutputPower]
			addPoint("production", r.at, pv)
			addPoint("consumption", r.at, load)
			present, _ := r.values[metric.GridPresent]
			volt, _ := r.values[metric.InvBattVoltage]
			charge, _ := r.values[metric.InvBattCharge]
			disch, _ := r.values[metric.InvBattDisch]
			grid := 0.0
			if present != 0 {
				grid = math.Max(0, load-pv+(charge-disch)*volt)
			}
			addPoint("gridImport", r.at, grid)
		}
		if r.source == metric.BMS {
			power, _ := r.values[metric.BMSPower]
			addPoint("batteryCharge", r.at, math.Max(0, power))
			addPoint("batteryDischarge", r.at, math.Max(0, -power))
		}
	}

	hourlyExpect := map[string]map[int64]float64{}
	dailyExpect := map[string]map[int64]float64{}
	for name, s := range streams {
		hourlyExpect[name] = map[int64]float64{}
		dailyExpect[name] = map[int64]float64{}
		for i := 1; i < len(s.times); i++ {
			dt := s.times[i].Sub(s.times[i-1])
			if dt <= 0 || dt > 3*interval {
				continue
			}
			wh := (s.powers[i-1] + s.powers[i]) / 2 * dt.Hours()
			hourlyExpect[name][hourSince(s.times[i])] += wh
			dailyExpect[name][daySince(s.times[i])] += wh
		}
	}

	energyOf := func(s history.Summary, name string) history.Energy {
		switch name {
		case "production":
			return s.Production
		case "consumption":
			return s.Consumption
		case "batteryCharge":
			return s.BatteryCharge
		case "batteryDischarge":
			return s.BatteryDischarge
		default:
			return s.GridImport
		}
	}
	for _, h := range hourly {
		if h.Samples != 24 {
			t.Errorf("hour %v samples = %d, want 24", h.Start, h.Samples)
		}
		for name := range streams {
			got := energyOf(h, name)
			if !got.Available {
				t.Errorf("hour %v %s unavailable", h.Start, name)
				continue
			}
			want := hourlyExpect[name][h.Start.Unix()]
			if math.Abs(got.Wh-want) > 1e-4 {
				t.Errorf("hour %v %s = %.6f Wh, want %.6f", h.Start, name, got.Wh, want)
			}
		}
		if h.SOCMin == nil || h.SOCMax == nil || *h.SOCMin > *h.SOCMax {
			t.Errorf("hour %v SOC range missing or inverted: %v %v", h.Start, h.SOCMin, h.SOCMax)
		}
		st, ok := h.Metrics[metric.PVPower]
		if !ok || st.Count != 12 {
			t.Errorf("hour %v PVPower stat = %+v, %v; want 12 samples", h.Start, st, ok)
		}
	}
	for _, d := range daily {
		if d.Samples != 576 {
			t.Errorf("day %v samples = %d, want 576", d.Start, d.Samples)
		}
		for name := range streams {
			got := energyOf(d, name)
			want := dailyExpect[name][d.Start.Unix()]
			if !got.Available || math.Abs(got.Wh-want) > 1e-3 {
				t.Errorf("day %v %s = %+v, want %.6f", d.Start, name, got, want)
			}
		}
	}
}

func TestGapIsNotIntegratedAndUnavailableEnergyIsNotZero(t *testing.T) {
	ctx := context.Background()
	db, _ := openDB(t, false)
	w, err := history.NewWriter(db, history.WriterOptions{Interval: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	base := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	times := []time.Time{
		base,
		base.Add(5 * time.Second),
		base.Add(2 * time.Minute), // 115 s after the previous sample: a gap
		base.Add(2*time.Minute + 5*time.Second),
	}
	for _, at := range times {
		// Only PV power is reported: no household, battery or grid source exists.
		r := inverterReading(driver.OriginReal, at, map[metric.ID]float64{metric.PVPower: 100})
		if err := w.Write(ctx, r); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(ctx); err != nil {
		t.Fatal(err)
	}

	summaries, err := history.HourlySummaries(ctx, db, base.Truncate(time.Hour), base.Truncate(time.Hour).Add(time.Hour), driver.OriginReal)
	if err != nil {
		t.Fatal(err)
	}
	if len(summaries) != 1 {
		t.Fatalf("summaries = %d, want 1", len(summaries))
	}
	s := summaries[0]
	wantWh := 2 * (100.0 * 5.0 / 3600.0)
	if !s.Production.Available || math.Abs(s.Production.Wh-wantWh) > 1e-9 {
		t.Errorf("production = %+v, want available %.6f Wh (gap skipped)", s.Production, wantWh)
	}
	if s.Gaps != 1 {
		t.Errorf("gaps = %d, want 1", s.Gaps)
	}
	if s.Consumption.Available || s.BatteryCharge.Available || s.BatteryDischarge.Available || s.GridImport.Available {
		t.Errorf("energies without a source must be unavailable: %+v", s)
	}
}

func TestWriterRejectsWrongOrigin(t *testing.T) {
	ctx := context.Background()
	realDB, _ := openDB(t, false)
	if _, err := history.NewWriter(realDB, history.WriterOptions{Origin: driver.OriginSimulator}); err == nil {
		t.Error("opening a simulator writer on the real database must fail")
	}
	w, err := history.NewWriter(realDB, history.WriterOptions{})
	if err != nil {
		t.Fatal(err)
	}
	bad := inverterReading(driver.OriginSimulator, time.Now(), map[metric.ID]float64{metric.PVPower: 1})
	if err := w.Write(ctx, bad); err == nil {
		t.Error("writing a simulator reading into the real database must fail")
	}
	var n int
	if err := realDB.QueryRowContext(ctx, `SELECT count(*) FROM samples`).Scan(&n); err != nil || n != 0 {
		t.Errorf("rejected reading was stored: count=%d err=%v", n, err)
	}
	good := inverterReading(driver.OriginReal, time.Now(), map[metric.ID]float64{metric.PVPower: 2})
	if err := w.Write(ctx, good); err != nil {
		t.Errorf("valid real reading rejected: %v", err)
	}

	simDB, _ := openDB(t, true)
	if _, err := history.NewWriter(simDB, history.WriterOptions{Origin: driver.OriginReal}); err == nil {
		t.Error("opening a real writer on the simulator database must fail")
	}
	sw, err := history.NewWriter(simDB, history.WriterOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err := sw.Write(ctx, inverterReading(driver.OriginReal, time.Now(), map[metric.ID]float64{metric.PVPower: 1})); err == nil {
		t.Error("writing a real reading into the simulator database must fail")
	}
}

func TestRetentionDeletesSamplesButKeepsAndRebuildsSummaries(t *testing.T) {
	ctx := context.Background()
	db, _ := openDB(t, false)
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	if got, err := history.RetentionDays(ctx, db); err != nil || got != history.DefaultRetentionDays {
		t.Fatalf("default retention = %d, %v", got, err)
	}
	if err := history.SetRetentionDays(ctx, db, 30); err != nil {
		t.Fatal(err)
	}
	if got, _ := history.RetentionDays(ctx, db); got != 30 {
		t.Errorf("retention setting = %d, want 30", got)
	}

	w, err := history.NewWriter(db, history.WriterOptions{Interval: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	old := now.Add(-40 * 24 * time.Hour).Truncate(time.Hour)
	for i := 0; i < 3; i++ {
		at := old.Add(time.Duration(i) * time.Hour)
		r := inverterReading(driver.OriginReal, at, map[metric.ID]float64{
			metric.PVPower:     float64(100 + i*10),
			metric.OutputPower: 50,
		})
		if err := w.Write(ctx, r); err != nil {
			t.Fatal(err)
		}
	}
	fresh := now.Add(-24 * time.Hour).Truncate(time.Hour)
	if err := w.Write(ctx, inverterReading(driver.OriginReal, fresh, map[metric.ID]float64{
		metric.PVPower: 77, metric.OutputPower: 40,
	})); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(ctx); err != nil {
		t.Fatal(err)
	}
	// Remove the old summaries to prove retention rebuilds them before delete.
	if _, err := db.ExecContext(ctx, `DELETE FROM hourly_summary WHERE hour_start = ?`, old.Unix()); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `DELETE FROM daily_summary WHERE day_start = ?`, old.Truncate(24*time.Hour).Unix()); err != nil {
		t.Fatal(err)
	}

	res, err := history.RunRetention(ctx, db, history.RetentionOptions{Clock: clock.NewFake(now), Days: 30, BatchSize: 2, Interval: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	if res.Deleted != 3 {
		t.Errorf("deleted = %d, want 3 old samples", res.Deleted)
	}
	if res.Batches < 2 {
		t.Errorf("batches = %d, want batching with batch size 2", res.Batches)
	}
	var n int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM samples`).Scan(&n); err != nil || n != 1 {
		t.Errorf("remaining samples = %d, %v; want the fresh one", n, err)
	}

	oldHour, err := history.HourlySummaries(ctx, db, old, old.Add(3*time.Hour), driver.OriginReal)
	if err != nil {
		t.Fatal(err)
	}
	if len(oldHour) != 3 {
		t.Fatalf("old hourly summaries = %d, want 3: %+v", len(oldHour), oldHour)
	}
	// Interval=1h, samples 1h apart: 100->110->120; each pair is attributed to
	// the hour of its later sample, so the first hour holds only the seed.
	want := (100.0+110.0)/2*1 + (110.0+120.0)/2*1
	var gotTotal float64
	for _, h := range oldHour {
		if h.Production.Available {
			gotTotal += h.Production.Wh
		}
	}
	if math.Abs(gotTotal-want) > 1e-9 {
		t.Errorf("old hourly production total = %.3f Wh, want %.3f", gotTotal, want)
	}
	oldDay, err := history.DailySummaries(ctx, db, old.Truncate(24*time.Hour), old.Truncate(24*time.Hour).Add(24*time.Hour), driver.OriginReal)
	if err != nil {
		t.Fatal(err)
	}
	if len(oldDay) != 1 {
		t.Fatalf("old daily summary was not rebuilt before delete: %+v", oldDay)
	}
	days, err := history.DailySummaries(ctx, db, fresh.Truncate(24*time.Hour), fresh.Truncate(24*time.Hour).Add(24*time.Hour), driver.OriginReal)
	if err != nil || len(days) != 1 {
		t.Errorf("fresh daily summary = %+v, %v", days, err)
	}
}

func TestHistoryQueryChoosesResolutionAndEnforcesLimits(t *testing.T) {
	ctx := context.Background()
	db, _ := openDB(t, false)
	w, err := history.NewWriter(db, history.WriterOptions{Interval: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	start := time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)
	for day := 0; day < 70; day++ {
		at := start.Add(time.Duration(day) * 24 * time.Hour)
		r := inverterReading(driver.OriginReal, at, map[metric.ID]float64{metric.PVPower: float64(100 + day)})
		if err := w.Write(ctx, r); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(ctx); err != nil {
		t.Fatal(err)
	}

	// A one-hour range fits detail samples under auto resolution.
	detail, err := history.History(ctx, db, history.HistoryOptions{
		Metric: metric.PVPower, From: start.Add(-time.Hour), To: start.Add(time.Hour),
	})
	if err != nil {
		t.Fatal(err)
	}
	if detail.Resolution != history.ResolutionDetail || len(detail.Points) != 1 || detail.Points[0].Value != 100 {
		t.Errorf("detail query = %+v", detail)
	}

	// Ten days is over MaxResultPoints at detail but fits hourly buckets.
	hourly, err := history.History(ctx, db, history.HistoryOptions{
		Metric: metric.PVPower, From: start.Truncate(time.Hour), To: start.Add(10 * 24 * time.Hour),
	})
	if err != nil {
		t.Fatal(err)
	}
	if hourly.Resolution != history.ResolutionHourly {
		t.Errorf("10-day resolution = %s, want hourly", hourly.Resolution)
	}
	if len(hourly.Points) != 10 {
		t.Errorf("10-day hourly points = %d, want 10", len(hourly.Points))
	}

	// Seventy days goes to daily summaries.
	daily, err := history.History(ctx, db, history.HistoryOptions{
		Metric: metric.PVPower, From: start.Truncate(24 * time.Hour), To: start.Add(70 * 24 * time.Hour),
	})
	if err != nil {
		t.Fatal(err)
	}
	if daily.Resolution != history.ResolutionDaily {
		t.Errorf("70-day resolution = %s, want daily", daily.Resolution)
	}
	if len(daily.Points) != 70 || daily.Points[0].Value != 100 || daily.Points[69].Value != 169 {
		t.Errorf("70-day daily points = %d first=%v last=%v", len(daily.Points), daily.Points[0].Value, daily.Points[len(daily.Points)-1].Value)
	}

	// Explicit detail over a range that exceeds the point limit is rejected.
	if _, err := history.History(ctx, db, history.HistoryOptions{
		Metric: metric.PVPower, From: start, To: start.Add(72 * time.Hour),
		Resolution: history.ResolutionDetail,
	}); err == nil || !strings.Contains(err.Error(), "detail") {
		t.Errorf("oversized detail query error = %v", err)
	}
	// A range past the global maximum is rejected with a clear error.
	if _, err := history.History(ctx, db, history.HistoryOptions{
		Metric: metric.PVPower, From: start, To: start.Add(history.MaxRange + time.Hour),
	}); err == nil || !strings.Contains(err.Error(), "exceeds the maximum") {
		t.Errorf("oversized range error = %v", err)
	}

	latest, err := history.Latest(ctx, db, driver.OriginReal)
	if err != nil {
		t.Fatal(err)
	}
	if len(latest) != 1 || latest[0].Source != metric.Inverter || latest[0].Values[metric.PVPower] != 169 {
		t.Errorf("latest = %+v", latest)
	}
}

func TestBackupIsRestorableAndRotationWorks(t *testing.T) {
	ctx := context.Background()
	db, dir := openDB(t, false)
	if err := db.SetSetting(ctx, "language", "id"); err != nil {
		t.Fatal(err)
	}
	if err := history.SetBackupKeep(ctx, db, 2); err != nil {
		t.Fatal(err)
	}
	backupDir := filepath.Join(dir, "backups")
	unrelated := filepath.Join(backupDir, "keep-me.txt")
	base := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	var paths []string
	for i := 0; i < 3; i++ {
		p, err := history.Backup(ctx, db, history.BackupOptions{Now: base.Add(time.Duration(i) * time.Minute)})
		if err != nil {
			t.Fatal(err)
		}
		paths = append(paths, p)
		if i == 0 {
			if err := os.WriteFile(unrelated, []byte("keep"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	entries, err := os.ReadDir(backupDir)
	if err != nil {
		t.Fatal(err)
	}
	var dbs []string
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".db") {
			dbs = append(dbs, e.Name())
		}
	}
	if len(dbs) != 2 {
		t.Fatalf("backups after rotation = %v, want 2", dbs)
	}
	if _, err := os.Stat(paths[0]); !os.IsNotExist(err) {
		t.Errorf("oldest backup should be rotated away: %v", err)
	}
	if _, err := os.Stat(unrelated); err != nil {
		t.Errorf("unrelated file must survive rotation: %v", err)
	}

	restored, err := store.Open(paths[2])
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = restored.Close() }()
	got, ok, err := restored.GetSetting(ctx, "language")
	if err != nil || !ok || got != "id" {
		t.Errorf("restored setting = %q, %v, %v", got, ok, err)
	}
	var tables int
	if err := restored.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_master WHERE type='table' AND name IN ('samples','hourly_summary','daily_summary')`).Scan(&tables); err != nil || tables != 3 {
		t.Errorf("restored history tables = %d, %v", tables, err)
	}
}
