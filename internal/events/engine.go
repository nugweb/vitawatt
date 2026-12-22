package events

import (
	"context"
	"log/slog"
	"math"
	"sort"
	"sync"
	"time"

	"github.com/nugweb/vitawatt/internal/bus"
	"github.com/nugweb/vitawatt/internal/clock"
	"github.com/nugweb/vitawatt/internal/driver"
	"github.com/nugweb/vitawatt/internal/metric"
	"github.com/nugweb/vitawatt/internal/status"
	"github.com/nugweb/vitawatt/internal/store"
)

// Options configures an Engine.
type Options struct {
	Clock clock.Clock
	Log   *slog.Logger
}

type deviceTrack struct {
	first time.Time
	last  time.Time
}

type condState struct {
	latched      bool
	pendingSince time.Time
	params       map[string]any

	openID       int64
	openedAt     time.Time
	code         string
	recovery     string
	device       string
	closingSince time.Time
}

type condSpec struct {
	key      string
	code     string
	recovery string
	device   string
	eval     func(open bool, th Thresholds) (present, active bool, params map[string]any)
}

// Engine watches readings and device statuses, keeps a latched state per
// condition so short fluctuations do not create duplicate events, and stores
// every stable episode as events rows. Opened and closed events are published
// on Events so other features (Telegram) can notify about them.
type Engine struct {
	db  *store.DB
	clk clock.Clock
	log *slog.Logger
	bus *bus.Bus[Event]

	mu       sync.Mutex
	inverter map[metric.ID]float64
	bms      map[metric.ID]float64
	devices  map[string]*deviceTrack
	conds    map[string]*condState

	battMode  string
	battNext  string
	battSince time.Time
}

// NewEngine returns an engine backed by db.
func NewEngine(db *store.DB, opt Options) *Engine {
	clk := opt.Clock
	if clk == nil {
		clk = clock.Real{}
	}
	log := opt.Log
	if log == nil {
		log = slog.Default()
	}
	return &Engine{
		db:       db,
		clk:      clk,
		log:      log,
		bus:      bus.New[Event](),
		inverter: map[metric.ID]float64{},
		bms:      map[metric.ID]float64{},
		devices:  map[string]*deviceTrack{},
		conds:    map[string]*condState{},
	}
}

// Events publishes each event when it opens and again when it closes.
func (e *Engine) Events() *bus.Bus[Event] { return e.bus }

func (e *Engine) now() time.Time { return e.clk.Now() }

// ObserveReading merges a reading and evaluates the conditions at the clock's
// current time.
func (e *Engine) ObserveReading(ctx context.Context, r driver.Reading) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	now := e.now()
	target := e.inverter
	if r.Source == metric.BMS {
		target = e.bms
	}
	for id, v := range r.Values {
		if math.IsNaN(v) || math.IsInf(v, 0) {
			continue
		}
		target[id] = v
	}
	if r.Device != "" {
		tr := e.devices[r.Device]
		if tr == nil {
			tr = &deviceTrack{first: now}
			e.devices[r.Device] = tr
		}
		tr.last = now
	}
	e.observeBatteryModeLocked(ctx, r, now)
	return e.evaluateLocked(ctx, now)
}

// ObserveStatus records a device status event and evaluates conditions.
func (e *Engine) ObserveStatus(ctx context.Context, st driver.Status) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	now := e.now()
	if st.Device != "" {
		tr := e.devices[st.Device]
		if tr == nil {
			tr = &deviceTrack{}
			e.devices[st.Device] = tr
		}
		if tr.first.IsZero() {
			if !st.Since.IsZero() {
				tr.first = st.Since
			} else {
				tr.first = now
			}
		}
		if st.LastSuccess.After(tr.last) {
			tr.last = st.LastSuccess
		}
	}
	return e.evaluateLocked(ctx, now)
}

// Evaluate recomputes every condition at now. It is called by Run on a timer
// so time-based conditions such as a disconnected device fire without a new
// reading.
func (e *Engine) Evaluate(ctx context.Context, now time.Time) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.evaluateLocked(ctx, now)
}

// Record writes a direct event (setting change, security notice) and publishes
// it.
func (e *Engine) Record(ctx context.Context, in RecordInput) (Event, error) {
	if in.At.IsZero() {
		in.At = e.now()
	}
	ev, err := Record(ctx, e.db, in)
	if err != nil {
		return Event{}, err
	}
	e.bus.Publish(ev)
	return ev, nil
}

func (e *Engine) evaluateLocked(ctx context.Context, now time.Time) error {
	th := LoadThresholds(ctx, e.db)
	specs := e.specs(now, th)
	for _, spec := range specs {
		st := e.conds[spec.key]
		if st == nil {
			st = &condState{}
			e.conds[spec.key] = st
		}
		open := st.latched || st.openID != 0
		present, active, params := spec.eval(open, th)
		if !present {
			continue
		}
		if st.openID == 0 {
			if !st.latched {
				if !active {
					continue
				}
				st.latched = true
				st.pendingSince = now
				st.params = params
				st.code = spec.code
				st.recovery = spec.recovery
				st.device = spec.device
				continue
			}
			if !active {
				*st = condState{}
				continue
			}
			if now.Sub(st.pendingSince) < th.Stabilize {
				continue
			}
			ev, err := insertOpen(ctx, e.db, spec.code, LevelForCode(spec.code), st.pendingSince, st.params, spec.device)
			if err != nil {
				e.log.Error("open event", "code", spec.code, "err", err)
				return err
			}
			st.openID = ev.ID
			st.openedAt = st.pendingSince
			st.code = spec.code
			st.recovery = spec.recovery
			st.device = spec.device
			e.bus.Publish(ev)
			continue
		}
		// The condition has an open event.
		if st.closingSince.IsZero() {
			if !active {
				st.closingSince = now
			}
			continue
		}
		if active {
			st.closingSince = time.Time{}
			continue
		}
		if now.Sub(st.closingSince) < th.Stabilize {
			continue
		}
		closed, err := closeOpen(ctx, e.db, st.openID, st.closingSince)
		if err != nil {
			e.log.Error("close event", "code", st.code, "err", err)
			return err
		}
		e.bus.Publish(closed)
		if st.recovery != "" {
			offline := st.closingSince.Sub(st.openedAt)
			if ms, ok := st.params["since_ms"].(int64); ok {
				// A silent device went quiet at its last data, before the limit was reached.
				if d := st.closingSince.Sub(time.UnixMilli(ms)); d > offline {
					offline = d
				}
			}
			recParams := map[string]any{"duration_seconds": offline.Seconds()}
			if st.device != "" {
				recParams["device"] = st.device
			}
			rec, err := Record(ctx, e.db, RecordInput{
				Code:   st.recovery,
				At:     st.closingSince,
				Params: recParams,
				Device: st.device,
			})
			if err != nil {
				e.log.Error("record recovery event", "code", st.recovery, "err", err)
				return err
			}
			e.bus.Publish(rec)
		}
		*st = condState{}
	}
	return nil
}

// batteryModeOf classifies one reading as charging, discharging or idle. The
// BMS power decides when a BMS reports it; otherwise the inverter's battery
// currents do. ok is false when the reading says nothing about the battery.
func (e *Engine) batteryModeOf(r driver.Reading) (mode string, ok bool) {
	if r.Source == metric.BMS {
		power, has := r.Values[metric.BMSPower]
		if !has || math.IsNaN(power) || math.IsInf(power, 0) {
			return "", false
		}
		switch {
		case power > metric.BatteryIdleWatts:
			return CodeBatteryCharging, true
		case power < -metric.BatteryIdleWatts:
			return CodeBatteryDischarging, true
		}
		return CodeBatteryIdle, true
	}
	if _, hasBMS := e.bms[metric.BMSPower]; hasBMS {
		return "", false
	}
	charge, hasCharge := r.Values[metric.InvBattCharge]
	disch, hasDisch := r.Values[metric.InvBattDisch]
	if !hasCharge && !hasDisch {
		return "", false
	}
	switch {
	case hasCharge && charge > 0.05:
		return CodeBatteryCharging, true
	case hasDisch && disch > 0.05:
		return CodeBatteryDischarging, true
	}
	return CodeBatteryIdle, true
}

// observeBatteryModeLocked records one event each time the battery settles
// into a different mode. A new mode must hold for the stabilize period first,
// so the sensor flicker around zero does not produce messages. The first mode
// seen after start only sets the baseline and is not announced.
func (e *Engine) observeBatteryModeLocked(ctx context.Context, r driver.Reading, now time.Time) {
	mode, ok := e.batteryModeOf(r)
	if !ok {
		return
	}
	if e.battMode == "" {
		e.battMode = mode
		return
	}
	if mode == e.battMode {
		e.battNext = ""
		return
	}
	if mode != e.battNext {
		e.battNext, e.battSince = mode, now
		return
	}
	if now.Sub(e.battSince) < LoadThresholds(ctx, e.db).Stabilize {
		return
	}
	params := map[string]any{}
	if soc, ok := e.soc(); ok {
		params["soc"] = soc
	}
	if mode == CodeBatteryCharging {
		if src := e.chargingSource(); src != "" {
			params["source"] = src
		}
	}
	if _, err := e.Record(ctx, RecordInput{Code: mode, At: e.battSince, Params: params}); err != nil {
		e.log.Error("record battery mode", "code", mode, "err", err)
	}
	e.battMode, e.battNext = mode, ""
}

// chargingSource asks the status rules where the charge comes from, using the
// latest inverter and BMS readings together.
func (e *Engine) chargingSource() string {
	values := make(map[metric.ID]float64, len(e.inverter)+len(e.bms))
	for id, v := range e.inverter {
		values[id] = v
	}
	for id, v := range e.bms {
		values[id] = v
	}
	gp, ok := e.inverter[metric.GridPresent]
	return status.ChargingSource(values, ok && gp != 0)
}

func (e *Engine) soc() (float64, bool) {
	if v, ok := e.bms[metric.BMSSOC]; ok {
		return v, true
	}
	v, ok := e.inverter[metric.InvBattSOC]
	return v, ok
}

func (e *Engine) specs(now time.Time, th Thresholds) []condSpec {
	var specs []condSpec

	// Grid present/out.
	specs = append(specs, condSpec{
		key:      CodeGridOutage,
		code:     CodeGridOutage,
		recovery: CodeGridRestored,
		eval: func(bool, Thresholds) (bool, bool, map[string]any) {
			gp, gpOK := e.inverter[metric.GridPresent]
			warn, warnOK := e.inverter[metric.InvWarnings]
			if !gpOK && !warnOK {
				return false, false, nil
			}
			out := (gpOK && math.Round(gp) == 0) || (warnOK && int(math.Round(warn))&metric.WarnGridLost != 0)
			return true, out, nil
		},
	})

	// Battery low with separate falling and rising thresholds.
	specs = append(specs, condSpec{
		key:  CodeBatteryLow,
		code: CodeBatteryLow,
		eval: func(open bool, th Thresholds) (bool, bool, map[string]any) {
			soc, ok := e.soc()
			if !ok {
				return false, false, nil
			}
			threshold := th.SOCLow
			if open {
				threshold = th.SOCRecover
			}
			return true, soc < threshold, map[string]any{"soc": soc}
		},
	})

	// Battery close to the inverter's cutoff voltage.
	specs = append(specs, condSpec{
		key:  CodeBatteryCritical,
		code: CodeBatteryCritical,
		eval: func(open bool, th Thresholds) (bool, bool, map[string]any) {
			v, ok := e.inverter[metric.InvBattVoltage]
			if !ok || v <= 0 {
				v, ok = e.bms[metric.BMSVoltage]
			}
			if !ok || v <= 0 {
				return false, false, nil
			}
			threshold := th.BatteryCriticalV
			if open {
				threshold += 0.3
			}
			return true, v < threshold, map[string]any{"voltage": v}
		},
	})

	// Battery full.
	specs = append(specs, condSpec{
		key:  CodeBatteryFull,
		code: CodeBatteryFull,
		eval: func(open bool, th Thresholds) (bool, bool, map[string]any) {
			soc, ok := e.soc()
			if !ok {
				return false, false, nil
			}
			threshold := th.BatteryFullSOC
			if open {
				threshold -= 2
			}
			return true, soc >= threshold, map[string]any{"soc": soc}
		},
	})

	// Inverter fault.
	specs = append(specs, condSpec{
		key:  CodeInverterFault,
		code: CodeInverterFault,
		eval: func(bool, Thresholds) (bool, bool, map[string]any) {
			mode, modeOK := e.inverter[metric.InvMode]
			warn, warnOK := e.inverter[metric.InvWarnings]
			fc, fcOK := e.inverter[metric.InvFaultCode]
			if !modeOK && !warnOK && !fcOK {
				return false, false, nil
			}
			faultCode := 0
			if fcOK {
				faultCode = int(math.Round(fc))
			}
			active := (modeOK && int(math.Round(mode)) == metric.ModeFault) ||
				faultCode != 0 ||
				(warnOK && int(math.Round(warn))&metric.WarnFault != 0)
			return true, active, map[string]any{"fault_code": faultCode}
		},
	})

	// Other inverter warnings, excluding the conditions with their own events.
	specs = append(specs, condSpec{
		key:  CodeInverterWarning,
		code: CodeInverterWarning,
		eval: func(bool, Thresholds) (bool, bool, map[string]any) {
			warn, ok := e.inverter[metric.InvWarnings]
			if !ok {
				return false, false, nil
			}
			const bits = metric.WarnBatteryHigh | metric.WarnOverload | metric.WarnFanFault | metric.WarnPVHigh
			active := int(math.Round(warn))&bits != 0
			return true, active, map[string]any{"bits": int(math.Round(warn)) & bits}
		},
	})

	// BMS protection alarms (short circuit, current limits, under temperature).
	specs = append(specs, condSpec{
		key:  CodeBMSProtection,
		code: CodeBMSProtection,
		eval: func(bool, Thresholds) (bool, bool, map[string]any) {
			alarms, ok := e.bms[metric.BMSAlarms]
			if !ok {
				return false, false, nil
			}
			const bits = metric.AlarmShortCircuit | metric.AlarmChargeCurrent | metric.AlarmDischargeCurrent | metric.AlarmUnderTemp
			active := int(math.Round(alarms))&bits != 0
			return true, active, map[string]any{"alarms": int(math.Round(alarms)) & bits}
		},
	})

	// Cell imbalance with a small recovery hysteresis.
	specs = append(specs, condSpec{
		key:  CodeCellImbalance,
		code: CodeCellImbalance,
		eval: func(open bool, th Thresholds) (bool, bool, map[string]any) {
			delta, deltaOK := e.bms[metric.BMSCellDelta]
			if !deltaOK {
				maxV, maxOK := e.bms[metric.BMSCellMax]
				minV, minOK := e.bms[metric.BMSCellMin]
				if maxOK && minOK {
					delta, deltaOK = maxV-minV, true
				}
			}
			alarms, alarmOK := e.bms[metric.BMSAlarms]
			if !deltaOK && !alarmOK {
				return false, false, nil
			}
			threshold := th.CellDeltaV
			if open {
				threshold *= 0.8
			}
			flagged := alarmOK && int(math.Round(alarms))&metric.AlarmImbalance != 0
			active := flagged || (deltaOK && delta >= threshold)
			return true, active, map[string]any{"delta_v": delta}
		},
	})

	// High temperature across inverter and BMS sensors.
	specs = append(specs, condSpec{
		key:  CodeHighTemp,
		code: CodeHighTemp,
		eval: func(open bool, th Thresholds) (bool, bool, map[string]any) {
			invTemp, invOK := e.inverter[metric.InvTemperature]
			maxBMS := 0.0
			bmsOK := false
			for _, id := range []metric.ID{metric.BMSTempMOSFET, metric.BMSTempBalancer, metric.BMSTempPack1, metric.BMSTempPack2} {
				if v, ok := e.bms[id]; ok {
					if !bmsOK || v > maxBMS {
						maxBMS = v
					}
					bmsOK = true
				}
			}
			warn, warnOK := e.inverter[metric.InvWarnings]
			alarms, alarmOK := e.bms[metric.BMSAlarms]
			if !invOK && !bmsOK && !warnOK && !alarmOK {
				return false, false, nil
			}
			invTh, bmsTh := th.InverterTempC, th.BMSTempC
			if open {
				invTh -= 5
				bmsTh -= 5
			}
			invHot := invOK && invTemp >= invTh
			bmsHot := bmsOK && maxBMS >= bmsTh
			bitHot := (warnOK && int(math.Round(warn))&metric.WarnOverTemp != 0) ||
				(alarmOK && int(math.Round(alarms))&metric.AlarmOverTemp != 0)
			active := invHot || bmsHot || bitHot
			sensor, temp := "inverter", invTemp
			switch {
			case invHot && bmsHot:
				if maxBMS-bmsTh > invTemp-invTh {
					sensor, temp = "bms", maxBMS
				}
			case bmsHot:
				sensor, temp = "bms", maxBMS
			case !invHot && !invOK && bmsOK:
				sensor, temp = "bms", maxBMS
			}
			return true, active, map[string]any{"temperature": temp, "sensor": sensor}
		},
	})

	// Device connection timeout per device.
	ids := make([]string, 0, len(e.devices))
	for id := range e.devices {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		deviceID := id
		specs = append(specs, condSpec{
			key:      CodeDeviceDisconnected + "\x00" + deviceID,
			code:     CodeDeviceDisconnected,
			recovery: CodeDeviceConnected,
			device:   deviceID,
			eval: func(bool, Thresholds) (bool, bool, map[string]any) {
				tr := e.devices[deviceID]
				ref := tr.last
				if ref.IsZero() {
					ref = tr.first
				}
				if ref.IsZero() {
					return false, false, nil
				}
				disconnected := now.Sub(ref) >= th.DisconnectedAfter
				return true, disconnected, map[string]any{"device": deviceID, "since_ms": ref.UnixMilli()}
			},
		})
	}
	return specs
}

// Run listens to readings and statuses and ticks so time-based conditions close
// or open even without new data. It returns nil when ctx ends or a subscription
// closes.
func (e *Engine) Run(ctx context.Context, readings *bus.Subscription[driver.Reading], statuses *bus.Subscription[driver.Status]) error {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case r, ok := <-readings.C():
			if !ok {
				return nil
			}
			if err := e.ObserveReading(ctx, r); err != nil {
				e.log.Error("events observe reading", "err", err)
			}
		case st, ok := <-statuses.C():
			if !ok {
				return nil
			}
			if err := e.ObserveStatus(ctx, st); err != nil {
				e.log.Error("events observe status", "err", err)
			}
		case <-ticker.C:
			if err := e.Evaluate(ctx, e.now()); err != nil {
				e.log.Error("events evaluate", "err", err)
			}
		}
	}
}
