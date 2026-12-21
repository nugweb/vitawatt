package main

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/nugweb/vitawatt/internal/bus"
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
// devices otherwise.
func startCollector(ctx context.Context, cfg *config.Config, db *store.DB, log *slog.Logger) (status.Source, *bus.Bus[events.Event], func(), error) {
	if cfg.Demo {
		return startDemoCollector(ctx, cfg, db, log)
	}
	return startRealCollector(ctx, cfg, db, log)
}

// startRealCollector polls the configured devices through real drivers. With
// no configured devices it returns a nil source and a no-op cleanup.
func startRealCollector(ctx context.Context, cfg *config.Config, db *store.DB, log *slog.Logger) (status.Source, *bus.Bus[events.Event], func(), error) {
	devices, err := device.List(ctx, db)
	if err != nil {
		return nil, nil, nil, err
	}
	if len(devices) == 0 {
		return nil, nil, func() {}, nil
	}
	reg := driver.NewRegistry()
	pi30.Register(reg)
	backend, bluezErr := antble.NewBlueZ()
	if bluezErr == nil {
		antble.Register(reg, backend)
	}
	sup := driver.NewSupervisor(reg, driver.Options{Log: log, Interval: 5 * time.Second})
	added := 0
	for _, d := range devices {
		if d.Driver == "ant-ble" && bluezErr != nil {
			log.Warn("ant-ble device skipped: BlueZ unavailable"+bleUnavailableHint(bluezErr), "device", d.ID, "err", bluezErr)
			continue
		}
		if d.Driver != "ant-ble" && d.Driver != "pi30" {
			log.Warn("device driver is not available yet", "device", d.ID, "driver", d.Driver)
			continue
		}
		if err := sup.Add(driver.Config{ID: d.ID, Name: d.Name, Driver: d.Driver, Params: d.Params}); err != nil {
			return nil, nil, nil, err
		}
		added++
	}
	if added == 0 {
		return nil, nil, func() {}, nil
	}
	writer, err := history.NewWriter(db, history.WriterOptions{Origin: driver.OriginReal, Interval: 5 * time.Second})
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
			log.Error("history writer stopped", "err", err)
		}
	}()
	go func() {
		defer wg.Done()
		if err := engine.Run(collectCtx, eventReadings, eventStatuses); err != nil && collectCtx.Err() == nil {
			log.Error("event engine stopped", "err", err)
		}
	}()
	src := status.NewLiveSource(sup, db, driver.OriginReal, false, cfg.Location, 5*time.Second, nil)
	cleanup := func() {
		cancel()
		sup.Wait()
		wg.Wait()
		sub.Cancel()
		eventReadings.Cancel()
		eventStatuses.Cancel()
		if err := writer.Close(context.Background()); err != nil {
			log.Error("close history writer", "err", err)
		}
	}
	return src, engine.Events(), cleanup, nil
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
