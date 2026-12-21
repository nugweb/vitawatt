// Package simulator produces a realistic, deterministic inverter and BMS data
// stream for the demo mode, tests, and development without hardware. The same
// World feeds both device kinds so their readings share one energy balance.
package simulator

import (
	"math"
	"sync"
	"time"

	"github.com/nugweb/vitawatt/internal/clock"
	"github.com/nugweb/vitawatt/internal/metric"
)

// Scenario names a condition that can be triggered in the simulator.
type Scenario string

const (
	// ScenarioGridOutage makes the grid disappear (PLN padam).
	ScenarioGridOutage Scenario = "grid_outage"
	// ScenarioBatteryLow drives the battery near empty.
	ScenarioBatteryLow Scenario = "battery_low"
	// ScenarioInverterFault puts the inverter into fault mode.
	ScenarioInverterFault Scenario = "inverter_fault"
	// ScenarioCellImbalance spreads the cell voltages apart.
	ScenarioCellImbalance Scenario = "cell_imbalance"
	// ScenarioHighTemp overheats the inverter and the battery.
	ScenarioHighTemp Scenario = "high_temp"
	// ScenarioDisconnected makes the driver fail its polls.
	ScenarioDisconnected Scenario = "disconnected"
)

// Defaults for the reference device profile.
const (
	DefaultMPPTMaxW     = 1120.0 // reference inverter's MPPT limit
	DefaultCapacityAh   = 200.0
	DefaultInitialSOC   = 0.6
	DefaultCellCount    = 8 // 8S LiFePO4, 25.6 V nominal
	NominalCellVoltage  = 3.2
	InverterRatingW     = 1200.0
	shedReserveSOC      = 0.10
	batteryLowSOC       = 0.08
	batteryLowCeiling   = 0.10
	simulationMaxStep   = time.Minute
	solarNoiseBucketSec = 300
	loadNoiseBucketSec  = 60
)

// Options configures a simulated world. Zero values take the defaults.
type Options struct {
	Seed       int64
	Clock      clock.Clock
	Location   *time.Location
	CapacityAh float64
	CellCount  int
	MPPTMaxW   float64
	InitialSOC float64
	Scenarios  []Scenario
}

func (o *Options) fill() {
	if o.Clock == nil {
		o.Clock = clock.Real{}
	}
	if o.Location == nil {
		o.Location = time.Local
	}
	if o.CapacityAh <= 0 {
		o.CapacityAh = DefaultCapacityAh
	}
	if o.CellCount <= 0 {
		o.CellCount = DefaultCellCount
	}
	if o.CellCount > 16 {
		o.CellCount = 16
	}
	if o.MPPTMaxW <= 0 {
		o.MPPTMaxW = DefaultMPPTMaxW
	}
	if o.InitialSOC < 0 || o.InitialSOC > 1 {
		o.InitialSOC = DefaultInitialSOC
	}
}

// World holds the simulated energy state shared by all simulated devices.
type World struct {
	mu        sync.Mutex
	opt       Options
	now       time.Time
	energyWh  float64
	scenarios map[Scenario]bool
	cycles    float64
}

// NewWorld returns a world initialized at the clock's current time.
func NewWorld(opt Options) *World {
	opt.fill()
	capacityWh := opt.CapacityAh * NominalCellVoltage * float64(opt.CellCount)
	w := &World{
		opt:       opt,
		now:       opt.Clock.Now(),
		energyWh:  opt.InitialSOC * capacityWh,
		scenarios: map[Scenario]bool{},
	}
	for _, s := range opt.Scenarios {
		w.scenarios[s] = true
	}
	if w.scenarios[ScenarioBatteryLow] {
		w.energyWh = batteryLowSOC * capacityWh
	}
	// A stable, seed-dependent cycle count keeps the BMS readings plausible.
	w.cycles = 120 + float64((hash64(uint64(opt.Seed)^0x51C1E5)>>8)%80) //nolint:gosec // seed bits are intentionally reinterpreted for hashing
	return w
}

// capacityWh is the usable pack energy at 100% SOC.
func (w *World) capacityWh() float64 {
	return w.opt.CapacityAh * NominalCellVoltage * float64(w.opt.CellCount)
}

// SetScenario turns a scenario on or off at the current simulated time.
func (w *World) SetScenario(s Scenario, on bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if on {
		w.scenarios[s] = true
		if s == ScenarioBatteryLow {
			w.energyWh = batteryLowSOC * w.capacityWh()
		}
	} else {
		delete(w.scenarios, s)
	}
}

// ClearScenarios removes every active scenario.
func (w *World) ClearScenarios() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.scenarios = map[Scenario]bool{}
}

// Disconnected reports whether the simulated device is supposed to be offline.
func (w *World) Disconnected() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.scenarios[ScenarioDisconnected]
}

// Sample is one synchronized reading of both simulated devices.
type Sample struct {
	At       time.Time
	Inverter map[metric.ID]float64
	BMS      map[metric.ID]float64
}

// Sample advances the energy balance to at and returns the current readings.
// Asking for a time at or before the last sample returns the current state
// without moving the simulation backwards.
func (w *World) Sample(at time.Time) Sample {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.advance(at)
	return w.snapshot(at)
}

func (w *World) advance(to time.Time) {
	if !to.After(w.now) {
		return
	}
	capWh := w.capacityWh()
	t := w.now
	for t.Before(to) {
		next := t.Add(simulationMaxStep)
		if next.After(to) {
			next = to
		}
		dtH := next.Sub(t).Hours()
		mid := t.Add(next.Sub(t) / 2)
		w.step(mid, dtH, capWh)
		t = next
	}
	w.now = to
}

func (w *World) step(mid time.Time, dtH, capWh float64) {
	pv := w.solarW(mid)
	load := w.loadW(mid)
	grid := !w.scenarios[ScenarioGridOutage]

	if surplus := pv - load; surplus > 0 {
		room := math.Max(0, capWh-w.energyWh)
		chargeWh := math.Min(surplus*dtH, room)
		w.energyWh += chargeWh
	} else {
		deficit := -surplus
		reserve := 0.0
		if grid {
			reserve = shedReserveSOC * capWh
		}
		avail := math.Max(0, w.energyWh-reserve)
		w.energyWh -= math.Min(deficit*dtH, avail)
	}
	if w.energyWh < 0 {
		w.energyWh = 0
	}
	if w.energyWh > capWh {
		w.energyWh = capWh
	}
	if w.scenarios[ScenarioBatteryLow] {
		if ceiling := batteryLowCeiling * capWh; w.energyWh > ceiling {
			w.energyWh = ceiling
		}
	}
}

// solarW is the daily PV curve: zero outside 06:00-18:00 local time, peaking at
// noon and never above the MPPT limit. Clouds scale it deterministically.
func (w *World) solarW(at time.Time) float64 {
	h := localHour(at, w.opt.Location)
	if h <= 6 || h >= 18 {
		return 0
	}
	curve := math.Sin(math.Pi * (h - 6) / 12)
	if curve <= 0 {
		return 0
	}
	n := unitNoise(w.opt.Seed, at, solarNoiseBucketSec, 1)
	power := w.opt.MPPTMaxW * curve * (0.75 + 0.25*n)
	if power > w.opt.MPPTMaxW {
		power = w.opt.MPPTMaxW
	}
	if power < 0 {
		return 0
	}
	return power
}

// loadW models the house: a small base load with morning and evening peaks.
func (w *World) loadW(at time.Time) float64 {
	h := localHour(at, w.opt.Location)
	dm := h - 7.5
	de := h - 19
	base := 220 + 120*math.Exp(-(dm*dm)/2) + 420*math.Exp(-(de*de)/3.5)
	n := unitNoise(w.opt.Seed, at, loadNoiseBucketSec, 2)
	load := base * (0.85 + 0.30*n)
	if load < 80 {
		return 80
	}
	return load
}

func (w *World) snapshot(at time.Time) Sample {
	capWh := w.capacityWh()
	soc := math.Max(0, math.Min(1, w.energyWh/capWh))
	if w.scenarios[ScenarioBatteryLow] && soc > batteryLowCeiling {
		soc = batteryLowCeiling
	}
	grid := !w.scenarios[ScenarioGridOutage]
	pv := w.solarW(w.now)
	load := w.loadW(w.now)

	var chargeW, dischargeW, unmetW, gridImportW float64
	if surplus := pv - load; surplus > 0 {
		if soc < 0.999 {
			chargeW = surplus
		}
	} else {
		deficit := -surplus
		reserve := 0.0
		if grid {
			reserve = shedReserveSOC
		}
		switch {
		case soc > reserve:
			dischargeW = deficit
		case grid:
			gridImportW = deficit
		default:
			unmetW = deficit
		}
	}
	servedW := load - unmetW

	inverter := map[metric.ID]float64{}
	bms := map[metric.ID]float64{}

	// Cells follow a monotonic OCV curve, with small fixed per-cell spread and
	// a wider spread while the imbalance scenario is active.
	baseCell := 3.00 + 0.45*soc
	cells := make([]float64, w.opt.CellCount)
	for i := range cells {
		jitter := (unitFixed(w.opt.Seed, uint64(i+1), 3) - 0.5) * 0.008
		cells[i] = baseCell + jitter
	}
	if w.scenarios[ScenarioCellImbalance] && len(cells) > 1 {
		cells[0] -= 0.07
		cells[len(cells)-1] += 0.07
		if len(cells) > 2 {
			cells[len(cells)/2] += 0.01
		}
	}
	var packV, cellMax, cellMin float64
	cellMax = cells[0]
	cellMin = cells[0]
	for i, v := range cells {
		packV += v
		cellMax = math.Max(cellMax, v)
		cellMin = math.Min(cellMin, v)
		bms[metric.CellVoltage(i+1)] = round3(v)
	}
	delta := cellMax - cellMin

	outputV := 230.0
	outputF := 50.0
	outputW := servedW
	if w.scenarios[ScenarioInverterFault] {
		outputW = 0
	}
	outputVA := outputW / 0.92
	outputLoad := math.Min(100, outputW/InverterRatingW*100)

	pvVoltage := 0.0
	pvCurrent := 0.0
	if pv > 0 {
		pvVoltage = 70 + 20*(pv/w.opt.MPPTMaxW)
		pvCurrent = pv / pvVoltage
	}

	// Grid mode means the house is really drawing power from the grid; solar
	// covering the load (with or without battery charging) is not grid mode.
	mode := metric.ModeBattery
	switch {
	case w.scenarios[ScenarioInverterFault]:
		mode = metric.ModeFault
	case gridImportW > 0.5:
		mode = metric.ModeGrid
	}

	var warnings int
	if !grid {
		warnings |= metric.WarnGridLost
	}
	if soc <= 0.15 {
		warnings |= metric.WarnBatteryLow
	}
	if soc >= 0.98 {
		warnings |= metric.WarnBatteryHigh
	}
	if w.scenarios[ScenarioHighTemp] {
		warnings |= metric.WarnOverTemp
	}
	if outputW > InverterRatingW {
		warnings |= metric.WarnOverload
	}
	if w.scenarios[ScenarioInverterFault] {
		warnings |= metric.WarnFault
	}
	faultCode := 0
	if w.scenarios[ScenarioInverterFault] {
		faultCode = 7
	}

	invTemp := 32 + 12*(outputW/InverterRatingW) + (unitNoise(w.opt.Seed, w.now, loadNoiseBucketSec, 4)-0.5)*3
	if w.scenarios[ScenarioHighTemp] {
		invTemp = 68
	}

	inverter[metric.GridVoltage] = 0.0
	inverter[metric.GridFrequency] = 0.0
	inverter[metric.GridPresent] = 0.0
	if grid {
		inverter[metric.GridVoltage] = 230.0
		inverter[metric.GridFrequency] = 50.0
		inverter[metric.GridPresent] = 1.0
	}
	inverter[metric.OutputVoltage] = outputV
	inverter[metric.OutputFrequency] = outputF
	inverter[metric.OutputPower] = round2(outputW)
	inverter[metric.OutputApparent] = round2(outputVA)
	inverter[metric.OutputLoad] = round2(outputLoad)
	inverter[metric.PVVoltage] = round2(pvVoltage)
	inverter[metric.PVCurrent] = round2(pvCurrent)
	inverter[metric.PVPower] = round2(pv)
	inverter[metric.InvBattVoltage] = round2(packV)
	inverter[metric.InvBattCharge] = round2(chargeW / packV)
	inverter[metric.InvBattDisch] = round2(dischargeW / packV)
	inverter[metric.InvBattSOC] = round2(soc * 100)
	inverter[metric.InvTemperature] = round2(invTemp)
	inverter[metric.InvMode] = float64(mode)
	inverter[metric.InvWarnings] = float64(warnings)
	inverter[metric.InvFaultCode] = float64(faultCode)

	var alarms int
	if soc <= 0.15 {
		alarms |= metric.AlarmCellUnder
	}
	if soc <= 0.10 {
		alarms |= metric.AlarmPackUnder
	}
	if soc >= 0.99 {
		alarms |= metric.AlarmCellOver | metric.AlarmPackOver
	}
	if w.scenarios[ScenarioCellImbalance] {
		alarms |= metric.AlarmImbalance
	}
	if w.scenarios[ScenarioHighTemp] {
		alarms |= metric.AlarmOverTemp
	}

	bms[metric.BMSVoltage] = round2(packV)
	bms[metric.BMSCurrent] = round2((chargeW - dischargeW) / packV)
	bms[metric.BMSPower] = round2(chargeW - dischargeW)
	bms[metric.BMSSOC] = round2(soc * 100)
	bms[metric.BMSSOH] = 98
	bms[metric.BMSRemainingAh] = round2(w.opt.CapacityAh * soc)
	bms[metric.BMSCapacityAh] = w.opt.CapacityAh
	bms[metric.BMSCycles] = w.cycles
	bms[metric.BMSCellMax] = round3(cellMax)
	bms[metric.BMSCellMin] = round3(cellMin)
	bms[metric.BMSCellDelta] = round3(delta)
	mosfetTemp := 30 + math.Abs(chargeW)/packV*0.5 + unitNoise(w.opt.Seed, w.now, loadNoiseBucketSec, 5)
	balancerTemp := 29 + unitNoise(w.opt.Seed, w.now, loadNoiseBucketSec, 6)
	packTemp1 := 28 + unitNoise(w.opt.Seed, w.now, loadNoiseBucketSec, 7)*2
	packTemp2 := 28 + unitNoise(w.opt.Seed, w.now, loadNoiseBucketSec, 8)*2
	if w.scenarios[ScenarioHighTemp] {
		mosfetTemp, balancerTemp, packTemp1, packTemp2 = 60, 58, 55, 52
	}
	bms[metric.BMSTempMOSFET] = round2(mosfetTemp)
	bms[metric.BMSTempBalancer] = round2(balancerTemp)
	bms[metric.BMSTempPack1] = round2(packTemp1)
	bms[metric.BMSTempPack2] = round2(packTemp2)
	bms[metric.BMSChargeMOSFET] = 1
	bms[metric.BMSDischMOSFET] = 1
	balancing := 0.0
	if w.scenarios[ScenarioCellImbalance] || (chargeW > 0 && soc > 0.95) {
		balancing = 1
	}
	bms[metric.BMSBalancing] = balancing
	bms[metric.BMSAlarms] = float64(alarms)

	return Sample{At: at, Inverter: inverter, BMS: bms}
}

func localHour(at time.Time, loc *time.Location) float64 {
	lt := at.In(loc)
	return float64(lt.Hour()) + float64(lt.Minute())/60 + float64(lt.Second())/3600
}

func round2(v float64) float64 { return math.Round(v*100) / 100 }
func round3(v float64) float64 { return math.Round(v*1000) / 1000 }

func hash64(x uint64) uint64 {
	x += 0x9E3779B97F4A7C15
	x = (x ^ (x >> 30)) * 0xBF58476D1CE4E5B9
	x = (x ^ (x >> 27)) * 0x94D049BB133111EB
	return x ^ (x >> 31)
}

// unitFixed returns a deterministic value in [0, 1) that does not depend on time.
func unitFixed(seed int64, a, salt uint64) float64 {
	bits := uint64(seed) //nolint:gosec // seed bits are intentionally reinterpreted for hashing
	h := hash64(bits ^ hash64(a*0x9E3779B97F4A7C15) ^ salt*0xBF58476D1CE4E5B9)
	return float64(h>>11) / float64(uint64(1)<<53)
}

// unitNoise returns a deterministic value in [0, 1) for a seed and time bucket.
func unitNoise(seed int64, at time.Time, bucketSec int64, salt uint64) float64 {
	bucket := uint64(at.Unix() / bucketSec) //nolint:gosec // timestamps since 1970 are non-negative
	return unitFixed(seed, bucket, salt)
}
