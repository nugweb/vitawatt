package pi30

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/nugweb/vitawatt/internal/driver"
	"github.com/nugweb/vitawatt/internal/metric"
	"github.com/nugweb/vitawatt/internal/pi30frame"
)

const (
	defaultBaud        = 2400
	defaultCommandWait = 750 * time.Millisecond
)

var capabilities = driver.Capabilities{Metrics: []metric.ID{
	metric.GridVoltage,
	metric.GridFrequency,
	metric.GridPresent,
	metric.OutputVoltage,
	metric.OutputFrequency,
	metric.OutputApparent,
	metric.OutputPower,
	metric.OutputLoad,
	metric.PVVoltage,
	metric.PVCurrent,
	metric.PVPower,
	metric.InvBattVoltage,
	metric.InvBattCharge,
	metric.InvBattDisch,
	metric.InvBattSOC,
	metric.InvTemperature,
	metric.InvMode,
	metric.InvWarnings,
	metric.InvFaultCode,
}}

// Driver reads a PI30 inverter over a serial port and offers the settings
// writer in write.go for the two v1 whitelisted settings.
type Driver struct {
	port     Port
	wait     time.Duration
	settings *QPIRI
}

// NewDriver wraps an already open port.
func NewDriver(port Port) *Driver {
	return &Driver{port: port, wait: defaultCommandWait}
}

// Open opens the configured serial port. Params["port"] is required and
// Params["baud"] optionally overrides 2400.
func Open(_ context.Context, cfg driver.Config) (driver.Driver, error) {
	portPath := strings.TrimSpace(cfg.Params["port"])
	if portPath == "" {
		return nil, errors.New("pi30: serial port is not configured")
	}
	baud := defaultBaud
	if raw := strings.TrimSpace(cfg.Params["baud"]); raw != "" {
		b, err := parseBaud(raw)
		if err != nil {
			return nil, err
		}
		baud = b
	}
	p, err := OpenSerial(portPath, baud, defaultCommandWait)
	if err != nil {
		return nil, fmt.Errorf("pi30: %w", err)
	}
	return NewDriver(p), nil
}

// Register adds the pi30 driver to reg with experimental support status.
func Register(reg *driver.Registry) {
	reg.Register("pi30", driver.OriginReal, func(ctx context.Context, cfg driver.Config) (driver.Driver, error) {
		return Open(ctx, cfg)
	})
}

// Info identifies the driver.
func (d *Driver) Info() driver.Info {
	return driver.Info{Driver: "pi30", Kind: metric.Inverter, Support: driver.Experimental, Model: "PI30 inverter"}
}

// Capabilities declares the metrics Poll may report.
func (d *Driver) Capabilities() driver.Capabilities {
	return driver.Capabilities{Metrics: append([]metric.ID(nil), capabilities.Metrics...)}
}

// Poll sends the status queries and combines their metrics.
func (d *Driver) Poll(ctx context.Context) (map[metric.ID]float64, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	// Clear stale bytes from a previous timeout or reconnect.
	if err := d.port.ResetInputBuffer(); err != nil {
		return nil, fmt.Errorf("pi30: clear input buffer: %w", err)
	}

	pigsPayload, err := d.query(ctx, "QPIGS")
	if err != nil {
		return nil, err
	}
	pigs, err := ParseQPIGS(pigsPayload)
	if err != nil {
		return nil, fmt.Errorf("pi30: QPIGS: %w", err)
	}
	modePayload, err := d.query(ctx, "QMOD")
	if err != nil {
		return nil, err
	}
	mode, err := ParseQMOD(modePayload)
	if err != nil {
		return nil, fmt.Errorf("pi30: QMOD: %w", err)
	}
	wsPayload, err := d.query(ctx, "QPIWS")
	if err != nil {
		return nil, err
	}
	warnings, err := ParseQPIWS(wsPayload)
	if err != nil {
		return nil, fmt.Errorf("pi30: QPIWS: %w", err)
	}

	// QPIRI is static; read and cache it once without making a settings query
	// failure break live telemetry.
	if d.settings == nil {
		if payload, serr := d.query(ctx, "QPIRI"); serr == nil {
			if settings, perr := ParseQPIRI(payload); perr == nil {
				d.settings = &settings
			}
		}
	}

	gridPresent := 0.0
	if warnings&metric.WarnGridLost == 0 && pigs.GridVoltage > 20 {
		gridPresent = 1
	}
	faultCode := 0.0
	if warnings&metric.WarnFault != 0 {
		faultCode = 1
	}
	return map[metric.ID]float64{
		metric.GridVoltage:     pigs.GridVoltage,
		metric.GridFrequency:   pigs.GridFrequency,
		metric.GridPresent:     gridPresent,
		metric.OutputVoltage:   pigs.OutputVoltage,
		metric.OutputFrequency: pigs.OutputFrequency,
		metric.OutputApparent:  pigs.OutputApparent,
		metric.OutputPower:     pigs.OutputPower,
		metric.OutputLoad:      pigs.OutputLoad,
		metric.PVVoltage:       pigs.PVVoltage,
		metric.PVCurrent:       pigs.PVCurrent,
		metric.PVPower:         pigs.PVPower,
		metric.InvBattVoltage:  pigs.BatteryVoltage,
		metric.InvBattCharge:   pigs.BatteryChargeCurrent,
		metric.InvBattDisch:    pigs.BatteryDischargeCurrent,
		metric.InvBattSOC:      pigs.BatterySOC,
		metric.InvTemperature:  pigs.InverterTemperature,
		metric.InvMode:         mode,
		metric.InvWarnings:     float64(warnings),
		metric.InvFaultCode:    faultCode,
	}, nil
}

// Settings returns the cached QPIRI settings when a successful poll has read
// them. The returned copy is owned by the caller.
func (d *Driver) Settings() *QPIRI {
	if d.settings == nil {
		return nil
	}
	c := *d.settings
	c.Raw = append([]string(nil), d.settings.Raw...)
	return &c
}

// Close releases the serial port.
func (d *Driver) Close() error {
	if d.port == nil {
		return nil
	}
	return d.port.Close()
}

func (d *Driver) query(ctx context.Context, cmd string) (string, error) {
	frame, err := EncodeCommand(cmd)
	if err != nil {
		return "", err
	}
	return d.exchange(ctx, cmd, frame)
}

func (d *Driver) exchange(ctx context.Context, cmd string, frame []byte) (string, error) {
	if err := d.port.ResetInputBuffer(); err != nil {
		return "", fmt.Errorf("pi30: clear input buffer before %s: %w", cmd, err)
	}
	if err := writeAll(d.port, frame); err != nil {
		return "", fmt.Errorf("pi30: write %s: %w", cmd, err)
	}
	wire, err := readFrame(ctx, d.port, d.wait)
	if err != nil {
		return "", fmt.Errorf("pi30: read %s: %w", cmd, err)
	}
	payload, err := pi30frame.DecodeResponse(wire)
	if err != nil {
		return "", fmt.Errorf("pi30: decode %s: %w", cmd, err)
	}
	if strings.TrimSpace(payload) == "NAK" {
		return "", fmt.Errorf("pi30: %s: %w", cmd, ErrNAK)
	}
	return payload, nil
}

func writeAll(w interface{ Write([]byte) (int, error) }, data []byte) error {
	for len(data) > 0 {
		n, err := w.Write(data)
		if err != nil {
			return err
		}
		if n == 0 {
			return errors.New("zero-byte serial write")
		}
		data = data[n:]
	}
	return nil
}

func readFrame(ctx context.Context, p interface{ Read([]byte) (int, error) }, timeout time.Duration) ([]byte, error) {
	deadline := time.Now().Add(timeout)
	buf := make([]byte, 0, 128)
	one := make([]byte, 1)
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if time.Now().After(deadline) {
			return nil, errors.New("timeout waiting for PI30 response")
		}
		n, err := p.Read(one)
		if err != nil {
			return nil, err
		}
		if n == 0 {
			continue
		}
		buf = append(buf, one[0])
		if one[0] == '\r' {
			return buf, nil
		}
		if len(buf) > pi30frame.MaxFrameLen {
			return nil, pi30frame.ErrTooLong
		}
	}
}

func parseBaud(raw string) (int, error) {
	var b int
	if _, err := fmt.Sscanf(raw, "%d", &b); err != nil || b <= 0 {
		return 0, fmt.Errorf("pi30: invalid baud %q", raw)
	}
	return b, nil
}
