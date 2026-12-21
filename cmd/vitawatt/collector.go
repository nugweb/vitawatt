package main

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/OWNER/vitawatt/internal/config"
	"github.com/OWNER/vitawatt/internal/driver"
	"github.com/OWNER/vitawatt/internal/driver/simulator"
	"github.com/OWNER/vitawatt/internal/history"
	"github.com/OWNER/vitawatt/internal/status"
	"github.com/OWNER/vitawatt/internal/store"
)

// startDemoCollector runs the simulator and history writer when demo mode is
// enabled. Without demo mode it returns a nil source and a no-op cleanup.
func startDemoCollector(ctx context.Context, cfg *config.Config, db *store.DB, log *slog.Logger) (status.Source, func(), error) {
	if !cfg.Demo {
		return nil, func() {}, nil
	}
	world := simulator.NewWorld(simulator.Options{Seed: 1, Location: cfg.Location})
	reg := driver.NewRegistry()
	simulator.Register(reg, world)
	sup := driver.NewSupervisor(reg, driver.Options{Log: log, Interval: 5 * time.Second})
	if err := sup.Add(driver.Config{ID: "sim-inverter", Name: "Simulated inverter", Driver: "simulator"}); err != nil {
		return nil, nil, err
	}
	if err := sup.Add(driver.Config{ID: "sim-bms", Name: "Simulated BMS", Driver: "simulator-bms"}); err != nil {
		return nil, nil, err
	}
	writer, err := history.NewWriter(db, history.WriterOptions{Origin: driver.OriginSimulator, Interval: 5 * time.Second})
	if err != nil {
		return nil, nil, err
	}
	collectCtx, cancel := context.WithCancel(ctx)
	sub := sup.Readings().Subscribe(64)
	sup.Start(collectCtx)
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		if err := writer.Run(collectCtx, sub); err != nil && collectCtx.Err() == nil {
			log.Error("demo history writer stopped", "err", err)
		}
	}()
	src := status.NewLiveSource(sup, db, driver.OriginSimulator, true, cfg.Location, 5*time.Second, nil)
	cleanup := func() {
		cancel()
		sup.Wait()
		wg.Wait()
		sub.Cancel()
		if err := writer.Close(context.Background()); err != nil {
			log.Error("close demo history writer", "err", err)
		}
	}
	return src, cleanup, nil
}
