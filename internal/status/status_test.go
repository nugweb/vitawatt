package status_test

import (
	"testing"
	"time"

	"github.com/nugweb/vitawatt/internal/clock"
	"github.com/nugweb/vitawatt/internal/driver"
	"github.com/nugweb/vitawatt/internal/driver/simulator"
	"github.com/nugweb/vitawatt/internal/i18n"
	"github.com/nugweb/vitawatt/internal/metric"
	"github.com/nugweb/vitawatt/internal/status"
)

func simValues(t *testing.T, at time.Time, scenario simulator.Scenario, disconnect bool) (map[metric.ID]float64, []status.Device) {
	t.Helper()
	world := simulator.NewWorld(simulator.Options{
		Seed: 42, Clock: clock.NewFake(at), Location: time.UTC, InitialSOC: 0.6,
	})
	if scenario != "" {
		world.SetScenario(scenario, true)
	}
	s := world.Sample(at)
	values := map[metric.ID]float64{}
	for k, v := range s.Inverter {
		values[k] = v
	}
	for k, v := range s.BMS {
		values[k] = v
	}
	devices := []status.Device{
		{ID: "inv", Source: metric.Inverter, State: driver.StateConnected, LastSuccess: at},
		{ID: "bms", Source: metric.BMS, State: driver.StateConnected, LastSuccess: at},
	}
	if disconnect {
		for i := range devices {
			devices[i].State = driver.StateDisconnected
			devices[i].LastSuccess = at.Add(-3 * time.Minute)
		}
	}
	return values, devices
}

func TestSimulatorScenariosProduceDistinctStatusInBothLanguages(t *testing.T) {
	at := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	cases := []struct {
		name       string
		scenario   simulator.Scenario
		disconnect bool
		level      status.Level
		icon       string
		key        string
	}{
		{"normal", "", false, status.LevelOK, "circle-check", ""},
		{"grid outage", simulator.ScenarioGridOutage, false, status.LevelWarn, "plug-zap", "status.grid_outage"},
		{"battery low", simulator.ScenarioBatteryLow, false, status.LevelDanger, "battery-warning", "status.battery_critical"},
		{"inverter fault", simulator.ScenarioInverterFault, false, status.LevelDanger, "octagon-alert", "status.inverter_fault"},
		{"disconnected", "", true, status.LevelWarn, "plug-zap", "status.disconnected_since"},
		{"cell imbalance", simulator.ScenarioCellImbalance, false, status.LevelWarn, "triangle-alert", "status.cell_imbalance"},
		{"high temp", simulator.ScenarioHighTemp, false, status.LevelWarn, "thermometer", "status.overtemperature"},
	}
	bundle := i18n.MustDefault()
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			values, devices := simValues(t, at, tc.scenario, tc.disconnect)
			report := status.Analyze(status.Input{
				Now: at, Values: values, Devices: devices,
				Production:  status.EnergyValue{Available: true, Wh: 3000},
				Consumption: status.EnergyValue{Available: true, Wh: 6000},
			})
			if report.Condition.Level != tc.level || report.Condition.Icon != tc.icon {
				t.Fatalf("condition = %+v, want level=%s icon=%s", report.Condition, tc.level, tc.icon)
			}
			if tc.key != "" && report.Condition.Key != tc.key {
				t.Fatalf("key = %q, want %q", report.Condition.Key, tc.key)
			}
			if report.Condition.Key == "" {
				t.Fatal("condition key is empty")
			}
			en := renderCondition(bundle, "en", report.Condition)
			id := renderCondition(bundle, "id", report.Condition)
			for _, text := range []string{en, id} {
				if text == "" || text[0] == '[' && text[len(text)-1] == ']' {
					t.Errorf("untranslated condition: %q", text)
				}
			}
			if en == id {
				t.Errorf("en and id rendered identically: %q", en)
			}
		})
	}
}

func TestChargingStatusNamesOnlyAKnownSource(t *testing.T) {
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	cases := []struct {
		name   string
		values map[metric.ID]float64
		key    string
	}{
		{"bms only", map[metric.ID]float64{metric.BMSPower: 124}, "status.ok_charging"},
		{"solar", map[metric.ID]float64{metric.BMSPower: 124, metric.PVPower: 300, metric.GridPresent: 1}, "status.ok_charging_solar"},
		{"grid at night", map[metric.ID]float64{metric.BMSPower: 124, metric.PVPower: 0, metric.GridPresent: 1}, "status.ok_charging_grid"},
		{"mostly grid", map[metric.ID]float64{metric.BMSPower: 124, metric.PVPower: 5, metric.GridPresent: 1}, "status.ok_charging_grid"},
		{"mostly grid by inverter current", map[metric.ID]float64{metric.InvBattCharge: 5, metric.InvBattVoltage: 27, metric.PVPower: 5, metric.GridPresent: 1}, "status.ok_charging_grid"},
		{"no solar and grid unknown", map[metric.ID]float64{metric.BMSPower: 124, metric.PVPower: 0}, "status.ok_charging"},
	}
	bundle := i18n.MustDefault()
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			report := status.Analyze(status.Input{Now: now, Values: tc.values, Devices: []status.Device{
				{ID: "bms", Source: metric.BMS, State: driver.StateConnected, LastSuccess: now},
			}})
			if report.Condition.Key != tc.key {
				t.Fatalf("key = %q, want %q", report.Condition.Key, tc.key)
			}
			if en, id := renderCondition(bundle, "en", report.Condition), renderCondition(bundle, "id", report.Condition); en == id {
				t.Errorf("en and id rendered identically: %q", en)
			}
		})
	}
}

// A BMS flickers between 0 and one 0.1 A step while nothing flows; that noise
// must not read as charging or discharging.
func TestBatteryIdleBand(t *testing.T) {
	now := time.Date(2026, 12, 23, 3, 0, 0, 0, time.UTC)
	cases := []struct {
		name        string
		power       float64
		charging    bool
		discharging bool
	}{
		{"zero", 0, false, false},
		{"one current step", 2, false, false},
		{"one current step negative", -2, false, false},
		{"edge", metric.BatteryIdleWatts, false, false},
		{"two steps", 5, true, false},
		{"two steps negative", -5, false, true},
		{"real load", -124, false, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			report := status.Analyze(status.Input{Now: now,
				Values: map[metric.ID]float64{metric.BMSPower: tc.power, metric.BMSSOC: 31},
				Devices: []status.Device{
					{ID: "bms", Source: metric.BMS, State: driver.StateConnected, LastSuccess: now},
				}})
			if report.BatteryCharging != tc.charging || report.BatteryDischarging != tc.discharging {
				t.Fatalf("power %v: charging=%v discharging=%v, want %v/%v",
					tc.power, report.BatteryCharging, report.BatteryDischarging, tc.charging, tc.discharging)
			}
		})
	}
}

func renderCondition(b *i18n.Bundle, lang string, c status.Condition) string {
	args := make([]any, 0, len(c.Params)*2)
	for k, v := range c.Params {
		switch x := v.(type) {
		case time.Time:
			v = b.For(lang, time.UTC).Time(x)
		case time.Duration:
			v = b.For(lang, time.UTC).Duration(x)
		}
		args = append(args, k, v)
	}
	return b.For(lang, time.UTC).T(c.Key, args...)
}

func TestStaleAndNoDataRules(t *testing.T) {
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	values, devices := simValues(t, now.Add(-30*time.Second), "", false)
	devices[0].State = driver.StateStale
	devices[1].State = driver.StateStale
	for i := range devices {
		devices[i].LastSuccess = now.Add(-30 * time.Second)
	}
	report := status.Analyze(status.Input{Now: now, Values: values, Devices: devices})
	if !report.Stale || report.Condition.Key != "status.stale" || report.Condition.Level != status.LevelWarn {
		t.Errorf("stale report = stale:%v condition:%+v", report.Stale, report.Condition)
	}

	empty := status.Analyze(status.Input{Now: now})
	if empty.Condition.Key != "status.no_data" || empty.Condition.Level != status.LevelWarn {
		t.Errorf("empty report condition = %+v", empty.Condition)
	}
}

func TestEstimateRuntimeManualCases(t *testing.T) {
	cases := []struct {
		remainingWh, loadW float64
		want               time.Duration
		ok                 bool
	}{
		{3000, 500, 6 * time.Hour, true},
		{2560, 640, 4 * time.Hour, true},
		{0, 500, 0, false},
		{3000, 0, 0, false},
		{3000, -10, 0, false},
	}
	for _, tc := range cases {
		got, ok := status.EstimateRuntime(tc.remainingWh, tc.loadW)
		if got != tc.want || ok != tc.ok {
			t.Errorf("EstimateRuntime(%v,%v) = %v,%v want %v,%v", tc.remainingWh, tc.loadW, got, ok, tc.want, tc.ok)
		}
	}
}

func TestSolarShareAndRuntimeFromValues(t *testing.T) {
	now := time.Date(2026, 12, 21, 14, 0, 0, 0, time.UTC)
	values := map[metric.ID]float64{
		metric.PVPower:        800,
		metric.OutputPower:    400,
		metric.GridPresent:    1,
		metric.BMSSOC:         50,
		metric.BMSRemainingAh: 100,
		metric.BMSVoltage:     25.6,
		metric.BMSPower:       100,
	}
	devices := []status.Device{{ID: "meta", Source: metric.Inverter, State: driver.StateConnected, LastSuccess: now}}
	report := status.Analyze(status.Input{
		Now: now, Values: values, Devices: devices,
		AvgLoadW: 500, AvgLoadKnown: true,
		Production:  status.EnergyValue{Available: true, Wh: 5000},
		Consumption: status.EnergyValue{Available: true, Wh: 8000},
	})
	// 100 Ah * 25.6 V = 2560 Wh; 2560 / 500 = 5.12 h.
	wantRuntime := time.Duration(2560.0 / 500.0 * float64(time.Hour))
	if !report.RuntimeKnown || report.Runtime != wantRuntime {
		t.Errorf("runtime = %v known=%v, want %v", report.Runtime, report.RuntimeKnown, wantRuntime)
	}
	if !report.SolarShareKnown || report.SolarSharePercent < 62.49 || report.SolarSharePercent > 62.51 {
		t.Errorf("solar share = %v known=%v", report.SolarSharePercent, report.SolarShareKnown)
	}
	if !report.BatteryCharging {
		t.Error("battery should be charging")
	}
}

func TestPartialMetricsDoNotInventValues(t *testing.T) {
	now := time.Date(2026, 12, 21, 14, 0, 0, 0, time.UTC)
	values := map[metric.ID]float64{metric.PVPower: 650}
	devices := []status.Device{{ID: "inv", Source: metric.Inverter, State: driver.StateConnected, LastSuccess: now}}
	report := status.Analyze(status.Input{Now: now, Values: values, Devices: devices})
	if _, ok := report.Value(metric.BMSSOC); ok {
		t.Error("unsupported SOC appeared")
	}
	if report.SOCKnown || report.RuntimeKnown || report.SolarShareKnown {
		t.Error("derived values should be unavailable for partial metrics")
	}
	if report.Condition.Level != status.LevelOK {
		t.Errorf("partial metrics condition = %+v", report.Condition)
	}
}

func TestInUseDeviceGetsPlainLanguageStatus(t *testing.T) {
	now := time.Date(2026, 6, 21, 19, 0, 0, 0, time.UTC)
	r := status.Analyze(status.Input{
		Now: now,
		Devices: []status.Device{{
			ID: "bms-1", Name: "Battery monitor", Source: metric.BMS,
			State: driver.StateDisconnected, LastSuccess: now.Add(-time.Minute),
			Err: "ant-ble: device is already connected to another client; disconnect the desktop or phone BMS app and try again",
		}},
	})
	if r.Condition.Key != "status.device_in_use" {
		t.Fatalf("condition = %+v, want status.device_in_use", r.Condition)
	}
	if r.Condition.Params["device"] != "Battery monitor" {
		t.Errorf("device param = %v", r.Condition.Params["device"])
	}
}
