package antble

import (
	"context"
	"fmt"
	"time"

	"github.com/nugweb/vitawatt/internal/device"
)

// DeviceScanner adapts the BLE scanner to the wizard's device.BLEScanner
// contract.
type DeviceScanner struct {
	Backend Backend
	Timeout time.Duration
}

// NewDeviceScanner returns a wizard scanner backed by backend.
func NewDeviceScanner(backend Backend) *DeviceScanner {
	return &DeviceScanner{Backend: backend}
}

// Scan implements device.BLEScanner.
func (s *DeviceScanner) Scan(ctx context.Context) ([]device.BLEDevice, error) {
	timeout := s.Timeout
	if timeout <= 0 {
		timeout = 4 * time.Second
	}
	devs, err := s.Backend.Scan(ctx, timeout)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", device.ErrScannerUnavailable, err)
	}
	out := make([]device.BLEDevice, 0, len(devs))
	for _, d := range devs {
		out = append(out, device.BLEDevice{Name: d.Name, Address: d.Address, RSSI: d.RSSI})
	}
	return out, nil
}
