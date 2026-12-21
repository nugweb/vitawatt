package main

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/nugweb/vitawatt/internal/bus"
	"github.com/nugweb/vitawatt/internal/collector"
	"github.com/nugweb/vitawatt/internal/config"
	"github.com/nugweb/vitawatt/internal/device"
	"github.com/nugweb/vitawatt/internal/driver"
	"github.com/nugweb/vitawatt/internal/driver/antble"
	"github.com/nugweb/vitawatt/internal/driver/pi30"
	"github.com/nugweb/vitawatt/internal/driver/simulator"
	"github.com/nugweb/vitawatt/internal/events"
	"github.com/nugweb/vitawatt/internal/history"
	"github.com/nugweb/vitawatt/internal/status"
	"github.com/nugweb/vitawatt/internal/store"
)

// startCollector runs the simulator in demo mode and the configured real
// devices otherwise. The returned applier is nil in demo mode.
func startCollector(ctx context.Context, cfg *config.Config, db *store.DB, log *slog.Logger) (status.Source, *bus.Bus[events.Event], device.Applier, func(), error) {
	if cfg.Demo {
		src, ev, cleanup, err := startDemoCollector(ctx, cfg, db, log)
		return src, ev, nil, cleanup, err
	}
	return startRealCollector(ctx, cfg, db, log)
}

type unavailableBLEBackend struct{ err error }

func (b unavailableBLEBackend) Connect(context.Context, string) (antble.Transport, error) {
	return nil, b.err
}

func (b unavailableBLEBackend) Scan(context.Context, time.Duration) ([]antble.Device, error) {
	return nil, b.err
}

// startRealCollector runs the real-device collector even when no devices are
// configured yet, so devices added later start without a restart.
func startRealCollector(ctx context.Context, cfg *config.Config, db *store.DB, log *slog.Logger) (status.Source, *bus.Bus[events.Event], device.Applier, func(), error) {
	devices, err := device.List(ctx, db)
	if err != nil {
		return nil, nil, nil, nil, err
	}
	reg := driver.NewRegistry()
	pi30.Register(reg)
	backend, bluezErr := antble.NewBlueZ()
	if bluezErr == nil {
		antble.Register(reg, backend)
	} else {
		log.Warn("BlueZ unavailable"+bleUnavailableHint(bluezErr), "err", bluezErr)
		antble.Register(reg, unavailableBLEBackend{err: bluezErr})
	}
	col, err := collector.New(collector.Options{
		DB: db, Registry: reg, Origin: driver.OriginReal, Log: log, Location: cfg.Location,
		Interval:   5 * time.Second,
		Supervisor: driver.Options{Log: log, Interval: 5 * time.Second},
		Writer:     history.WriterOptions{Origin: driver.OriginReal, Interval: 5 * time.Second},
		Events:     events.Options{Log: log},
	})
	if err != nil {
		return nil, nil, nil, nil, err
	}
	if err := col.Start(ctx, devices); err != nil {
		_ = col.Close()
		return nil, nil, nil, nil, err
	}
	cleanup := func() {
		if err := col.Close(); err != nil {
			log.Error("close collector", "err", err)
		}
	}
	return col.Source(), col.Events(), col, cleanup, nil
}

// startDemoCollector runs the simulator and history writer when demo mode is
// enabled. Without demo mode it returns a nil source and a no-op cleanup.
func startDemoCollector(ctx context.Context, cfg *config.Config, db *store.DB, log *slog.Logger) (status.Source, *bus.Bus[events.Event], func(), error) {
	if !cfg.Demo {
		return nil, nil, func() {}, nil
	}
	world := simulator.NewWorld(simulator.Options{
		Seed:       1,
		Location:   cfg.Location,
		InitialSOC: simulator.DefaultInitialSOC,
	})
	reg := driver.NewRegistry()
	simulator.Register(reg, world)
	sup := driver.NewSupervisor(reg, driver.Options{Log: log, Interval: 5 * time.Second})
	if err := sup.Add(driver.Config{ID: "sim-inverter", Name: "Simulated inverter", Driver: "simulator"}); err != nil {
		return nil, nil, nil, err
	}
	if err := sup.Add(driver.Config{ID: "sim-bms", Name: "Simulated BMS", Driver: "simulator-bms"}); err != nil {
		return nil, nil, nil, err
	}
	writer, err := history.NewWriter(db, history.WriterOptions{Origin: driver.OriginSimulator, Interval: 5 * time.Second})
	if err != nil {
		return nil, nil, nil, err
	}
	engine := events.NewEngine(db, events.Options{Log: log})
	collectCtx, cancel := context.WithCancel(ctx)
	sub := sup.Readings().Subscribe(64)
	eventReadings := sup.Readings().Subscribe(64)
	eventStatuses := sup.Statuses().Subscribe(16)
	sup.Start(collectCtx)
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		if err := writer.Run(collectCtx, sub); err != nil && collectCtx.Err() == nil {
			log.Error("demo history writer stopped", "err", err)
		}
	}()
	go func() {
		defer wg.Done()
		if err := engine.Run(collectCtx, eventReadings, eventStatuses); err != nil && collectCtx.Err() == nil {
			log.Error("demo event engine stopped", "err", err)
		}
	}()
	src := status.NewLiveSource(sup, db, driver.OriginSimulator, true, cfg.Location, 5*time.Second, nil)
	cleanup := func() {
		cancel()
		sup.Wait()
		wg.Wait()
		sub.Cancel()
		eventReadings.Cancel()
		eventStatuses.Cancel()
		if err := writer.Close(context.Background()); err != nil {
			log.Error("close demo history writer", "err", err)
		}
	}
	return src, engine.Events(), cleanup, nil
}
