package antble

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/nugweb/vitawatt/internal/driver"
	"github.com/nugweb/vitawatt/internal/metric"
)

// Transport is one connected BLE link to a device. Write sends a GATT write
// and Notifications delivers GATT notification chunks.
type Transport interface {
	Write(ctx context.Context, data []byte) error
	Notifications() <-chan []byte
	Close() error
}

// Backend opens connections and scans for devices. BlueZ implements it for
// real hardware; tests inject a fake backend.
type Backend interface {
	Connect(ctx context.Context, address string) (Transport, error)
	Scan(ctx context.Context, timeout time.Duration) ([]Device, error)
}

// Device is one discovered BLE device.
type Device struct {
	Name    string
	Address string
	RSSI    int
}

// Errors callers can recognize.
var (
	ErrNoAddress      = errors.New("ant-ble: device has no Bluetooth address")
	ErrInUse          = errors.New("ant-ble: device is already connected to another client; disconnect the desktop or phone BMS app and try again")
	ErrDeviceNotFound = errors.New("ant-ble: Bluetooth device not found")
	ErrNotANT         = errors.New("ant-ble: device has no ANT BMS service (0xFFE0/0xFFE1)")
	ErrTimeout        = errors.New("ant-ble: device did not answer")
)

// Supported metric IDs reported by the ANT BMS driver.
var supportedMetrics = []metric.ID{
	metric.BMSVoltage,
	metric.BMSCurrent,
	metric.BMSPower,
	metric.BMSSOC,
	metric.BMSSOH,
	metric.BMSRemainingAh,
	metric.BMSCapacityAh,
	metric.BMSCellMax,
	metric.BMSCellMin,
	metric.BMSCellDelta,
	metric.BMSTempMOSFET,
	metric.BMSTempBalancer,
	metric.BMSTempPack1,
	metric.BMSTempPack2,
	metric.BMSChargeMOSFET,
	metric.BMSDischMOSFET,
	metric.BMSBalancing,
	metric.BMSAlarms,
}

const maxCells = 32

// BMSDriver implements driver.Driver for an ANT BMS.
type BMSDriver struct {
	backend       Backend
	address       string
	timeout       time.Duration
	mu            sync.Mutex
	transport     Transport
	parser        Parser
	model         string
	cellCount     int
	handshakeDone bool
}

// NewDriver opens a connection to address through backend.
func NewDriver(ctx context.Context, backend Backend, address string, timeout time.Duration) (*BMSDriver, error) {
	if address == "" {
		return nil, ErrNoAddress
	}
	if timeout <= 0 {
		timeout = 4 * time.Second
	}
	tr, err := backend.Connect(ctx, address)
	if err != nil {
		return nil, err
	}
	return &BMSDriver{backend: backend, address: address, timeout: timeout, transport: tr}, nil
}

// Register adds the ant-ble driver factory to reg.
func Register(reg *driver.Registry, backend Backend) {
	reg.Register("ant-ble", driver.OriginReal, func(ctx context.Context, cfg driver.Config) (driver.Driver, error) {
		timeout := 4 * time.Second
		if cfg.Params["timeout_seconds"] != "" {
			if n, err := time.ParseDuration(cfg.Params["timeout_seconds"] + "s"); err == nil && n > 0 {
				timeout = n
			}
		}
		return NewDriver(ctx, backend, cfg.Params["address"], timeout)
	})
}

// Info implements driver.Driver.
func (d *BMSDriver) Info() driver.Info {
	d.mu.Lock()
	model := d.model
	d.mu.Unlock()
	if model == "" {
		model = "ANT BMS"
	}
	return driver.Info{Driver: "ant-ble", Kind: metric.BMS, Support: driver.Experimental, Model: model}
}

// Capabilities implements driver.Driver.
func (d *BMSDriver) Capabilities() driver.Capabilities {
	d.mu.Lock()
	cells := d.cellCount
	d.mu.Unlock()
	if cells <= 0 || cells > maxCells {
		cells = maxCells
	}
	return driver.Capabilities{Metrics: append([]metric.ID(nil), supportedMetrics...), Cells: cells}
}

// Poll sends the whitelisted status request and waits for one status frame.
func (d *BMSDriver) Poll(ctx context.Context) (map[metric.ID]float64, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.transport == nil {
		tr, err := d.backend.Connect(ctx, d.address)
		if err != nil {
			return nil, err
		}
		d.transport = tr
		d.handshakeDone = false
	}
	// The upstream ANT client asks for device info right after subscribing,
	// then requests status frames. Both are whitelisted read-only frames.
	if !d.handshakeDone {
		if err := d.transport.Write(ctx, DeviceInfoRequest); err != nil {
			_ = d.closeLocked()
			return nil, fmt.Errorf("ant-ble: write device info request: %w", err)
		}
		d.handshakeDone = true
	}
	if err := d.transport.Write(ctx, StatusRequest); err != nil {
		_ = d.closeLocked()
		return nil, fmt.Errorf("ant-ble: write status request: %w", err)
	}
	timer := time.NewTimer(d.timeout)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-timer.C:
			_ = d.closeLocked()
			return nil, fmt.Errorf("%w: no status frame within %s", ErrTimeout, d.timeout)
		case chunk, ok := <-d.transport.Notifications():
			if !ok {
				_ = d.closeLocked()
				return nil, errors.New("ant-ble: connection closed while waiting for data")
			}
			for _, f := range d.parser.Feed(chunk) {
				switch f.Function {
				case funcStatus:
					st, err := DecodeStatus(f.Raw)
					if err != nil {
						_ = d.closeLocked()
						return nil, err
					}
					d.cellCount = len(st.Cells)
					return Metrics(st), nil
				case funcDeviceInfo:
					if info, err := DecodeDeviceInfo(f.Raw); err == nil && info.Model != "" {
						d.model = info.Model
					}
				}
			}
		}
	}
}

// Close disconnects the BLE transport.
func (d *BMSDriver) Close() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.closeLocked()
}

func (d *BMSDriver) closeLocked() error {
	if d.transport == nil {
		return nil
	}
	err := d.transport.Close()
	d.transport = nil
	d.parser = Parser{}
	d.handshakeDone = false
	return err
}

// Scanner implements device's BLE scanner contract for the setup wizard.
type Scanner struct {
	Backend Backend
	Timeout time.Duration
}

// Scan discovers nearby BLE devices.
func (s *Scanner) Scan(ctx context.Context) ([]Device, error) {
	timeout := s.Timeout
	if timeout <= 0 {
		timeout = 4 * time.Second
	}
	devs, err := s.Backend.Scan(ctx, timeout)
	if err != nil {
		return nil, err
	}
	return devs, nil
}
