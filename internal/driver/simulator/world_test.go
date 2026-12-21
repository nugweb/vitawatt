package simulator

import (
	"context"
	"errors"
	"math"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/nugweb/vitawatt/internal/clock"
	"github.com/nugweb/vitawatt/internal/driver"
	"github.com/nugweb/vitawatt/internal/metric"
)

func testWorld(t *testing.T, start time.Time, opt Options) *World {
	t.Helper()
	if opt.Clock == nil {
		opt.Clock = clock.NewFake(start)
	}
	if opt.Location == nil {
		opt.Location = time.UTC
	}
	return NewWorld(opt)
}

func TestFortyEightHoursArePlausibleAndDeterministic(t *testing.T) {
	start := time.Date(2026, 12, 21, 0, 0, 0, 0, time.UTC)
	const seed = 42
	opt := Options{Seed: seed, InitialSOC: 0.5}
	a := testWorld(t, start, opt)
	b := testWorld(t, start, opt)
	other := testWorld(t, start, Options{Seed: seed + 1, InitialSOC: 0.5})

	var minSOC, maxSOC = 101.0, -1.0
	var prevSOC float64
	var sawPV, sawIncrease, sawDecrease bool
	var different bool

	for i := 0; i <= 48*12; i++ {
		at := start.Add(time.Duration(i) * 5 * time.Minute)
		sa := a.Sample(at)
		sb := b.Sample(at)
		if !reflect.DeepEqual(sa.Inverter, sb.Inverter) || !reflect.DeepEqual(sa.BMS, sb.BMS) {
			t.Fatalf("same seed diverged at %v", at)
		}
		so := other.Sample(at)
		if !reflect.DeepEqual(sa.Inverter, so.Inverter) {
			different = true
		}

		pv := sa.Inverter[metric.PVPower]
		h := localHour(at, time.UTC)
		if (h <= 6 || h >= 18) && pv != 0 {
			t.Fatalf("night PV at %v = %v, want 0", at, pv)
		}
		if pv > DefaultMPPTMaxW+1e-9 {
			t.Fatalf("PV at %v = %v above MPPT limit %v", at, pv, DefaultMPPTMaxW)
		}
		if pv > 0 {
			sawPV = true
		}

		soc := sa.BMS[metric.BMSSOC]
		if soc < 0 || soc > 100 {
			t.Fatalf("SOC at %v = %v out of range", at, soc)
		}
		if soc < minSOC {
			minSOC = soc
		}
		if soc > maxSOC {
			maxSOC = soc
		}
		if i > 0 && soc > prevSOC+0.01 {
			sawIncrease = true
		}
		if i > 0 && soc < prevSOC-0.01 {
			sawDecrease = true
		}
		prevSOC = soc

		// Cell voltages must track SOC and sum to the pack voltage.
		base := 3.00 + 0.45*soc/100
		var sum, cellMax, cellMin float64
		cellMax, cellMin = 0, 10
		for c := 1; c <= DefaultCellCount; c++ {
			v := sa.BMS[metric.CellVoltage(c)]
			if math.Abs(v-base) > 0.05 {
				t.Fatalf("cell %d at %v = %.3f, expected near %.3f for SOC %.1f", c, at, v, base, soc)
			}
			sum += v
			cellMax = math.Max(cellMax, v)
			cellMin = math.Min(cellMin, v)
		}
		if math.Abs(sa.BMS[metric.BMSVoltage]-sum) > 0.05 {
			t.Fatalf("pack voltage %.2f != sum of cells %.2f", sa.BMS[metric.BMSVoltage], sum)
		}
		if got := sa.BMS[metric.BMSCellDelta]; got > 0.05 {
			t.Fatalf("normal cell delta = %v, want small", got)
		}
	}

	if !sawPV {
		t.Error("simulator never produced solar power")
	}
	if maxSOC <= minSOC {
		t.Errorf("SOC never changed: min %v max %v", minSOC, maxSOC)
	}
	if !sawIncrease || !sawDecrease {
		t.Errorf("SOC movement: increase=%v decrease=%v; want both over 48h", sawIncrease, sawDecrease)
	}
	if !different {
		t.Error("different seeds produced identical output")
	}
}

func TestSOCFollowsEnergyBalanceWhenGridIsDown(t *testing.T) {
	start := time.Date(2026, 12, 21, 0, 0, 0, 0, time.UTC)
	w := testWorld(t, start, Options{
		Seed:       7,
		CapacityAh: 50,
		InitialSOC: 0.8,
		Scenarios:  []Scenario{ScenarioGridOutage},
	})
	prev := w.Sample(start)
	var drops, rises int
	for i := 1; i <= 24*12; i++ {
		at := start.Add(time.Duration(i) * 5 * time.Minute)
		cur := w.Sample(at)
		prevSOC := prev.BMS[metric.BMSSOC]
		if prev.Inverter[metric.PVPower] == 0 && prevSOC > 0.5 && cur.BMS[metric.BMSSOC] > prevSOC+0.01 {
			t.Fatalf("SOC rose at night at %v: %.2f -> %.2f", at, prevSOC, cur.BMS[metric.BMSSOC])
		}
		if prevSOC < 99.5 && prev.Inverter[metric.PVPower] > prev.Inverter[metric.OutputPower]+50 &&
			cur.BMS[metric.BMSSOC] < prevSOC-0.01 {
			t.Fatalf("SOC fell during PV surplus at %v: %.2f -> %.2f", at, prevSOC, cur.BMS[metric.BMSSOC])
		}
		if cur.BMS[metric.BMSSOC] < prevSOC-0.01 {
			drops++
		}
		if cur.BMS[metric.BMSSOC] > prevSOC+0.01 {
			rises++
		}
		prev = cur
	}
	if drops == 0 || rises == 0 {
		t.Errorf("expected both battery discharge and charge, drops=%d rises=%d", drops, rises)
	}
}

func TestScenariosChangeTheExpectedReadings(t *testing.T) {
	noon := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	clk := clock.NewFake(noon)
	base := testWorld(t, noon, Options{Clock: clk, InitialSOC: 0.6}).Sample(noon)
	basePack := base.BMS[metric.BMSVoltage]
	baseDelta := base.BMS[metric.BMSCellDelta]

	cases := []struct {
		name  Scenario
		check func(s Sample) bool
	}{
		{
			ScenarioGridOutage,
			func(s Sample) bool {
				return s.Inverter[metric.GridPresent] == 0 &&
					int(s.Inverter[metric.InvMode]) == metric.ModeBattery &&
					int(s.Inverter[metric.InvWarnings])&metric.WarnGridLost != 0
			},
		},
		{
			ScenarioBatteryLow,
			func(s Sample) bool {
				return s.BMS[metric.BMSSOC] <= 10 &&
					int(s.Inverter[metric.InvWarnings])&metric.WarnBatteryLow != 0 &&
					int(s.BMS[metric.BMSAlarms])&metric.AlarmCellUnder != 0 &&
					s.BMS[metric.BMSVoltage] < basePack
			},
		},
		{
			ScenarioInverterFault,
			func(s Sample) bool {
				return int(s.Inverter[metric.InvMode]) == metric.ModeFault &&
					s.Inverter[metric.InvFaultCode] != 0 &&
					int(s.Inverter[metric.InvWarnings])&metric.WarnFault != 0 &&
					s.Inverter[metric.OutputPower] == 0
			},
		},
		{
			ScenarioCellImbalance,
			func(s Sample) bool {
				return s.BMS[metric.BMSCellDelta] >= 0.1 &&
					s.BMS[metric.BMSCellDelta] > baseDelta &&
					int(s.BMS[metric.BMSAlarms])&metric.AlarmImbalance != 0 &&
					s.BMS[metric.BMSBalancing] == 1
			},
		},
		{
			ScenarioHighTemp,
			func(s Sample) bool {
				return s.Inverter[metric.InvTemperature] >= 60 &&
					s.BMS[metric.BMSTempPack1] >= 45 &&
					int(s.Inverter[metric.InvWarnings])&metric.WarnOverTemp != 0 &&
					int(s.BMS[metric.BMSAlarms])&metric.AlarmOverTemp != 0
			},
		},
	}
	for _, tc := range cases {
		t.Run(string(tc.name), func(t *testing.T) {
			clk := clock.NewFake(noon)
			w := testWorld(t, noon, Options{Clock: clk, InitialSOC: 0.6})
			w.SetScenario(tc.name, true)
			s := w.Sample(noon)
			if !tc.check(s) {
				t.Errorf("scenario %s did not produce the expected readings:\n%+v\n%+v", tc.name, s.Inverter, s.BMS)
			}
			w.SetScenario(tc.name, false)
		})
	}
}

func TestScenariosCanBeConfiguredUpFront(t *testing.T) {
	noon := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	w := testWorld(t, noon, Options{Scenarios: []Scenario{ScenarioGridOutage, ScenarioHighTemp}})
	s := w.Sample(noon)
	if s.Inverter[metric.GridPresent] != 0 || s.Inverter[metric.InvTemperature] < 60 {
		t.Errorf("configured scenarios were not active: grid=%v temp=%v",
			s.Inverter[metric.GridPresent], s.Inverter[metric.InvTemperature])
	}
}

func TestDisconnectedScenarioFailsPolls(t *testing.T) {
	noon := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	w := testWorld(t, noon, Options{})
	d := w.Driver(metric.Inverter)
	if _, err := d.Poll(context.Background()); err != nil {
		t.Fatalf("poll before disconnect: %v", err)
	}
	w.SetScenario(ScenarioDisconnected, true)
	if _, err := d.Poll(context.Background()); !errors.Is(err, ErrDisconnected) {
		t.Errorf("poll while disconnected = %v, want ErrDisconnected", err)
	}
	w.SetScenario(ScenarioDisconnected, false)
	if _, err := d.Poll(context.Background()); err != nil {
		t.Errorf("poll after reconnect: %v", err)
	}
}

func TestDriversDeclareExactlyWhatTheyReturn(t *testing.T) {
	noon := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	w := testWorld(t, noon, Options{})
	for _, source := range []metric.Source{metric.Inverter, metric.BMS} {
		d := w.Driver(source)
		caps := d.Capabilities()
		values, err := d.Poll(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if len(caps.All()) != len(values) {
			t.Errorf("%s capabilities = %d metrics, poll returned %d", source, len(caps.All()), len(values))
		}
		for id := range values {
			if !caps.Has(id) {
				t.Errorf("%s returned undeclared metric %s", source, id)
			}
		}
		for _, id := range caps.All() {
			if _, ok := values[id]; !ok {
				t.Errorf("%s declared %s but did not return it", source, id)
			}
		}
		if d.Info().Kind != source || d.Info().Support != driver.Verified {
			t.Errorf("%s info = %+v", source, d.Info())
		}
	}
}

func TestRegisterAddsSimulatorDrivers(t *testing.T) {
	noon := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	w := testWorld(t, noon, Options{})
	reg := driver.NewRegistry()
	Register(reg, w)
	names := reg.Names()
	if !reflect.DeepEqual(names, []string{"simulator", "simulator-bms"}) {
		t.Fatalf("registered names = %v", names)
	}
	inv, origin, err := reg.Open(context.Background(), driver.Config{Driver: "simulator"})
	if err != nil {
		t.Fatal(err)
	}
	if origin != driver.OriginSimulator || inv.Info().Kind != metric.Inverter {
		t.Errorf("inverter driver origin=%v info=%+v", origin, inv.Info())
	}
	bms, origin, err := reg.Open(context.Background(), driver.Config{Driver: "simulator-bms"})
	if err != nil {
		t.Fatal(err)
	}
	if origin != driver.OriginSimulator || bms.Info().Kind != metric.BMS {
		t.Errorf("bms driver origin=%v info=%+v", origin, bms.Info())
	}
}

func TestPI30ResponsesFollowWorldState(t *testing.T) {
	noon := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	w := testWorld(t, noon, Options{Scenarios: []Scenario{ScenarioGridOutage}})

	if p, ok := w.PI30Response("QPI"); !ok || p != "PI30" {
		t.Errorf("QPI = %q, %v", p, ok)
	}
	if p, ok := w.PI30Response("QMOD"); !ok || p != "B" {
		t.Errorf("QMOD during outage = %q, %v; want B", p, ok)
	}
	if p, ok := w.PI30Response("QPIWS"); !ok || len(p) != 32 || p[5] != '1' {
		t.Errorf("QPIWS = %q, %v", p, ok)
	}
	if p, ok := w.PI30Response("QPIGS"); !ok || len(strings.Fields(p)) != 21 {
		t.Errorf("QPIGS = %q, %v; want 21 fields", p, ok)
	}
	if _, ok := w.PI30Response("POP00"); ok {
		t.Error("a setter command must not be recognized by the read-only simulator")
	}
}

func TestSolarCoveringLoadIsNotGridMode(t *testing.T) {
	noon := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	clk := clock.NewFake(noon)
	w := testWorld(t, noon, Options{Clock: clk, Seed: 1, InitialSOC: 0.6})
	s := w.Sample(noon)
	if s.Inverter[metric.PVPower] <= s.Inverter[metric.OutputPower] {
		t.Fatalf("test needs solar above load: pv=%v load=%v", s.Inverter[metric.PVPower], s.Inverter[metric.OutputPower])
	}
	if int(s.Inverter[metric.InvMode]) != metric.ModeBattery {
		t.Errorf("mode with solar covering load = %v, want ModeBattery", s.Inverter[metric.InvMode])
	}
	if p, ok := w.PI30Response("QMOD"); !ok || p != "B" {
		t.Errorf("QMOD with solar covering load = %q, %v; want B", p, ok)
	}

	// At night the battery covers the load until its reserve; only when the
	// house actually draws from the grid does the mode become ModeGrid.
	night := time.Date(2026, 12, 21, 0, 0, 0, 0, time.UTC)
	clkNight := clock.NewFake(night)
	wGrid := testWorld(t, night, Options{Clock: clkNight, Seed: 1, InitialSOC: 0.6, Scenarios: []Scenario{ScenarioBatteryLow}})
	sGrid := wGrid.Sample(night)
	if sGrid.Inverter[metric.PVPower] != 0 || sGrid.Inverter[metric.GridPresent] != 1 {
		t.Fatalf("grid test setup: pv=%v grid=%v", sGrid.Inverter[metric.PVPower], sGrid.Inverter[metric.GridPresent])
	}
	if int(sGrid.Inverter[metric.InvMode]) != metric.ModeGrid {
		t.Errorf("mode while drawing from grid = %v, want ModeGrid", sGrid.Inverter[metric.InvMode])
	}
	if p, ok := wGrid.PI30Response("QMOD"); !ok || p != "L" {
		t.Errorf("QMOD while drawing from grid = %q, %v; want L", p, ok)
	}
}
