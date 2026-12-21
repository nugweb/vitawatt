package web

import (
	"context"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nugweb/vitawatt/internal/driver"
	"github.com/nugweb/vitawatt/internal/events"
	"github.com/nugweb/vitawatt/internal/metric"
	"github.com/nugweb/vitawatt/internal/store"
)

// TestBatteryTrendVisualFixture is a manual helper for the visual review of
// the battery trend page. It only runs when VITAWATT_VISUAL_DATA_DIR points to
// a temporary directory; normal test runs skip it. It fills the real database
// path with 48 hours of synthetic BMS samples and a few event episodes.
func TestBatteryTrendVisualFixture(t *testing.T) {
	dir := os.Getenv("VITAWATT_VISUAL_DATA_DIR")
	if dir == "" {
		t.Skip("set VITAWATT_VISUAL_DATA_DIR to seed a temporary visual fixture")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(store.Path(dir, false))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	ctx := context.Background()
	if _, err := db.Migrate(ctx, filepath.Join(dir, "backups")); err != nil {
		t.Fatal(err)
	}
	loc, err := time.LoadLocation("Asia/Jakarta")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Minute)
	start := now.Add(-48 * time.Hour)
	step := 10 * time.Second
	capacityWh := 200 * 3.2 * 8 // 5120 Wh
	energyWh := 0.55 * capacityWh
	soh := 98.0
	cycles := 120.0

	// Events relative to now, matching the feature episodes below.
	writeEvent := func(code string, at time.Time, duration time.Duration, params map[string]any) {
		t.Helper()
		ev, err := events.Record(ctx, db, events.RecordInput{Code: code, At: at, Params: params})
		if err != nil {
			t.Fatal(err)
		}
		if duration > 0 {
			if _, err := db.ExecContext(ctx, `UPDATE events SET ended_at = ? WHERE id = ?`,
				at.Add(duration).UTC().UnixMilli(), ev.ID); err != nil {
				t.Fatal(err)
			}
		}
	}
	writeEvent(events.CodeGridOutage, now.Add(-22*time.Hour), 2*time.Hour, nil)
	writeEvent(events.CodeGridRestored, now.Add(-20*time.Hour), 0, map[string]any{"duration_seconds": 7200.0})
	writeEvent(events.CodeBatteryLow, now.Add(-18*time.Hour), time.Hour, map[string]any{"soc": 19.0})
	writeEvent(events.CodeDeviceDisconnected, now.Add(-15*time.Hour), 30*time.Minute, map[string]any{
		"device": "BMS", "since_ms": now.Add(-15 * time.Hour).UnixMilli(),
	})
	writeEvent(events.CodeDeviceConnected, now.Add(-14*time.Hour-30*time.Minute), 0, map[string]any{
		"device": "BMS", "duration_seconds": 1800.0,
	})
	writeEvent(events.CodeBatteryFull, now.Add(-11*time.Hour), 0, nil)
	writeEvent(events.CodeCellImbalance, now.Add(-9*time.Hour), 2*time.Hour, map[string]any{"delta_v": 0.15})
	writeEvent(events.CodeHighTemp, now.Add(-5*time.Hour), time.Hour, map[string]any{"temperature": 58.0, "sensor": "bms"})
	writeEvent(events.CodeBMSProtection, now.Add(-4*time.Hour), 45*time.Minute, nil)

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	stmt, err := tx.PrepareContext(ctx,
		`INSERT OR REPLACE INTO samples (at, source, origin, payload) VALUES (?, ?, ?, ?)`)
	if err != nil {
		t.Fatal(err)
	}
	for at := start; !at.After(now); at = at.Add(step) {
		if at.After(now.Add(-15*time.Hour)) && at.Before(now.Add(-14*time.Hour-30*time.Minute)) {
			continue // device disconnected: real gap in the chart
		}
		local := at.In(loc)
		hour := float64(local.Hour()) + float64(local.Minute())/60
		solar := 0.0
		if hour > 6 && hour < 18 {
			solar = 950 * math.Sin(math.Pi*(hour-6)/12)
		}
		load := 280 + 90*math.Sin(float64(at.Unix())/9000)
		net := solar - load
		energyWh += net * step.Hours()
		if energyWh < 0.08*capacityWh {
			energyWh = 0.08 * capacityWh
			net = math.Max(net, 0)
		}
		if energyWh > capacityWh {
			energyWh = capacityWh
			net = math.Min(net, 0)
		}
		soc := 100 * energyWh / capacityWh
		packV := 24.4 + 2.8*(soc/100) + 0.05*math.Sin(float64(at.Unix())/600)
		power := net
		current := power / packV
		delta := 0.010 + 0.006*(1+math.Sin(float64(at.Unix())/7200))
		if at.After(now.Add(-9*time.Hour)) && at.Before(now.Add(-7*time.Hour)) {
			progress := at.Sub(now.Add(-9*time.Hour)).Minutes() / 120
			bump := math.Sin(math.Pi * progress)
			delta = 0.035 + 0.145*bump
		}
		tempBase := 29.0 + 0.004*math.Max(solar, 0) + 1.5*math.Sin(float64(at.Unix())/5400)
		if at.After(now.Add(-5*time.Hour)) && at.Before(now.Add(-4*time.Hour)) {
			progress := at.Sub(now.Add(-5*time.Hour)).Minutes() / 60
			tempBase += 24 * math.Sin(math.Pi*progress)
		}
		if at.After(now.Add(-13 * time.Hour)) {
			cycles = 122
		} else if at.After(now.Add(-37 * time.Hour)) {
			cycles = 121
		}
		values := map[metric.ID]float64{
			metric.BMSSOC:          math.Round(soc*10) / 10,
			metric.BMSVoltage:      math.Round(packV*100) / 100,
			metric.BMSCurrent:      math.Round(current*100) / 100,
			metric.BMSPower:        math.Round(power*10) / 10,
			metric.BMSTempMOSFET:   math.Round((tempBase+2)*10) / 10,
			metric.BMSTempBalancer: math.Round((tempBase+1)*10) / 10,
			metric.BMSTempPack1:    math.Round(tempBase*10) / 10,
			metric.BMSTempPack2:    math.Round((tempBase+0.6)*10) / 10,
			metric.BMSCellDelta:    math.Round(delta*1000) / 1000,
			metric.BMSSOH:          soh,
			metric.BMSCycles:       cycles,
		}
		raw, err := json.Marshal(values)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := stmt.ExecContext(ctx,
			at.UTC().UnixMilli(), string(metric.BMS), string(driver.OriginReal), string(raw)); err != nil {
			t.Fatal(err)
		}
	}
	if err := stmt.Close(); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := db.SetSetting(ctx, "data_origin", string(driver.OriginReal)); err != nil {
		t.Fatal(err)
	}
}
