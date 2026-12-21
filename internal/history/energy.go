package history

import (
	"context"
	"math"
	"time"

	"github.com/nugweb/vitawatt/internal/driver"
	"github.com/nugweb/vitawatt/internal/metric"
	"github.com/nugweb/vitawatt/internal/store"
)

// Sampling interval assumed when the caller sets none. Gaps longer than three
// intervals are never integrated; they are counted instead.
const DefaultInterval = 5 * time.Second

type sampleRow struct {
	At     time.Time
	Source metric.Source
	Values map[metric.ID]float64
}

func normalizeInterval(d time.Duration) time.Duration {
	if d <= 0 {
		return DefaultInterval
	}
	return d
}

// integrator applies the trapezoid rule to one power stream. A jump longer
// than maxGap is not interpolated: it is left out of the total and counted as
// a gap by the caller.
type integrator struct {
	lastTime  time.Time
	lastPower float64
	valid     bool
	available bool
	totalWh   float64
	interval  time.Duration
}

func (in *integrator) seed(at time.Time, power float64) {
	in.lastTime, in.lastPower, in.valid = at, power, true
}

func (in *integrator) add(at time.Time, power float64) {
	in.available = true
	if !in.valid {
		in.seed(at, power)
		return
	}
	dt := at.Sub(in.lastTime)
	if dt > 0 {
		if dt <= 3*in.interval {
			in.totalWh += (in.lastPower + power) / 2 * dt.Hours()
		}
		in.lastTime, in.lastPower = at, power
	}
}

func (in *integrator) pointer() *float64 {
	if !in.available {
		return nil
	}
	v := in.totalWh
	return &v
}

type powerExtractor func(map[metric.ID]float64) (float64, bool)

func pvExtractor(v map[metric.ID]float64) (float64, bool) {
	p, ok := v[metric.PVPower]
	return p, ok
}

func loadExtractor(v map[metric.ID]float64) (float64, bool) {
	p, ok := v[metric.OutputPower]
	return p, ok
}

func bmsBatteryExtractor(v map[metric.ID]float64) (float64, bool) {
	p, ok := v[metric.BMSPower]
	return p, ok
}

func inverterBatteryExtractor(v map[metric.ID]float64) (float64, bool) {
	volt, ok := v[metric.InvBattVoltage]
	if !ok {
		return 0, false
	}
	charge, hasCharge := v[metric.InvBattCharge]
	disch, hasDisch := v[metric.InvBattDisch]
	if !hasCharge && !hasDisch {
		return 0, false
	}
	return (charge - disch) * volt, true
}

// Totals holds the integrated energy streams for an arbitrary time range.
type Totals struct {
	Production       Energy
	Consumption      Energy
	BatteryCharge    Energy
	BatteryDischarge Energy
	GridImport       Energy
}

// EnergyBetween integrates the stored samples in [from, to) using the same
// trapezoid rules as the hourly and daily summaries. It is meant for the
// current, not-yet-rolled-up part of a day.
func EnergyBetween(ctx context.Context, db *store.DB, from, to time.Time, origin driver.Origin, interval time.Duration) (Totals, error) {
	if !to.After(from) {
		return Totals{}, nil
	}
	origin, err := databaseOrigin(ctx, db, origin)
	if err != nil {
		return Totals{}, err
	}
	rows, err := loadSamples(ctx, db, origin, from.UTC().UnixMilli(), to.UTC().UnixMilli())
	if err != nil {
		return Totals{}, err
	}
	prev, err := previousSamples(ctx, db, origin, from.UTC().UnixMilli())
	if err != nil {
		return Totals{}, err
	}
	e := integrateEnergies(rows, prev, interval)
	return Totals{
		Production:       energyOf(e.production),
		Consumption:      energyOf(e.consumption),
		BatteryCharge:    energyOf(e.batteryCharge),
		BatteryDischarge: energyOf(e.batteryDischarge),
		GridImport:       energyOf(e.gridImport),
	}, nil
}

// gridExtractor derives grid import power from the inverter's own readings:
// the house load plus battery charging minus solar production. It only returns
// a value when every input is present; a missing source never becomes zero.
func gridExtractor(v map[metric.ID]float64) (float64, bool) {
	present, ok := v[metric.GridPresent]
	if !ok {
		return 0, false
	}
	load, ok := v[metric.OutputPower]
	if !ok {
		return 0, false
	}
	pv, ok := v[metric.PVPower]
	if !ok {
		return 0, false
	}
	batt, ok := inverterBatteryExtractor(v)
	if !ok {
		return 0, false
	}
	if present == 0 {
		return 0, true
	}
	return math.Max(0, load-pv+batt), true
}

// energyStreams is the result of integrating one bucket's readings.
type energyStreams struct {
	production, consumption         *float64
	batteryCharge, batteryDischarge *float64
	gridImport                      *float64
}

// integrateEnergies builds every energy stream for rows (chronological) using
// the last sample before the bucket (prev) as the left edge of the first
// trapezoid when it is close enough.
func integrateEnergies(rows []sampleRow, prev map[metric.Source]sampleRow, interval time.Duration) energyStreams {
	interval = normalizeInterval(interval)

	useBMS := false
	for _, r := range rows {
		if r.Source != metric.BMS {
			continue
		}
		if _, ok := r.Values[metric.BMSPower]; ok {
			useBMS = true
			break
		}
	}

	inverterSeed := prev[metric.Inverter]
	bmsSeed := prev[metric.BMS]

	prod := &integrator{interval: interval}
	cons := &integrator{interval: interval}
	battCharge := &integrator{interval: interval}
	battDisch := &integrator{interval: interval}
	grid := &integrator{interval: interval}

	if p, ok := pvExtractor(inverterSeed.Values); ok && !inverterSeed.At.IsZero() {
		prod.seed(inverterSeed.At, p)
	}
	if p, ok := loadExtractor(inverterSeed.Values); ok && !inverterSeed.At.IsZero() {
		cons.seed(inverterSeed.At, p)
	}

	var battExtractor powerExtractor
	var battSource metric.Source
	var battSeed sampleRow
	if useBMS {
		battExtractor, battSource, battSeed = bmsBatteryExtractor, metric.BMS, bmsSeed
	} else {
		battExtractor, battSource, battSeed = inverterBatteryExtractor, metric.Inverter, inverterSeed
	}
	if p, ok := battExtractor(battSeed.Values); ok && !battSeed.At.IsZero() {
		battCharge.seed(battSeed.At, math.Max(0, p))
		battDisch.seed(battSeed.At, math.Max(0, -p))
	}
	if p, ok := gridExtractor(inverterSeed.Values); ok && !inverterSeed.At.IsZero() {
		grid.seed(inverterSeed.At, p)
	}

	for _, r := range rows {
		if r.Source == metric.Inverter {
			if p, ok := pvExtractor(r.Values); ok {
				prod.add(r.At, p)
			}
			if p, ok := loadExtractor(r.Values); ok {
				cons.add(r.At, p)
			}
			if p, ok := gridExtractor(r.Values); ok {
				grid.add(r.At, p)
			}
		}
		if r.Source == battSource {
			if p, ok := battExtractor(r.Values); ok {
				battCharge.add(r.At, math.Max(0, p))
				battDisch.add(r.At, math.Max(0, -p))
			}
		}
	}

	out := energyStreams{
		production:  prod.pointer(),
		consumption: cons.pointer(),
		gridImport:  grid.pointer(),
	}
	if battCharge.available || battDisch.available {
		// Both halves of the signed battery stream are available together.
		charge := battCharge.totalWh
		disch := battDisch.totalWh
		out.batteryCharge, out.batteryDischarge = &charge, &disch
	}
	return out
}

// countGaps counts intervals between consecutive samples of one source that
// are longer than three nominal intervals.
func countGaps(rows []sampleRow, prev map[metric.Source]sampleRow, interval time.Duration) int {
	interval = normalizeInterval(interval)
	last := map[metric.Source]time.Time{}
	for s, r := range prev {
		last[s] = r.At
	}
	gaps := 0
	for _, r := range rows {
		if lastAt, ok := last[r.Source]; ok && !lastAt.IsZero() {
			if dt := r.At.Sub(lastAt); dt > 3*interval {
				gaps++
			}
		}
		last[r.Source] = r.At
	}
	return gaps
}

// gridOutageSeconds sums the time the grid was absent between consecutive
// inverter samples inside the bucket. Gaps are not counted as outage time.
func gridOutageSeconds(rows []sampleRow, prev map[metric.Source]sampleRow, interval time.Duration) float64 {
	interval = normalizeInterval(interval)
	var (
		lastAt      time.Time
		lastPresent float64
		valid       bool
		total       float64
	)
	if seed, ok := prev[metric.Inverter]; ok && !seed.At.IsZero() {
		if p, ok := seed.Values[metric.GridPresent]; ok {
			lastAt, lastPresent, valid = seed.At, p, true
		}
	}
	for _, r := range rows {
		if r.Source != metric.Inverter {
			continue
		}
		p, ok := r.Values[metric.GridPresent]
		if !ok {
			continue
		}
		if valid && !lastAt.IsZero() {
			if dt := r.At.Sub(lastAt); dt > 0 && dt <= 3*interval && lastPresent == 0 {
				total += dt.Seconds()
			}
		}
		lastAt, lastPresent, valid = r.At, p, true
	}
	return total
}

func socRange(rows []sampleRow) (min, max *float64) {
	bms := false
	for _, r := range rows {
		if _, ok := r.Values[metric.BMSSOC]; ok {
			bms = true
			break
		}
	}
	id := metric.InvBattSOC
	if bms {
		id = metric.BMSSOC
	}
	for _, r := range rows {
		v, ok := r.Values[id]
		if !ok {
			continue
		}
		if min == nil || v < *min {
			vv := v
			min = &vv
		}
		if max == nil || v > *max {
			vv := v
			max = &vv
		}
	}
	return min, max
}
