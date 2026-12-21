// Package driver defines how VitaWatt talks to a device. A driver turns one
// device's own protocol into normalized metrics; the supervisor in this
// package polls drivers, keeps them connected, and publishes what they read.
package driver

import (
	"context"
	"errors"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/nugweb/vitawatt/internal/metric"
)

// Support says how much a driver has been tested on real hardware.
type Support string

const (
	// Verified means the maintainers tested it on the device.
	Verified Support = "verified"
	// Experimental means the protocol is implemented but not yet verified.
	Experimental Support = "experimental"
	// Community means users reported it working.
	Community Support = "community"
)

// Origin says whether data comes from a real device or a simulator.
type Origin string

const (
	OriginReal      Origin = "real"
	OriginSimulator Origin = "simulator"
)

// Info identifies a driver and the device model behind it.
type Info struct {
	Driver  string // registered driver name, for example "ant-ble"
	Kind    metric.Source
	Support Support
	Model   string // device model when the driver can tell, else empty
}

// Capabilities lists the metrics a driver can report. A metric that is not
// listed must never appear in a reading; consumers rely on that to hide what a
// device cannot do instead of showing zeros.
type Capabilities struct {
	Metrics []metric.ID
	// Cells is how many per-cell voltages (bms.cell.N.voltage) the device reports.
	Cells int
}

// Has reports whether id is part of the capabilities.
func (c Capabilities) Has(id metric.ID) bool {
	if n, ok := metric.CellNumber(id); ok {
		return n <= c.Cells
	}
	for _, m := range c.Metrics {
		if m == id {
			return true
		}
	}
	return false
}

// All returns every metric ID the driver can report, including cell voltages.
func (c Capabilities) All() []metric.ID {
	out := append([]metric.ID(nil), c.Metrics...)
	for n := 1; n <= c.Cells; n++ {
		out = append(out, metric.CellVoltage(n))
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

// Driver reads one device. Implementations may keep a connection open between
// polls. Poll must honor ctx and return an error rather than block forever.
type Driver interface {
	Info() Info
	Capabilities() Capabilities
	// Poll reads the device once and returns metric values in base units.
	Poll(ctx context.Context) (map[metric.ID]float64, error)
	Close() error
}

// Config describes one configured device.
type Config struct {
	ID       string // stable identifier, unique per instance
	Name     string // human name shown on the dashboard
	Driver   string // registered driver name
	Params   map[string]string
	Interval time.Duration // zero means the supervisor default
}

// Reading is one poll's worth of data from one device.
type Reading struct {
	Device string
	Source metric.Source
	Origin Origin
	At     time.Time
	Values map[metric.ID]float64
}

// State is the health of a device connection.
type State string

const (
	// StateConnected means the device answered recently.
	StateConnected State = "connected"
	// StateStale means the device has not answered for a while and the last
	// data is getting old.
	StateStale State = "stale"
	// StateDisconnected means the device has not answered for a long time, or
	// has never answered.
	StateDisconnected State = "disconnected"
)

// Status is a device's connection state at a moment.
type Status struct {
	Device      string
	State       State
	Since       time.Time // when the state last changed
	LastSuccess time.Time // zero when the device has never answered
	Err         string    // most recent error, for display and logs
}

// ErrInvalidSettingValue reports a value outside a writable setting's
// declared choices or range.
var ErrInvalidSettingValue = errors.New("driver: invalid setting value")

// SettingKind is the shape of a writable setting's value.
type SettingKind string

const (
	// SettingEnum is a choice among Setting.Options.
	SettingEnum SettingKind = "enum"
	// SettingNumber is a numeric value inside Setting.Min and Setting.Max.
	SettingNumber SettingKind = "number"
)

// SettingOption is one allowed value of an enumerated setting. LabelKey is a
// translation catalog key so the UI can explain the choice in the reader's
// language.
type SettingOption struct {
	Value    string
	LabelKey string
}

// Setting is one inverter setting a driver can write. LabelKey and ImpactKey
// are translation catalog keys carrying a plain-language name and effect.
// Support is recorded per device model; an unlisted model is experimental so a
// newly seen device never silently enables writes.
type Setting struct {
	Key            string
	LabelKey       string
	ImpactKey      string
	Kind           SettingKind
	Options        []SettingOption
	Min            float64
	Max            float64
	Step           float64
	Unit           string
	SupportByModel map[string]Support
}

// SupportFor returns the declared verification state for model.
func (s Setting) SupportFor(model string) Support {
	if sup, ok := s.SupportByModel[model]; ok {
		return sup
	}
	return Experimental
}

// NormalizeValue validates raw and returns its canonical form. Enumerated
// values stay verbatim; numeric values are trimmed and formatted without a
// trailing .0 so read-back comparisons are stable.
func (s Setting) NormalizeValue(raw string) (string, error) {
	v := strings.TrimSpace(raw)
	switch s.Kind {
	case SettingEnum:
		for _, o := range s.Options {
			if v == o.Value {
				return v, nil
			}
		}
		return "", fmt.Errorf("%w: %q is not an allowed choice for %s", ErrInvalidSettingValue, raw, s.Key)
	case SettingNumber:
		n, err := strconv.ParseFloat(v, 64)
		if err != nil || math.IsNaN(n) || math.IsInf(n, 0) {
			return "", fmt.Errorf("%w: %q is not a number for %s", ErrInvalidSettingValue, raw, s.Key)
		}
		if n < s.Min || n > s.Max {
			return "", fmt.Errorf("%w: %s must be between %g and %g", ErrInvalidSettingValue, s.Key, s.Min, s.Max)
		}
		if s.Step > 0 {
			steps := (n - s.Min) / s.Step
			if math.Abs(steps-math.Round(steps)) > 1e-9 {
				return "", fmt.Errorf("%w: %s must use step %g", ErrInvalidSettingValue, s.Key, s.Step)
			}
		}
		if n == math.Trunc(n) && math.Abs(n) < 1e15 {
			return strconv.FormatInt(int64(n), 10), nil
		}
		return strconv.FormatFloat(n, 'f', -1, 64), nil
	default:
		return "", fmt.Errorf("%w: setting %s has no value kind", ErrInvalidSettingValue, s.Key)
	}
}

// Writer is the optional write capability of a driver. Drivers that do not
// implement it can only be read. WritableSettings is the complete whitelist:
// anything not returned there must be rejected without touching the device.
type Writer interface {
	Info() Info
	WritableSettings() []Setting
	ReadSetting(ctx context.Context, key string) (string, error)
	WriteSetting(ctx context.Context, key, value string) error
}
