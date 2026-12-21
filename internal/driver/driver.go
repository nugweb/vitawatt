// Package driver defines how VitaWatt talks to a device. A driver turns one
// device's own protocol into normalized metrics; the supervisor in this
// package polls drivers, keeps them connected, and publishes what they read.
package driver

import (
	"context"
	"sort"
	"time"

	"github.com/OWNER/vitawatt/internal/metric"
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
