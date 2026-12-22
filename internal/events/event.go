// Package events monitors normalized readings and device health, records
// condition episodes as a machine-readable code plus parameters, and renders
// them in the reader's language when they are read back.
package events

import "time"

// Level is the severity of an event.
type Level string

const (
	LevelInfo    Level = "info"
	LevelWarning Level = "warning"
	LevelDanger  Level = "danger"
)

// Valid reports whether l is a known level.
func (l Level) Valid() bool {
	return l == LevelInfo || l == LevelWarning || l == LevelDanger
}

// Event codes. Threshold-driven conditions use one code per episode; recovery
// codes close the corresponding condition with its duration.
const (
	CodeGridOutage         = "grid_outage"
	CodeGridRestored       = "grid_restored"
	CodeBatteryLow         = "battery_low"
	CodeBatteryCritical    = "battery_critical"
	CodeBatteryFull        = "battery_full"
	CodeBatteryCharging    = "battery_charging"
	CodeBatteryDischarging = "battery_discharging"
	CodeBatteryIdle        = "battery_idle"
	CodeInverterFault      = "inverter_fault"
	CodeInverterWarning    = "inverter_warning"
	CodeBMSProtection      = "bms_protection"
	CodeCellImbalance      = "cell_imbalance"
	CodeHighTemp           = "high_temp"
	CodeDeviceDisconnected = "device_disconnected"
	CodeDeviceConnected    = "device_connected"
	CodeSettingChanged     = "setting_changed"
	CodeSecurity           = "security"
)

// LevelForCode returns the severity an event code is recorded with.
func LevelForCode(code string) Level {
	switch code {
	case CodeGridRestored, CodeBatteryFull, CodeBatteryCharging, CodeBatteryDischarging, CodeBatteryIdle, CodeDeviceConnected, CodeSettingChanged:
		return LevelInfo
	case CodeBatteryCritical, CodeInverterFault, CodeBMSProtection:
		return LevelDanger
	default:
		return LevelWarning
	}
}

// Event is one row of the event log. An ongoing condition has a zero EndedAt.
type Event struct {
	ID        int64
	Code      string
	Level     Level
	StartedAt time.Time
	EndedAt   time.Time
	Params    map[string]any
	Device    string
}

// Ongoing reports whether the condition is still active.
func (e Event) Ongoing() bool { return e.EndedAt.IsZero() }

// Duration returns the length of the episode, or zero when it is ongoing.
func (e Event) Duration() time.Duration {
	if e.EndedAt.IsZero() || e.EndedAt.Before(e.StartedAt) {
		return 0
	}
	return e.EndedAt.Sub(e.StartedAt)
}
