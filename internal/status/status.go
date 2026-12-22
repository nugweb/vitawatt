// Package status turns normalized device readings into the plain-language
// condition shown on the home page, along with the small derived values
// (battery runtime and solar share) that need a single, testable rule.
package status

import (
	"context"
	"math"
	"strings"
	"time"

	"github.com/nugweb/vitawatt/internal/driver"
	"github.com/nugweb/vitawatt/internal/metric"
)

// Level is the overall condition of the system.
type Level string

const (
	LevelOK     Level = "ok"
	LevelWarn   Level = "warn"
	LevelDanger Level = "danger"
)

// Condition is a code plus parameters and the visual language that goes with
// it. The web layer translates Key with the reader's language.
type Condition struct {
	Level  Level
	Icon   string
	Key    string
	Params map[string]any
}

// Device is one connected device's health as the status engine sees it.
type Device struct {
	ID          string
	Name        string
	Source      metric.Source
	State       driver.State
	LastSuccess time.Time
	Err         string
}

// EnergyValue distinguishes a measured zero from missing data.
type EnergyValue struct {
	Available bool
	Wh        float64
}

// Input is everything needed to derive the home-page report. Missing metrics
// simply stay absent; they are never replaced with zeros.
type Input struct {
	Now               time.Time
	Values            map[metric.ID]float64
	Devices           []Device
	Demo              bool
	AvgLoadW          float64
	AvgLoadKnown      bool
	Production        EnergyValue
	Consumption       EnergyValue
	GridImport        EnergyValue
	GridOutageSince   time.Time
	StaleAfter        time.Duration
	DisconnectedAfter time.Duration
}

// Source supplies one current snapshot. Implementations may read the
// supervisor or a fake in tests.
type Source interface {
	Snapshot(ctx context.Context) (Input, error)
}

// Report is the derived state rendered by the home page and its live stream.
type Report struct {
	Now                time.Time
	Values             map[metric.ID]float64
	Devices            []Device
	Demo               bool
	Condition          Condition
	Stale              bool
	StaleAge           time.Duration
	Disconnected       bool
	LastUpdate         time.Time
	AvgLoadW           float64
	AvgLoadKnown       bool
	Runtime            time.Duration
	RuntimeKnown       bool
	RemainingWh        float64
	BatterySOC         float64
	SOCKnown           bool
	BatteryCharging    bool
	BatteryDischarging bool
	GridPresent        bool
	GridPresentKnown   bool
	GridOutage         bool
	GridOutageSince    time.Time
	InverterMode       int
	ModeKnown          bool
	Production         EnergyValue
	Consumption        EnergyValue
	GridImport         EnergyValue
	SolarSharePercent  float64
	SolarShareKnown    bool
}

// Value returns a metric value and whether it was actually reported.
func (r Report) Value(id metric.ID) (float64, bool) {
	v, ok := r.Values[id]
	return v, ok
}

// EstimateRuntime implements the home-page rule: remaining energy divided by
// the average household load over the recent window.
func EstimateRuntime(remainingWh, avgLoadW float64) (time.Duration, bool) {
	if remainingWh <= 0 || avgLoadW <= 0 || math.IsNaN(remainingWh) || math.IsNaN(avgLoadW) {
		return 0, false
	}
	hours := remainingWh / avgLoadW
	if math.IsInf(hours, 0) || hours > 24*365*10 {
		return 0, false
	}
	return time.Duration(hours * float64(time.Hour)), true
}

// Analyze applies the status rules in priority order.
func Analyze(in Input) Report {
	now := in.Now
	if now.IsZero() {
		now = time.Now()
	}
	staleAfter := in.StaleAfter
	if staleAfter <= 0 {
		staleAfter = 15 * time.Second
	}
	disconnectedAfter := in.DisconnectedAfter
	if disconnectedAfter <= 0 {
		disconnectedAfter = 2 * time.Minute
	}
	values := make(map[metric.ID]float64, len(in.Values))
	for k, v := range in.Values {
		if !math.IsNaN(v) && !math.IsInf(v, 0) {
			values[k] = v
		}
	}
	r := Report{
		Now:             now,
		Values:          values,
		Devices:         append([]Device(nil), in.Devices...),
		Demo:            in.Demo,
		Production:      in.Production,
		Consumption:     in.Consumption,
		GridImport:      in.GridImport,
		AvgLoadW:        in.AvgLoadW,
		AvgLoadKnown:    in.AvgLoadKnown,
		GridOutageSince: in.GridOutageSince,
	}

	// Device freshness and last update time.
	var latest time.Time
	for _, d := range r.Devices {
		if d.LastSuccess.After(latest) {
			latest = d.LastSuccess
		}
	}
	r.LastUpdate = latest
	anyDevice := len(r.Devices) > 0
	inUseDevice := ""
	for _, d := range r.Devices {
		age := now.Sub(d.LastSuccess)
		if d.Err != "" && strings.Contains(d.Err, "already connected to another client") {
			if inUseDevice == "" {
				inUseDevice = d.Name
				if inUseDevice == "" {
					inUseDevice = d.ID
				}
			}
		}
		if d.State == driver.StateDisconnected || d.LastSuccess.IsZero() || age > disconnectedAfter {
			r.Disconnected = true
			continue
		}
		if d.State == driver.StateStale || age > staleAfter {
			r.Stale = true
			if age > r.StaleAge {
				r.StaleAge = age
			}
		}
	}
	if !latest.IsZero() {
		age := now.Sub(latest)
		if age > staleAfter && !r.Disconnected {
			r.Stale = true
			if age > r.StaleAge {
				r.StaleAge = age
			}
		}
	}

	// Derived readings that drive both cards and sentences.
	gp, gpOK := values[metric.GridPresent]
	warnings, hasWarnings := values[metric.InvWarnings]
	alarms, hasAlarms := values[metric.BMSAlarms]
	faultCode, hasFaultCode := values[metric.InvFaultCode]
	mode, hasMode := values[metric.InvMode]
	if hasMode {
		r.ModeKnown = true
		r.InverterMode = int(math.Round(mode))
	}
	if gpOK {
		r.GridPresentKnown = true
		r.GridPresent = gp != 0
	}
	if (gpOK && gp == 0) || (hasWarnings && int(warnings)&metric.WarnGridLost != 0) {
		r.GridOutage = true
	}

	soc, socOK := values[metric.BMSSOC]
	if !socOK {
		soc, socOK = values[metric.InvBattSOC]
	}
	if socOK {
		r.SOCKnown = true
		r.BatterySOC = soc
	}
	if power, ok := values[metric.BMSPower]; ok {
		if power > metric.BatteryIdleWatts {
			r.BatteryCharging = true
		}
		if power < -metric.BatteryIdleWatts {
			r.BatteryDischarging = true
		}
	} else {
		charge, hasCharge := values[metric.InvBattCharge]
		disch, hasDisch := values[metric.InvBattDisch]
		if hasCharge && charge > 0.05 {
			r.BatteryCharging = true
		}
		if hasDisch && disch > 0.05 {
			r.BatteryDischarging = true
		}
	}
	if !r.BatteryCharging && !r.BatteryDischarging && (socOK || hasPower(values)) {
		pv, pvOK := values[metric.PVPower]
		load, loadOK := values[metric.OutputPower]
		if pvOK && loadOK && pv > load && pv > 1 {
			r.BatteryCharging = true
		}
	}

	// Remaining energy and runtime estimate.
	if remainingAh, ok := values[metric.BMSRemainingAh]; ok {
		voltage, vOK := values[metric.BMSVoltage]
		if !vOK {
			voltage, _ = values[metric.InvBattVoltage]
		}
		if vOK && voltage > 0 {
			r.RemainingWh = remainingAh * voltage
		}
	} else if socOK {
		if capacity, ok := values[metric.BMSCapacityAh]; ok {
			voltage, vOK := values[metric.BMSVoltage]
			if !vOK {
				voltage, _ = values[metric.InvBattVoltage]
			}
			if vOK && voltage > 0 {
				r.RemainingWh = soc / 100 * capacity * voltage
			}
		}
	}
	if in.AvgLoadKnown {
		if dur, ok := EstimateRuntime(r.RemainingWh, in.AvgLoadW); ok {
			r.Runtime = dur
			r.RuntimeKnown = true
		}
	}
	if r.Production.Available && r.Consumption.Available && r.Consumption.Wh > 0 {
		share := r.Production.Wh / r.Consumption.Wh * 100
		if share > 100 {
			share = 100
		}
		if share < 0 {
			share = 0
		}
		r.SolarSharePercent = share
		r.SolarShareKnown = true
	}

	// Priority order: freshness, faults, battery protection, grid outage,
	// environmental warnings, then normal operating states.
	switch {
	case inUseDevice != "":
		r.Condition = Condition{Level: LevelWarn, Icon: "bluetooth-off", Key: "status.device_in_use",
			Params: map[string]any{"device": inUseDevice}}
	case r.Disconnected:
		if !latest.IsZero() {
			r.Condition = Condition{Level: LevelWarn, Icon: "plug-zap", Key: "status.disconnected_since",
				Params: map[string]any{"since": latest}}
		} else {
			r.Condition = Condition{Level: LevelWarn, Icon: "plug-zap", Key: "status.disconnected"}
		}
	case len(values) == 0 && anyDevice:
		r.Condition = Condition{Level: LevelWarn, Icon: "clock", Key: "status.no_data"}
	case r.Stale:
		r.Condition = Condition{Level: LevelWarn, Icon: "clock", Key: "status.stale",
			Params: map[string]any{"age": r.StaleAge}}
	case (hasMode && int(math.Round(mode)) == metric.ModeFault) ||
		(hasFaultCode && faultCode != 0) ||
		(hasWarnings && int(warnings)&metric.WarnFault != 0):
		r.Condition = Condition{Level: LevelDanger, Icon: "octagon-alert", Key: "status.inverter_fault"}
	case hasAlarms && int(alarms)&metric.AlarmShortCircuit != 0:
		r.Condition = Condition{Level: LevelDanger, Icon: "octagon-alert", Key: "status.bms_protection"}
	case socOK && (soc <= 10 || (hasAlarms && int(alarms)&(metric.AlarmPackUnder|metric.AlarmCellUnder) != 0)):
		r.Condition = Condition{Level: LevelDanger, Icon: "battery-warning", Key: "status.battery_critical"}
	case r.GridOutage:
		c := Condition{Level: LevelWarn, Icon: "plug-zap", Key: "status.grid_outage"}
		switch {
		case r.RuntimeKnown && !r.GridOutageSince.IsZero():
			c.Key = "status.grid_outage_runtime"
			c.Params = map[string]any{"duration": r.Runtime, "since": r.GridOutageSince}
		case r.RuntimeKnown:
			c.Key = "status.grid_outage_runtime_only"
			c.Params = map[string]any{"duration": r.Runtime}
		case !r.GridOutageSince.IsZero():
			c.Key = "status.grid_outage_since"
			c.Params = map[string]any{"since": r.GridOutageSince}
		}
		r.Condition = c
	case (socOK && soc < 20) || (hasWarnings && int(warnings)&metric.WarnBatteryLow != 0) ||
		(hasAlarms && int(alarms)&metric.AlarmCellUnder != 0):
		r.Condition = Condition{Level: LevelWarn, Icon: "battery-low", Key: "status.battery_low"}
	case (hasWarnings && int(warnings)&metric.WarnOverTemp != 0) ||
		(hasAlarms && int(alarms)&metric.AlarmOverTemp != 0):
		r.Condition = Condition{Level: LevelWarn, Icon: "thermometer", Key: "status.overtemperature"}
	case (hasAlarms && int(alarms)&metric.AlarmImbalance != 0) ||
		(valueAtLeast(values, metric.BMSCellDelta, 0.05)):
		r.Condition = Condition{Level: LevelWarn, Icon: "triangle-alert", Key: "status.cell_imbalance"}
	case len(values) == 0:
		r.Condition = Condition{Level: LevelWarn, Icon: "clock", Key: "status.no_data"}
	case r.BatteryCharging:
		r.Condition = Condition{Level: LevelOK, Icon: "circle-check", Key: chargingKey(values, r.GridPresent)}
	case r.BatteryDischarging || (hasMode && int(math.Round(mode)) == metric.ModeBattery):
		r.Condition = Condition{Level: LevelOK, Icon: "circle-check", Key: "status.ok_battery"}
	case gpOK && gp != 0:
		r.Condition = Condition{Level: LevelOK, Icon: "circle-check", Key: "status.ok_grid"}
	default:
		r.Condition = Condition{Level: LevelOK, Icon: "circle-check", Key: "status.ok_normal"}
	}
	return r
}

// Charging sources reported by ChargingSource.
const (
	SourceSolar = "solar"
	SourceGrid  = "grid"
)

// ChargingSource names where the battery charge comes from, or returns an
// empty string when the readings do not support an answer. A BMS alone cannot
// tell solar from grid, so that case stays neutral.
func ChargingSource(values map[metric.ID]float64, gridPresent bool) string {
	pv, ok := values[metric.PVPower]
	if !ok {
		return ""
	}
	charge, ok := values[metric.BMSPower]
	if !ok {
		charge = values[metric.InvBattCharge] * values[metric.InvBattVoltage]
	}
	switch {
	case pv > 1 && pv >= charge/2:
		return SourceSolar
	case gridPresent:
		return SourceGrid
	default:
		return ""
	}
}

func chargingKey(values map[metric.ID]float64, gridPresent bool) string {
	switch ChargingSource(values, gridPresent) {
	case SourceSolar:
		return "status.ok_charging_solar"
	case SourceGrid:
		return "status.ok_charging_grid"
	}
	return "status.ok_charging"
}

func valueAtLeast(values map[metric.ID]float64, id metric.ID, threshold float64) bool {
	v, ok := values[id]
	return ok && v >= threshold
}

func hasPower(values map[metric.ID]float64) bool {
	if _, ok := values[metric.BMSPower]; ok {
		return true
	}
	if _, ok := values[metric.InvBattCharge]; ok {
		return true
	}
	_, ok := values[metric.InvBattDisch]
	return ok
}
