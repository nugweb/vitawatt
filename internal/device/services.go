package device

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/nugweb/vitawatt/internal/driver/simulator"
	"github.com/nugweb/vitawatt/internal/metric"
)

// BLEDevice is one discovered Bluetooth device.
type BLEDevice struct {
	Name    string
	Address string
	RSSI    int
}

// SerialPort is one selectable serial port.
type SerialPort struct {
	Path string
	Name string
}

// ProbeReport is the read-only compatibility result for one port.
type ProbeReport struct {
	Protocol   string
	Compatible bool
	Summary    string
}

// BLEScanner discovers nearby BMS devices for the wizard.
type BLEScanner interface {
	Scan(ctx context.Context) ([]BLEDevice, error)
}

// SerialLister enumerates serial ports for the wizard.
type SerialLister interface {
	List(ctx context.Context) ([]SerialPort, error)
}

// Prober checks a port read-only and reports what answered.
type Prober interface {
	Probe(ctx context.Context, port, driver string) (ProbeReport, error)
}

// Tester performs one read with the given device configuration.
type Tester interface {
	TestRead(ctx context.Context, cfg Config) (map[metric.ID]float64, error)
}

// Applier applies the current configured device list to a running collector
// so saved, changed, or removed devices take effect without a restart.
type Applier interface {
	Apply(ctx context.Context, devices []Config) error
}

// Services groups the wizard backends.
type Services struct {
	Scanner BLEScanner
	Serial  SerialLister
	Prober  Prober
	Tester  Tester
	Demo    bool
}

// DefaultServices returns the simulator implementations in demo mode and the
// host implementations otherwise. Real BLE and probe implementations are
// registered by tasks 12 and 13.
func DefaultServices(demo bool) *Services {
	if demo {
		return &Services{
			Scanner: SimScanner{},
			Serial:  SimSerialLister{},
			Prober:  SimProber{},
			Tester:  SimTester{},
			Demo:    true,
		}
	}
	return &Services{
		Scanner: EmptyScanner{},
		Serial:  HostSerialLister{},
		Prober:  UnavailableProber{},
		Tester:  SimTester{},
	}
}

// ErrUnsupportedDriver is returned when a read test has no driver implementation.
var ErrUnsupportedDriver = errors.New("device: driver is not available yet")

// ErrNoPort is returned when a serial port cannot be opened.
var ErrNoPort = errors.New("device: cannot open serial port")

// ErrScannerUnavailable is returned when the Bluetooth scanner cannot run,
// for example because BlueZ or system D-Bus access is missing or denied.
var ErrScannerUnavailable = errors.New("device: Bluetooth scanner unavailable")

// EmptyScanner reports no Bluetooth devices found.
type EmptyScanner struct{}

// Scan implements BLEScanner.
func (EmptyScanner) Scan(context.Context) ([]BLEDevice, error) { return nil, nil }

// UnavailableScanner reports that Bluetooth scanning cannot run at all.
type UnavailableScanner struct {
	Err error
}

// Scan implements BLEScanner.
func (s UnavailableScanner) Scan(context.Context) ([]BLEDevice, error) {
	if s.Err != nil {
		return nil, fmt.Errorf("%w: %w", ErrScannerUnavailable, s.Err)
	}
	return nil, ErrScannerUnavailable
}

// SimScanner returns one deterministic simulated BMS.
type SimScanner struct{}

// Scan implements BLEScanner.
func (SimScanner) Scan(context.Context) ([]BLEDevice, error) {
	return []BLEDevice{{Name: "Simulated BMS (ANT)", Address: "sim-bms", RSSI: -48}}, nil
}

// HostSerialLister lists the usual Linux serial device paths.
type HostSerialLister struct{}

// List implements SerialLister.
func (HostSerialLister) List(context.Context) ([]SerialPort, error) {
	var ports []SerialPort
	for _, pattern := range []string{"/dev/ttyUSB*", "/dev/serial/by-id/*"} {
		matches, _ := filepath.Glob(pattern)
		for _, m := range matches {
			ports = append(ports, SerialPort{Path: m, Name: filepath.Base(m)})
		}
	}
	sort.Slice(ports, func(i, j int) bool { return ports[i].Path < ports[j].Path })
	return ports, nil
}

// EmptySerialLister reports no serial ports found.
type EmptySerialLister struct{}

// List implements SerialLister.
func (EmptySerialLister) List(context.Context) ([]SerialPort, error) { return nil, nil }

// SimSerialLister offers one simulated serial port.
type SimSerialLister struct{}

// List implements SerialLister.
func (SimSerialLister) List(context.Context) ([]SerialPort, error) {
	return []SerialPort{{Path: "/dev/ttySIM0", Name: "Simulated inverter (PI30)"}}, nil
}

// UnavailableProber is used until task 13 registers the real prober.
type UnavailableProber struct{}

// Probe implements Prober.
func (UnavailableProber) Probe(context.Context, string, string) (ProbeReport, error) {
	return ProbeReport{}, fmt.Errorf("%w: automatic probing is not available in this build", ErrNoPort)
}

// SimProber returns a compatible PI30 report for simulated ports.
type SimProber struct{}

// Probe implements Prober.
func (SimProber) Probe(_ context.Context, port, driver string) (ProbeReport, error) {
	if !strings.HasPrefix(port, "/dev/ttySIM") {
		return ProbeReport{}, fmt.Errorf("%w: %s", ErrNoPort, port)
	}
	if driver == "" || driver == "pi30" || driver == "simulator" {
		return ProbeReport{Protocol: "pi30", Compatible: true, Summary: "Simulated PI30 inverter answered QPI and QPIGS."}, nil
	}
	return ProbeReport{Protocol: driver, Compatible: false, Summary: "No known protocol answered."}, nil
}

// SimTester reads one simulated sample for the simulator drivers.
type SimTester struct{}

// TestRead implements Tester.
func (SimTester) TestRead(_ context.Context, cfg Config) (map[metric.ID]float64, error) {
	if cfg.Driver != "simulator" && cfg.Driver != "simulator-bms" {
		return nil, fmt.Errorf("%w: %s", ErrUnsupportedDriver, cfg.Driver)
	}
	world := simulator.NewWorld(simulator.Options{Seed: 1, Location: time.UTC, InitialSOC: 0.6})
	sample := world.Sample(time.Now())
	if cfg.Kind == KindBMS || cfg.Driver == "simulator-bms" {
		return sample.BMS, nil
	}
	return sample.Inverter, nil
}
