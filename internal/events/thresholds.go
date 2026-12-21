package events

import (
	"context"
	"strconv"
	"time"

	"github.com/nugweb/vitawatt/internal/store"
)

// Setting keys for the tunable event thresholds. They are read on every
// evaluation, so a change in the settings table takes effect without a restart.
const (
	SettingSOCLow           = "events.soc_low"
	SettingSOCRecover       = "events.soc_recover"
	SettingCellDeltaMV      = "events.cell_delta_mv"
	SettingStabilizeSeconds = "events.stabilize_seconds"
	SettingInverterTempC    = "events.inverter_temp_c"
	SettingBMSTempC         = "events.bms_temp_c"
	SettingBatteryCriticalV = "events.battery_critical_v"
	SettingBatteryFullSOC   = "events.battery_full_soc"
	SettingDisconnectedSec  = "events.disconnected_seconds"
)

// Thresholds holds the effective event rules. The defaults follow the PRD:
// SOC 20%, cell delta 100 mV, 30 second stability, and the device temperature
// profiles.
type Thresholds struct {
	SOCLow            float64
	SOCRecover        float64
	CellDeltaV        float64
	Stabilize         time.Duration
	InverterTempC     float64
	BMSTempC          float64
	BatteryCriticalV  float64
	BatteryFullSOC    float64
	DisconnectedAfter time.Duration
}

// DefaultThresholds returns the PRD defaults.
func DefaultThresholds() Thresholds {
	return Thresholds{
		SOCLow:            20,
		SOCRecover:        25,
		CellDeltaV:        0.100,
		Stabilize:         30 * time.Second,
		InverterTempC:     65,
		BMSTempC:          55,
		BatteryCriticalV:  23.6,
		BatteryFullSOC:    98,
		DisconnectedAfter: 2 * time.Minute,
	}
}

// LoadThresholds reads the thresholds from the settings table, falling back to
// the default for any missing or malformed value.
func LoadThresholds(ctx context.Context, db *store.DB) Thresholds {
	t := DefaultThresholds()
	if db == nil {
		return t
	}
	num := func(key string, def float64) float64 {
		raw, ok, err := db.GetSetting(ctx, key)
		if err != nil || !ok {
			return def
		}
		v, err := strconv.ParseFloat(raw, 64)
		if err != nil || v <= 0 {
			return def
		}
		return v
	}
	t.SOCLow = num(SettingSOCLow, t.SOCLow)
	t.SOCRecover = num(SettingSOCRecover, t.SOCRecover)
	if t.SOCRecover < t.SOCLow {
		t.SOCRecover = t.SOCLow
	}
	t.CellDeltaV = num(SettingCellDeltaMV, t.CellDeltaV*1000) / 1000
	t.Stabilize = time.Duration(num(SettingStabilizeSeconds, t.Stabilize.Seconds()) * float64(time.Second))
	t.InverterTempC = num(SettingInverterTempC, t.InverterTempC)
	t.BMSTempC = num(SettingBMSTempC, t.BMSTempC)
	t.BatteryCriticalV = num(SettingBatteryCriticalV, t.BatteryCriticalV)
	t.BatteryFullSOC = num(SettingBatteryFullSOC, t.BatteryFullSOC)
	t.DisconnectedAfter = time.Duration(num(SettingDisconnectedSec, t.DisconnectedAfter.Seconds()) * float64(time.Second))
	return t
}
