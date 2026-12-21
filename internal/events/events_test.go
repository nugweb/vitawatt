package events

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nugweb/vitawatt/internal/clock"
	"github.com/nugweb/vitawatt/internal/driver"
	"github.com/nugweb/vitawatt/internal/driver/simulator"
	"github.com/nugweb/vitawatt/internal/i18n"
	"github.com/nugweb/vitawatt/internal/metric"
	"github.com/nugweb/vitawatt/internal/store"
)

func newTestEngine(t *testing.T, start time.Time) (*Engine, *clock.Fake, *store.DB) {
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
	clk := clock.NewFake(start)
	eng := NewEngine(db, Options{Clock: clk})
	return eng, clk, db
}

func feed(t *testing.T, eng *Engine, s simulator.Sample) {
	t.Helper()
	ctx := context.Background()
	if err := eng.ObserveReading(ctx, driver.Reading{
		Device: "sim-inverter", Source: metric.Inverter, Origin: driver.OriginSimulator, At: s.At, Values: s.Inverter,
	}); err != nil {
		t.Fatal(err)
	}
	if err := eng.ObserveReading(ctx, driver.Reading{
		Device: "sim-bms", Source: metric.BMS, Origin: driver.OriginSimulator, At: s.At, Values: s.BMS,
	}); err != nil {
		t.Fatal(err)
	}
}

func listEvents(t *testing.T, db *store.DB) []Event {
	t.Helper()
	evs, err := List(context.Background(), db, Filter{})
	if err != nil {
		t.Fatal(err)
	}
	return evs
}

func TestSimulatorScenariosOpenOneConditionEvent(t *testing.T) {
	start := time.Date(2026, 6, 21, 12, 0, 0, 0, time.UTC)
	cases := []struct {
		scenario simulator.Scenario
		code     string
	}{
		{simulator.ScenarioGridOutage, CodeGridOutage},
		{simulator.ScenarioBatteryLow, CodeBatteryLow},
		{simulator.ScenarioInverterFault, CodeInverterFault},
		{simulator.ScenarioCellImbalance, CodeCellImbalance},
		{simulator.ScenarioHighTemp, CodeHighTemp},
	}
	for _, tc := range cases {
		t.Run(string(tc.scenario), func(t *testing.T) {
			eng, clk, db := newTestEngine(t, start)
			world := simulator.NewWorld(simulator.Options{Seed: 1, Location: time.UTC, InitialSOC: 0.6})
			feed(t, eng, world.Sample(clk.Now()))
			clk.Advance(10 * time.Second)
			world.SetScenario(tc.scenario, true)
			feed(t, eng, world.Sample(clk.Now()))
			if got := listEvents(t, db); len(got) != 0 {
				t.Fatalf("event opened before the condition was stable: %+v", got)
			}
			clk.Advance(20 * time.Second)
			feed(t, eng, world.Sample(clk.Now()))
			clk.Advance(15 * time.Second)
			feed(t, eng, world.Sample(clk.Now()))
			got := listEvents(t, db)
			if len(got) != 1 {
				t.Fatalf("events = %+v, want exactly one", got)
			}
			if got[0].Code != tc.code {
				t.Fatalf("code = %q, want %q", got[0].Code, tc.code)
			}
			if !got[0].Ongoing() {
				t.Error("condition event should still be ongoing")
			}
			if got[0].Level != LevelForCode(tc.code) {
				t.Errorf("level = %q, want %q", got[0].Level, LevelForCode(tc.code))
			}
		})
	}
}

func TestGridOutageClosesWithDurationAndRecoveryEvent(t *testing.T) {
	start := time.Date(2026, 6, 21, 19, 0, 0, 0, time.UTC)
	eng, clk, db := newTestEngine(t, start)
	world := simulator.NewWorld(simulator.Options{Seed: 1, Location: time.UTC, InitialSOC: 0.6})
	feed(t, eng, world.Sample(clk.Now()))
	clk.Advance(5 * time.Second)
	world.SetScenario(simulator.ScenarioGridOutage, true)
	feed(t, eng, world.Sample(clk.Now())) // pending since 19:00:05
	clk.Advance(30 * time.Second)
	feed(t, eng, world.Sample(clk.Now())) // opens
	clk.Advance(10 * time.Minute)
	world.SetScenario(simulator.ScenarioGridOutage, false)
	feed(t, eng, world.Sample(clk.Now())) // recovery observed
	clk.Advance(10 * time.Second)
	feed(t, eng, world.Sample(clk.Now())) // still closing
	if got := listEvents(t, db); len(got) != 1 || !got[0].Ongoing() {
		t.Fatalf("outage closed too early: %+v", got)
	}
	clk.Advance(25 * time.Second)
	feed(t, eng, world.Sample(clk.Now()))
	got := listEvents(t, db)
	if len(got) != 2 {
		t.Fatalf("events = %+v, want outage and restore", got)
	}
	byCode := map[string]Event{}
	for _, ev := range got {
		byCode[ev.Code] = ev
	}
	outage, ok := byCode[CodeGridOutage]
	if !ok || outage.Ongoing() {
		t.Fatalf("outage event = %+v, want closed", outage)
	}
	if outage.Duration() != 10*time.Minute+30*time.Second {
		t.Errorf("outage duration = %v, want 10m30s", outage.Duration())
	}
	if rest, ok := byCode[CodeGridRestored]; !ok || rest.Level != LevelInfo {
		t.Errorf("restore event = %+v, want info event", rest)
	} else if secs, _ := rest.Params["duration_seconds"].(float64); secs != 630 {
		t.Errorf("restore duration_seconds = %v, want 630", rest.Params["duration_seconds"])
	}
}

func TestShortFluctuationDoesNotCreateDuplicateEvents(t *testing.T) {
	start := time.Date(2026, 6, 21, 19, 0, 0, 0, time.UTC)
	eng, clk, db := newTestEngine(t, start)
	world := simulator.NewWorld(simulator.Options{Seed: 1, Location: time.UTC, InitialSOC: 0.5})
	feed(t, eng, world.Sample(clk.Now()))

	// Dip below the SOC threshold for ten seconds, recover, repeat: no event.
	for i := 0; i < 3; i++ {
		eng.mu.Lock()
		eng.bms[metric.BMSSOC] = 15
		eng.mu.Unlock()
		if err := eng.Evaluate(context.Background(), clk.Now()); err != nil {
			t.Fatal(err)
		}
		clk.Advance(10 * time.Second)
		eng.mu.Lock()
		eng.bms[metric.BMSSOC] = 50
		eng.mu.Unlock()
		if err := eng.Evaluate(context.Background(), clk.Now()); err != nil {
			t.Fatal(err)
		}
		clk.Advance(10 * time.Second)
	}
	if got := listEvents(t, db); len(got) != 0 {
		t.Fatalf("short fluctuations produced events: %+v", got)
	}

	// One stable episode opens exactly one event; a brief recovery does not
	// close and reopen it.
	eng.mu.Lock()
	eng.bms[metric.BMSSOC] = 15
	eng.mu.Unlock()
	clk.Advance(31 * time.Second)
	if err := eng.Evaluate(context.Background(), clk.Now()); err != nil {
		t.Fatal(err)
	}
	eng.mu.Lock()
	eng.bms[metric.BMSSOC] = 50
	eng.mu.Unlock()
	clk.Advance(10 * time.Second)
	if err := eng.Evaluate(context.Background(), clk.Now()); err != nil {
		t.Fatal(err)
	}
	eng.mu.Lock()
	eng.bms[metric.BMSSOC] = 15
	eng.mu.Unlock()
	clk.Advance(5 * time.Second)
	if err := eng.Evaluate(context.Background(), clk.Now()); err != nil {
		t.Fatal(err)
	}
	clk.Advance(40 * time.Second)
	if err := eng.Evaluate(context.Background(), clk.Now()); err != nil {
		t.Fatal(err)
	}
	got := listEvents(t, db)
	if len(got) != 1 {
		t.Fatalf("events = %+v, want one episode", got)
	}
	if !got[0].Ongoing() {
		t.Error("brief recovery should not close the event")
	}
}

func TestThresholdsFromSettingsApplyWithoutRestart(t *testing.T) {
	start := time.Date(2026, 6, 21, 19, 0, 0, 0, time.UTC)
	eng, clk, db := newTestEngine(t, start)
	ctx := context.Background()

	def := LoadThresholds(ctx, db)
	if def.SOCLow != 20 || def.CellDeltaV != 0.100 || def.Stabilize != 30*time.Second {
		t.Fatalf("defaults = %+v, want PRD defaults", def)
	}

	world := simulator.NewWorld(simulator.Options{Seed: 1, Location: time.UTC, InitialSOC: 0.6})
	feed(t, eng, world.Sample(clk.Now()))
	if err := db.SetSetting(ctx, SettingSOCLow, "40"); err != nil {
		t.Fatal(err)
	}
	eng.mu.Lock()
	eng.bms[metric.BMSSOC] = 35
	eng.mu.Unlock()
	if err := eng.Evaluate(ctx, clk.Now()); err != nil {
		t.Fatal(err)
	}
	clk.Advance(31 * time.Second)
	if err := eng.Evaluate(ctx, clk.Now()); err != nil {
		t.Fatal(err)
	}
	got := listEvents(t, db)
	if len(got) != 1 || got[0].Code != CodeBatteryLow {
		t.Fatalf("events = %+v, want battery_low under changed threshold", got)
	}
}

func TestEventRendersInReaderLanguage(t *testing.T) {
	eng, clk, db := newTestEngine(t, time.Date(2026, 6, 21, 19, 2, 0, 0, time.UTC))
	ctx := context.Background()
	if _, err := eng.Record(ctx, RecordInput{
		Code:   CodeBatteryLow,
		At:     clk.Now(),
		Params: map[string]any{"soc": 19.0},
	}); err != nil {
		t.Fatal(err)
	}
	stored, err := List(ctx, db, Filter{})
	if err != nil || len(stored) != 1 {
		t.Fatalf("stored = %+v, %v", stored, err)
	}
	ev := stored[0]
	b := i18n.MustDefault()
	en := Sentence(b.For("en", time.UTC), ev)
	id := Sentence(b.For("id", time.UTC), ev)
	if !strings.Contains(en, "19%") || !strings.Contains(en, "Reduce") {
		t.Errorf("en sentence = %q", en)
	}
	if !strings.Contains(id, "19%") || !strings.Contains(id, "Baterai") {
		t.Errorf("id sentence = %q", id)
	}
	if en == id {
		t.Error("en and id should differ for one stored row")
	}
}

func TestDirectRecordSettingChanged(t *testing.T) {
	_, clk, db := newTestEngine(t, time.Date(2026, 6, 21, 19, 0, 0, 0, time.UTC))
	ctx := context.Background()
	_, err := Record(ctx, db, RecordInput{
		Code: CodeSettingChanged,
		At:   clk.Now(),
		Params: map[string]any{
			"setting": "inverter.mode", "old": "grid", "new": "battery", "user": "Rina",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	got := listEvents(t, db)
	if len(got) != 1 || got[0].Level != LevelInfo {
		t.Fatalf("events = %+v", got)
	}
	l := i18n.MustDefault().For("id", time.UTC)
	text := Sentence(l, got[0])
	if !strings.Contains(text, "Rina") || !strings.Contains(text, "inverter.mode") {
		t.Errorf("sentence = %q", text)
	}
}

func TestDisconnectedDeviceEventAndReconnect(t *testing.T) {
	start := time.Date(2026, 6, 21, 19, 0, 0, 0, time.UTC)
	eng, clk, db := newTestEngine(t, start)
	ctx := context.Background()
	reading := driver.Reading{
		Device: "sim-bms", Source: metric.BMS, Origin: driver.OriginSimulator, At: start,
		Values: map[metric.ID]float64{metric.BMSSOC: 60, metric.BMSVoltage: 26},
	}
	if err := eng.ObserveReading(ctx, reading); err != nil {
		t.Fatal(err)
	}
	clk.Advance(2*time.Minute + time.Second)
	if err := eng.Evaluate(ctx, clk.Now()); err != nil {
		t.Fatal(err)
	}
	if got := listEvents(t, db); len(got) != 0 {
		t.Fatalf("disconnect event before stabilize: %+v", got)
	}
	clk.Advance(31 * time.Second)
	if err := eng.Evaluate(ctx, clk.Now()); err != nil {
		t.Fatal(err)
	}
	got := listEvents(t, db)
	if len(got) != 1 || got[0].Code != CodeDeviceDisconnected || got[0].Device != "sim-bms" {
		t.Fatalf("events = %+v, want device_disconnected", got)
	}
	// Device answers again; reconnect closes the event and records recovery.
	reading.At = clk.Now()
	if err := eng.ObserveReading(ctx, reading); err != nil {
		t.Fatal(err)
	}
	clk.Advance(31 * time.Second)
	if err := eng.Evaluate(ctx, clk.Now()); err != nil {
		t.Fatal(err)
	}
	got = listEvents(t, db)
	if len(got) != 2 {
		t.Fatalf("events = %+v, want disconnect and reconnect", got)
	}
	for _, ev := range got {
		if ev.Code == CodeDeviceDisconnected && ev.Ongoing() {
			t.Error("disconnect event should be closed")
		}
	}
}

func TestEventRestoreDurationUsesReaderFormat(t *testing.T) {
	b := i18n.MustDefault()
	at := time.Date(2026, 6, 21, 12, 45, 0, 0, time.UTC)
	ev := Event{
		Code: CodeGridRestored, Level: LevelInfo, StartedAt: at,
		Params: map[string]any{"duration_seconds": 7200.0},
	}
	en := Sentence(b.For("en", time.UTC), ev)
	id := Sentence(b.For("id", time.UTC), ev)
	if !strings.Contains(en, "2 hours") || strings.Contains(en, "h0m") {
		t.Errorf("en restore sentence = %q", en)
	}
	if !strings.Contains(id, "2 jam") || strings.Contains(id, "h0m") {
		t.Errorf("id restore sentence = %q", id)
	}
}
