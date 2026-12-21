// Package collector owns the running supervisor, history writer, and event
// engine for real devices. Its device list can be replaced at runtime through
// Apply, so changes made in the wizard or settings take effect without a
// process restart.
package collector

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"sync"
	"time"

	"github.com/nugweb/vitawatt/internal/bus"
	"github.com/nugweb/vitawatt/internal/device"
	"github.com/nugweb/vitawatt/internal/driver"
	"github.com/nugweb/vitawatt/internal/events"
	"github.com/nugweb/vitawatt/internal/history"
	"github.com/nugweb/vitawatt/internal/status"
	"github.com/nugweb/vitawatt/internal/store"
)

// Options configures a Collector.
type Options struct {
	DB       *store.DB
	Registry *driver.Registry
	Origin   driver.Origin
	Log      *slog.Logger
	Location *time.Location
	Demo     bool
	Interval time.Duration

	Supervisor driver.Options
	Writer     history.WriterOptions
	Events     events.Options
}

// Collector runs one set of device loops and the shared sample writer and
// event engine that consume their readings.
type Collector struct {
	opt    Options
	sup    *driver.Supervisor
	writer *history.Writer
	engine *events.Engine
	source *status.LiveSource
	log    *slog.Logger

	mu      sync.Mutex
	applied map[string]driver.Config
	started bool
	closed  bool
	cancel  context.CancelFunc
	wg      sync.WaitGroup
	subs    []func()
}

// New prepares the supervisor, history writer, and event engine. Start begins
// running them.
func New(opt Options) (*Collector, error) {
	if opt.DB == nil {
		return nil, errors.New("collector: database is required")
	}
	if opt.Registry == nil {
		return nil, errors.New("collector: driver registry is required")
	}
	if opt.Origin == "" {
		opt.Origin = driver.OriginReal
	}
	if opt.Interval <= 0 {
		opt.Interval = 5 * time.Second
	}
	if opt.Location == nil {
		opt.Location = time.UTC
	}
	if opt.Log == nil {
		opt.Log = slog.Default()
	}
	opt.Supervisor.Log = opt.Log
	if opt.Supervisor.Interval <= 0 {
		opt.Supervisor.Interval = opt.Interval
	}
	opt.Writer.Origin = opt.Origin
	if opt.Writer.Interval <= 0 {
		opt.Writer.Interval = opt.Interval
	}
	opt.Events.Log = opt.Log
	writer, err := history.NewWriter(opt.DB, opt.Writer)
	if err != nil {
		return nil, err
	}
	sup := driver.NewSupervisor(opt.Registry, opt.Supervisor)
	engine := events.NewEngine(opt.DB, opt.Events)
	source := status.NewLiveSource(sup, opt.DB, opt.Origin, opt.Demo, opt.Location, opt.Interval, nil)
	return &Collector{
		opt:     opt,
		sup:     sup,
		writer:  writer,
		engine:  engine,
		source:  source,
		log:     opt.Log,
		applied: map[string]driver.Config{},
	}, nil
}

// Start launches the supervisor, history writer, and event engine, then
// applies the initial device list.
func (c *Collector) Start(ctx context.Context, devices []device.Config) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.started {
		return errors.New("collector: already started")
	}
	if c.closed {
		return errors.New("collector: already closed")
	}
	collectCtx, cancel := context.WithCancel(ctx)
	c.cancel = cancel
	readings := c.sup.Readings().Subscribe(64)
	eventReadings := c.sup.Readings().Subscribe(64)
	eventStatuses := c.sup.Statuses().Subscribe(16)
	c.subs = append(c.subs,
		func() { readings.Cancel() },
		func() { eventReadings.Cancel() },
		func() { eventStatuses.Cancel() },
	)
	if err := c.applyLocked(devices); err != nil {
		cancel()
		return err
	}
	c.sup.Start(collectCtx)
	c.wg.Add(2)
	go func() {
		defer c.wg.Done()
		if err := c.writer.Run(collectCtx, readings); err != nil && collectCtx.Err() == nil {
			c.log.Error("history writer stopped", "err", err)
		}
	}()
	go func() {
		defer c.wg.Done()
		if err := c.engine.Run(collectCtx, eventReadings, eventStatuses); err != nil && collectCtx.Err() == nil {
			c.log.Error("event engine stopped", "err", err)
		}
	}()
	c.started = true
	return nil
}

// Apply reconciles the running supervisor with devices: new devices are added,
// changed devices are restarted with the new configuration, and devices no
// longer present are removed. The shared consumers keep running.
func (c *Collector) Apply(_ context.Context, devices []device.Config) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return errors.New("collector: closed")
	}
	return c.applyLocked(devices)
}

func (c *Collector) applyLocked(devices []device.Config) error {
	desired := make(map[string]driver.Config, len(devices))
	for _, d := range devices {
		desired[d.ID] = driver.Config{
			ID:     d.ID,
			Name:   d.Name,
			Driver: d.Driver,
			Params: maps.Clone(d.Params),
		}
	}
	for id, old := range c.applied {
		want, ok := desired[id]
		if !ok || !sameConfig(old, want) {
			c.sup.Remove(id)
			delete(c.applied, id)
		}
	}
	for id, want := range desired {
		if _, ok := c.applied[id]; ok {
			continue
		}
		if err := c.sup.Add(want); err != nil {
			c.log.Warn("cannot apply device", "device", id, "err", err)
			continue
		}
		c.applied[id] = want
	}
	return nil
}

func sameConfig(a, b driver.Config) bool {
	return a.ID == b.ID && a.Name == b.Name && a.Driver == b.Driver &&
		a.Interval == b.Interval && maps.Equal(a.Params, b.Params)
}

// Source returns the live home-page snapshot source.
func (c *Collector) Source() status.Source { return c.source }

// Events returns the event bus for notifications.
func (c *Collector) Events() *bus.Bus[events.Event] { return c.engine.Events() }

// Supervisor exposes the running supervisor (used by tests and diagnostics).
func (c *Collector) Supervisor() *driver.Supervisor { return c.sup }

// Close stops every loop and flushes the history writer.
func (c *Collector) Close() error {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil
	}
	c.closed = true
	cancel := c.cancel
	c.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	c.sup.Wait()
	c.wg.Wait()
	for _, stop := range c.subs {
		stop()
	}
	return c.writer.Close(context.Background())
}
