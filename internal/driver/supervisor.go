package driver

import (
	"context"
	"fmt"
	"log/slog"
	"math"
	"sort"
	"sync"
	"time"

	"github.com/nugweb/vitawatt/internal/bus"
	"github.com/nugweb/vitawatt/internal/clock"
	"github.com/nugweb/vitawatt/internal/metric"
)

// Options tunes a Supervisor. Zero values take the defaults noted below.
type Options struct {
	Clock clock.Clock // default clock.Real
	Log   *slog.Logger

	Interval          time.Duration // poll interval when a device sets none; default 5s
	PollTimeout       time.Duration // limit for one Poll call; default 10s
	StaleAfter        time.Duration // no answer for this long means stale; default 15s
	DisconnectedAfter time.Duration // no answer for this long means disconnected; default 2m
	BackoffBase       time.Duration // first retry delay after a failure; default 2s
	BackoffMax        time.Duration // longest retry delay; default 30s
}

func (o *Options) fill() {
	if o.Clock == nil {
		o.Clock = clock.Real{}
	}
	if o.Log == nil {
		o.Log = slog.Default()
	}
	if o.Interval <= 0 {
		o.Interval = 5 * time.Second
	}
	if o.PollTimeout <= 0 {
		o.PollTimeout = 10 * time.Second
	}
	if o.StaleAfter <= 0 {
		o.StaleAfter = 15 * time.Second
	}
	if o.DisconnectedAfter <= 0 {
		o.DisconnectedAfter = 2 * time.Minute
	}
	if o.BackoffBase <= 0 {
		o.BackoffBase = 2 * time.Second
	}
	if o.BackoffMax <= 0 {
		o.BackoffMax = 30 * time.Second
	}
}

// DeviceState is what the dashboard needs to know about one device.
type DeviceState struct {
	Config Config
	Info   Info // zero until the driver has connected once
	Origin Origin
	Status Status
	Latest *Reading // nil until the first successful poll
}

type device struct {
	cfg    Config
	cancel context.CancelFunc
	state  DeviceState
	warned map[metric.ID]bool
}

// Supervisor polls every configured device on its own schedule, reconnects
// after failures with growing delays, and publishes readings and status
// changes.
type Supervisor struct {
	reg *Registry
	opt Options

	readings *bus.Bus[Reading]
	statuses *bus.Bus[Status]

	mu      sync.Mutex
	devices map[string]*device
	ctx     context.Context
	wg      sync.WaitGroup
}

// NewSupervisor returns a Supervisor that opens drivers from reg.
func NewSupervisor(reg *Registry, opt Options) *Supervisor {
	opt.fill()
	return &Supervisor{
		reg:      reg,
		opt:      opt,
		readings: bus.New[Reading](),
		statuses: bus.New[Status](),
		devices:  map[string]*device{},
	}
}

// Readings delivers every successful reading.
func (s *Supervisor) Readings() *bus.Bus[Reading] { return s.readings }

// Statuses delivers a Status whenever a device's state changes.
func (s *Supervisor) Statuses() *bus.Bus[Status] { return s.statuses }

// Start begins polling in the background. Devices added before or after Start
// are polled until ctx is canceled.
func (s *Supervisor) Start(ctx context.Context) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ctx = ctx
	for _, d := range s.devices {
		s.launch(d)
	}
}

// Wait blocks until every polling loop has stopped. Cancel the Start context first.
func (s *Supervisor) Wait() { s.wg.Wait() }

// Add registers a device. If the supervisor is running it starts polling now.
func (s *Supervisor) Add(cfg Config) error {
	if cfg.ID == "" {
		return fmt.Errorf("device needs an ID")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, dup := s.devices[cfg.ID]; dup {
		return fmt.Errorf("device %q already exists", cfg.ID)
	}
	if cfg.Interval <= 0 {
		cfg.Interval = s.opt.Interval
	}
	now := s.opt.Clock.Now()
	d := &device{
		cfg:    cfg,
		warned: map[metric.ID]bool{},
		state: DeviceState{
			Config: cfg,
			Status: Status{Device: cfg.ID, State: StateDisconnected, Since: now, Err: "not connected yet"},
		},
	}
	s.devices[cfg.ID] = d
	if s.ctx != nil {
		s.launch(d)
	}
	return nil
}

// Remove stops polling a device and forgets it.
func (s *Supervisor) Remove(id string) {
	s.mu.Lock()
	d, ok := s.devices[id]
	delete(s.devices, id)
	s.mu.Unlock()
	if ok && d.cancel != nil {
		d.cancel()
	}
}

// Snapshot returns every device's current state, sorted by ID.
func (s *Supervisor) Snapshot() []DeviceState {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]DeviceState, 0, len(s.devices))
	for _, d := range s.devices {
		out = append(out, d.state)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Config.ID < out[j].Config.ID })
	return out
}

// launch starts a device's loop. s.mu must be held.
func (s *Supervisor) launch(d *device) {
	ctx, cancel := context.WithCancel(s.ctx)
	d.cancel = cancel
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		s.loop(ctx, d)
	}()
}

func (s *Supervisor) loop(ctx context.Context, d *device) {
	log := s.opt.Log.With("device", d.cfg.ID, "driver", d.cfg.Driver)
	var (
		drv         Driver
		origin      Origin
		failures    int
		lastOK      time.Time
		silentSince = s.opt.Clock.Now() // when the device last answered, or when polling began
	)
	defer func() {
		if drv != nil {
			_ = drv.Close()
		}
	}()

	for ctx.Err() == nil {
		if drv == nil {
			var err error
			drv, origin, err = s.reg.Open(ctx, d.cfg)
			if err != nil {
				failures++
				log.Warn("cannot open device", "err", err, "attempt", failures)
				s.failed(d, err, lastOK, silentSince)
				s.opt.Clock.Sleep(ctx, s.backoff(failures))
				continue
			}
			s.setInfo(d, drv.Info(), origin)
		}

		pctx, cancel := context.WithTimeout(ctx, s.opt.PollTimeout)
		values, err := drv.Poll(pctx)
		cancel()
		now := s.opt.Clock.Now()

		if err != nil {
			if ctx.Err() != nil {
				return
			}
			failures++
			log.Warn("poll failed", "err", err, "attempt", failures)
			// Start over with a fresh connection: the device may have
			// dropped the link or gone to sleep.
			_ = drv.Close()
			drv = nil
			s.failed(d, err, lastOK, silentSince)
			s.opt.Clock.Sleep(ctx, s.backoff(failures))
			continue
		}

		if failures > 0 {
			log.Info("device recovered", "after_attempts", failures)
		}
		failures = 0
		lastOK = now
		silentSince = now
		s.succeeded(d, drv, origin, now, values)
		s.opt.Clock.Sleep(ctx, d.cfg.Interval)
	}
}

// backoff returns the wait before retry number n (1-based): the base delay,
// doubling each time, up to the maximum.
func (s *Supervisor) backoff(n int) time.Duration {
	d := float64(s.opt.BackoffBase) * math.Pow(2, float64(n-1))
	if d > float64(s.opt.BackoffMax) {
		return s.opt.BackoffMax
	}
	return time.Duration(d)
}

func (s *Supervisor) setInfo(d *device, info Info, origin Origin) {
	s.mu.Lock()
	d.state.Info = info
	d.state.Origin = origin
	s.mu.Unlock()
}

func (s *Supervisor) succeeded(d *device, drv Driver, origin Origin, now time.Time, raw map[metric.ID]float64) {
	info, caps := drv.Info(), drv.Capabilities()
	values := make(map[metric.ID]float64, len(raw))
	for id, v := range raw {
		switch {
		case math.IsNaN(v) || math.IsInf(v, 0):
			s.warnOnce(d, id, "non-finite value")
		case !caps.Has(id):
			s.warnOnce(d, id, "metric not declared in the driver's capabilities")
		default:
			values[id] = v
		}
	}
	r := Reading{Device: d.cfg.ID, Source: info.Kind, Origin: origin, At: now, Values: values}

	s.mu.Lock()
	d.state.Info = info
	d.state.Origin = origin
	d.state.Latest = &r
	changed := s.setState(d, StateConnected, now, "", now)
	status := d.state.Status
	s.mu.Unlock()

	if changed {
		s.statuses.Publish(status)
	}
	s.readings.Publish(r)
}

func (s *Supervisor) failed(d *device, err error, lastOK, silentSince time.Time) {
	now := s.opt.Clock.Now()
	silent := now.Sub(silentSince)
	state := StateConnected // a short blip is not worth alarming anyone
	switch {
	case lastOK.IsZero() || silent >= s.opt.DisconnectedAfter:
		// A device that has never answered counts as disconnected from the start.
		state = StateDisconnected
	case silent >= s.opt.StaleAfter:
		state = StateStale
	}

	s.mu.Lock()
	changed := s.setState(d, state, now, err.Error(), lastOK)
	status := d.state.Status
	s.mu.Unlock()
	if changed {
		s.statuses.Publish(status)
	}
}

// setState updates a device's status and reports whether the state changed.
// s.mu must be held.
func (s *Supervisor) setState(d *device, state State, now time.Time, errText string, lastOK time.Time) bool {
	st := &d.state.Status
	changed := st.State != state
	if changed {
		st.State = state
		st.Since = now
	}
	st.Err = errText
	st.LastSuccess = lastOK
	return changed
}

func (s *Supervisor) warnOnce(d *device, id metric.ID, why string) {
	s.mu.Lock()
	seen := d.warned[id]
	d.warned[id] = true
	s.mu.Unlock()
	if !seen {
		s.opt.Log.Warn("dropping metric", "device", d.cfg.ID, "metric", id, "reason", why)
	}
}
