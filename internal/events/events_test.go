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

// conditionEvents lists the stored events without the battery mode changes,
// which a scenario may legitimately add next to the condition under test.
func conditionEvents(t *testing.T, db *store.DB) []Event {
	t.Helper()
	var out []Event
	for _, ev := range listEvents(t, db) {
		switch ev.Code {
		case CodeBatteryCharging, CodeBatteryDischarging, CodeBatteryIdle:
			continue
		}
		out = append(out, ev)
	}
	return out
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
			if got := conditionEvents(t, db); len(got) != 0 {
				t.Fatalf("event opened before the condition was stable: %+v", got)
			}
			clk.Advance(20 * time.Second)
			feed(t, eng, world.Sample(clk.Now()))
			clk.Advance(15 * time.Second)
			feed(t, eng, world.Sample(clk.Now()))
			got := conditionEvents(t, db)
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
	if !strings.Contains(en, "19%") || !strings.Contains(en, "Battery is at") {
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

func feedBMSPower(t *testing.T, eng *Engine, clk *clock.Fake, power float64) {
	t.Helper()
	err := eng.ObserveReading(context.Background(), driver.Reading{
		Device: "bms", Source: metric.BMS, Origin: driver.OriginReal, At: clk.Now(),
		Values: map[metric.ID]float64{metric.BMSPower: power, metric.BMSSOC: 52},
	})
	if err != nil {
		t.Fatal(err)
	}
}

func batteryModeCodes(t *testing.T, db *store.DB) []string {
	t.Helper()
	var codes []string
	for _, ev := range listEvents(t, db) {
		switch ev.Code {
		case CodeBatteryCharging, CodeBatteryDischarging, CodeBatteryIdle:
			codes = append([]string{ev.Code}, codes...) // List is newest first
		}
	}
	return codes
}

func TestBatteryModeChangesAreRecordedOncePerStableChange(t *testing.T) {
	eng, clk, db := newTestEngine(t, time.Date(2026, 6, 21, 12, 0, 0, 0, time.UTC))
	step := func(power float64, d time.Duration) {
		t.Helper()
		feedBMSPower(t, eng, clk, power)
		clk.Advance(d)
	}

	// The first reading only sets the baseline; sensor flicker stays silent.
	step(0, 5*time.Second)
	for i := 0; i < 6; i++ {
		step(2, 5*time.Second)
		step(0, 5*time.Second)
	}
	if got := batteryModeCodes(t, db); len(got) != 0 {
		t.Fatalf("idle flicker recorded %v", got)
	}

	// Discharging shorter than the stabilize period is ignored.
	step(-230, 10*time.Second)
	step(0, 5*time.Second)
	if got := batteryModeCodes(t, db); len(got) != 0 {
		t.Fatalf("short discharge recorded %v", got)
	}

	// A stable discharge is recorded once, however long it lasts.
	for i := 0; i < 12; i++ {
		step(-230+float64(i), 5*time.Second)
	}
	step(0, 5*time.Second) // back to idle, but not yet stable
	if got := batteryModeCodes(t, db); len(got) != 1 || got[0] != CodeBatteryDischarging {
		t.Fatalf("after discharge = %v", got)
	}

	// Idle, then charging directly after a stable idle, then discharging.
	for i := 0; i < 8; i++ {
		step(0, 5*time.Second)
	}
	for i := 0; i < 8; i++ {
		step(150, 5*time.Second)
	}
	for i := 0; i < 8; i++ {
		step(-90, 5*time.Second)
	}
	want := []string{CodeBatteryDischarging, CodeBatteryIdle, CodeBatteryCharging, CodeBatteryDischarging}
	got := batteryModeCodes(t, db)
	if len(got) != len(want) {
		t.Fatalf("modes = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("modes = %v, want %v", got, want)
		}
	}
}

func TestBatteryModeEventReadsWithoutPowerFigure(t *testing.T) {
	bundle, err := i18n.Default()
	if err != nil {
		t.Fatal(err)
	}
	ev := Event{
		Code: CodeBatteryCharging, Level: LevelInfo,
		StartedAt: time.Date(2026, 6, 21, 12, 0, 0, 0, time.UTC),
		Params:    map[string]any{"soc": 52.0},
	}
	for lang, wants := range map[string][]string{
		"en": {"started charging", "52%"},
		"id": {"mulai mengisi", "52%"},
	} {
		text := Sentence(bundle.For(lang, time.UTC), ev)
		for _, w := range wants {
			if !strings.Contains(text, w) {
				t.Errorf("%s sentence %q misses %q", lang, text, w)
			}
		}
		if strings.Contains(text, " W") {
			t.Errorf("%s sentence %q carries a power value", lang, text)
		}
	}
}

func TestBatteryChargingEventNamesTheSourceOnlyWhenKnown(t *testing.T) {
	bundle, err := i18n.Default()
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name     string
		inverter map[metric.ID]float64
		source   string
		en, id   string
	}{
		{"bms only", nil, "", "started charging at", "mulai mengisi pukul"},
		{"solar", map[metric.ID]float64{metric.PVPower: 600, metric.GridPresent: 1}, "solar", "from the solar panels", "dari panel surya"},
		{"grid", map[metric.ID]float64{metric.PVPower: 0, metric.GridPresent: 1}, "grid", "from the grid", "dari PLN"},
		{"no solar, no grid", map[metric.ID]float64{metric.PVPower: 0, metric.GridPresent: 0}, "", "started charging at", "mulai mengisi pukul"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			eng, clk, db := newTestEngine(t, time.Date(2026, 6, 21, 12, 0, 0, 0, time.UTC))
			ctx := context.Background()
			if tc.inverter != nil {
				if err := eng.ObserveReading(ctx, driver.Reading{Device: "inv", Source: metric.Inverter, At: clk.Now(), Values: tc.inverter}); err != nil {
					t.Fatal(err)
				}
			}
			feedBMSPower(t, eng, clk, 0) // baseline: idle
			for i := 0; i < 8; i++ {
				clk.Advance(5 * time.Second)
				feedBMSPower(t, eng, clk, 300)
			}
			var ev Event
			for _, e := range listEvents(t, db) {
				if e.Code == CodeBatteryCharging {
					ev = e
				}
			}
			if ev.ID == 0 {
				t.Fatal("no battery_charging event")
			}
			if got := strParam(ev.Params, "source"); got != tc.source {
				t.Errorf("source = %q, want %q", got, tc.source)
			}
			if text := Sentence(bundle.For("en", time.UTC), ev); !strings.Contains(text, tc.en) {
				t.Errorf("en sentence %q misses %q", text, tc.en)
			}
			if text := Sentence(bundle.For("id", time.UTC), ev); !strings.Contains(text, tc.id) {
				t.Errorf("id sentence %q misses %q", text, tc.id)
			}
		})
	}
}

func TestCellImbalanceSentenceUsesMillivolts(t *testing.T) {
	b := i18n.MustDefault()
	ev := Event{Code: CodeCellImbalance, Level: LevelWarning, StartedAt: time.Date(2026, 6, 21, 12, 0, 0, 0, time.UTC), Params: map[string]any{"delta_v": 0.13}}
	for _, lang := range []string{"en", "id"} {
		if text := Sentence(b.For(lang, time.UTC), ev); !strings.Contains(text, "130 mV") {
			t.Errorf("%s sentence = %q, want 130 mV", lang, text)
		}
	}
}
