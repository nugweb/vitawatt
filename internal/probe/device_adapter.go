package probe

import (
	"context"
	"fmt"
	"time"

	"github.com/nugweb/vitawatt/internal/device"
	"github.com/nugweb/vitawatt/internal/driver"
	"github.com/nugweb/vitawatt/internal/driver/pi30"
	"github.com/nugweb/vitawatt/internal/metric"
)

// DeviceProber adapts the read-only serial probe to the wizard interface.
type DeviceProber struct {
	Timeout time.Duration
}

// Probe implements device.Prober.
func (p DeviceProber) Probe(ctx context.Context, port, _ string) (device.ProbeReport, error) {
	rep, err := Probe(ctx, Options{Port: port, Timeout: p.Timeout})
	if err != nil {
		return device.ProbeReport{}, fmt.Errorf("%w: %w", device.ErrNoPort, err)
	}
	return device.ProbeReport{
		Protocol:   rep.Protocol,
		Compatible: rep.Compatible,
		Summary:    rep.Summary,
	}, nil
}

// DeviceTester performs one read for the settings/wizard test button.
type DeviceTester struct{}

// TestRead implements device.Tester.
func (DeviceTester) TestRead(ctx context.Context, cfg device.Config) (map[metric.ID]float64, error) {
	if cfg.Driver != "pi30" {
		return nil, fmt.Errorf("%w: %s", device.ErrUnsupportedDriver, cfg.Driver)
	}
	drv, err := pi30.Open(ctx, driver.Config{ID: cfg.ID, Name: cfg.Name, Driver: cfg.Driver, Params: cfg.Params})
	if err != nil {
		return nil, fmt.Errorf("%w: %w", device.ErrNoPort, err)
	}
	defer func() { _ = drv.Close() }()
	return drv.Poll(ctx)
}
