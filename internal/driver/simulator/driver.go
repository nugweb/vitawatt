package simulator

import (
	"context"
	"errors"

	"github.com/nugweb/vitawatt/internal/driver"
	"github.com/nugweb/vitawatt/internal/metric"
)

// ErrDisconnected is returned by a simulated driver while the disconnected
// scenario is active.
var ErrDisconnected = errors.New("simulator: device disconnected")

var inverterMetrics = []metric.ID{
	metric.GridVoltage,
	metric.GridFrequency,
	metric.GridPresent,
	metric.OutputVoltage,
	metric.OutputFrequency,
	metric.OutputPower,
	metric.OutputApparent,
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
}

var bmsMetrics = []metric.ID{
	metric.BMSVoltage,
	metric.BMSCurrent,
	metric.BMSPower,
	metric.BMSSOC,
	metric.BMSSOH,
	metric.BMSRemainingAh,
	metric.BMSCapacityAh,
	metric.BMSCycles,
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

type simDriver struct {
	world  *World
	name   string
	source metric.Source
}

func (d *simDriver) Info() driver.Info {
	model := "Simulated inverter"
	if d.source == metric.BMS {
		model = "Simulated 8S LiFePO4 BMS"
	}
	return driver.Info{
		Driver:  d.name,
		Kind:    d.source,
		Support: driver.Verified,
		Model:   model,
	}
}

func (d *simDriver) Capabilities() driver.Capabilities {
	if d.source == metric.BMS {
		return driver.Capabilities{Metrics: append([]metric.ID(nil), bmsMetrics...), Cells: d.world.opt.CellCount}
	}
	return driver.Capabilities{Metrics: append([]metric.ID(nil), inverterMetrics...)}
}

func (d *simDriver) Poll(ctx context.Context) (map[metric.ID]float64, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if d.world.Disconnected() {
		return nil, ErrDisconnected
	}
	s := d.world.Sample(d.world.opt.Clock.Now())
	if d.source == metric.BMS {
		return s.BMS, nil
	}
	return s.Inverter, nil
}

func (d *simDriver) Close() error { return nil }

// Driver returns a simulated driver for one device kind, sharing the world.
func (w *World) Driver(source metric.Source) driver.Driver {
	name := "simulator"
	if source == metric.BMS {
		name = "simulator-bms"
	}
	return &simDriver{world: w, name: name, source: source}
}

// Register adds the simulator inverter ("simulator") and BMS ("simulator-bms")
// factories to a registry. The simulator inverter also accepts
// Params["kind"]="bms" to open a BMS driver under the plain name.
func Register(reg *driver.Registry, w *World) {
	reg.Register("simulator", driver.OriginSimulator, func(_ context.Context, cfg driver.Config) (driver.Driver, error) {
		source := metric.Inverter
		if cfg.Params["kind"] == "bms" {
			source = metric.BMS
		}
		return &simDriver{world: w, name: "simulator", source: source}, nil
	})
	reg.Register("simulator-bms", driver.OriginSimulator, func(context.Context, driver.Config) (driver.Driver, error) {
		return &simDriver{world: w, name: "simulator-bms", source: metric.BMS}, nil
	})
}
