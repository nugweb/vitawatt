package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"time"

	"github.com/nugweb/vitawatt/internal/auth"
	"github.com/nugweb/vitawatt/internal/config"
	"github.com/nugweb/vitawatt/internal/device"
	"github.com/nugweb/vitawatt/internal/driver/antble"
	"github.com/nugweb/vitawatt/internal/mcp"
	"github.com/nugweb/vitawatt/internal/probe"
	"github.com/nugweb/vitawatt/internal/server"
	"github.com/nugweb/vitawatt/internal/status"
	"github.com/nugweb/vitawatt/internal/store"
	"github.com/nugweb/vitawatt/internal/telegram"
	"github.com/nugweb/vitawatt/internal/version"
	"github.com/nugweb/vitawatt/internal/web"
)

func init() {
	register("serve", command{summary: "Run the web server and data collector", run: runServe})
	register("version", command{summary: "Print the version", run: runVersion})
	register("healthcheck", command{summary: "Exit 0 if the local server answers /healthz (used by Docker)", run: runHealthcheck})
}

func runServe(ctx context.Context, _ []string, _, stderr io.Writer) error {
	cfg, err := config.FromEnv()
	if err != nil {
		return fmt.Errorf("invalid configuration:\n%w", err)
	}
	log := newLogger(cfg, stderr)
	log.Info("starting", "version", version.Get().String(), "config", cfg)

	db, err := store.Open(store.Path(cfg.DataDir, cfg.Demo))
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()
	applied, err := db.Migrate(ctx, filepath.Join(cfg.DataDir, "backups"))
	if err != nil {
		return err
	}
	if len(applied) > 0 {
		log.Info("database migrated", "applied", applied)
	}

	authSvc := auth.NewService(db, auth.Options{})
	if _, err := authSvc.EnsureSetupToken(ctx, log, setupBaseURL(cfg.Listen), time.Now()); err != nil {
		return err
	}
	homeSource, eventBus, applier, stopCollector, err := startCollector(ctx, cfg, db, log)
	if err != nil {
		return err
	}
	defer stopCollector()
	if cfg.TelegramToken != "" {
		client := telegram.NewClient(cfg.TelegramToken)
		bot, berr := telegram.NewBot(telegram.Options{
			DB: db, Client: client, Location: cfg.Location, Log: log,
			Source: homeSource, Interval: 5 * time.Second, Demo: cfg.Demo,
		})
		if berr != nil {
			return berr
		}
		botCtx, stopBot := context.WithCancel(ctx)
		defer stopBot()
		go func() {
			if err := bot.Run(botCtx, eventBus); err != nil && botCtx.Err() == nil {
				log.Error("telegram bot stopped", "err", err)
			}
		}()
	}
	handler, err := routerWithSource(cfg, log, authSvc, homeSource, applier)
	if err != nil {
		return err
	}
	return server.Run(ctx, cfg.Listen, handler, log, 15*time.Second)
}

func setupBaseURL(listen string) string {
	host, port, err := net.SplitHostPort(listen)
	if err != nil {
		return ""
	}
	if host == "" || host == "0.0.0.0" || host == "::" {
		host = "localhost"
	}
	return "http://" + net.JoinHostPort(host, port)
}

func router(cfg *config.Config, log *slog.Logger, authSvc *auth.Service) (http.Handler, error) {
	return routerWithSource(cfg, log, authSvc, nil, nil)
}

func routerWithSource(cfg *config.Config, log *slog.Logger, authSvc *auth.Service, homeSource status.Source, applier device.Applier) (http.Handler, error) {
	services := device.DefaultServices(cfg.Demo)
	if !cfg.Demo {
		services.Prober = probe.DeviceProber{}
		services.Tester = probe.DeviceTester{}
		if backend, berr := antble.NewBlueZ(); berr == nil {
			services.Scanner = antble.NewDeviceScanner(backend)
		} else {
			services.Scanner = device.UnavailableScanner{Err: berr}
			log.Warn("BLE scanner unavailable"+bleUnavailableHint(berr), "err", berr)
		}
	}
	webRouter, err := web.NewRouter(web.Options{
		Dev: cfg.Dev, Location: cfg.Location, Log: log, Auth: authSvc,
		TrustedProxies: cfg.TrustedProxies, Home: homeSource,
		Demo: cfg.Demo, TelegramConfigured: cfg.TelegramToken != "",
		Devices: services, DeviceApplier: applier,
	})
	if err != nil {
		return nil, fmt.Errorf("set up web layer: %w", err)
	}
	healthz := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		_ = json.NewEncoder(w).Encode(struct {
			Status string `json:"status"`
			version.Info
		}{Status: "ok", Info: version.Get()})
	})
	if err := webRouter.Handle("GET /healthz", web.PolicyPublic, healthz); err != nil {
		return nil, err
	}
	if authSvc != nil && authSvc.DB() != nil {
		mcpServer, err := mcp.NewServer(mcp.Options{
			DB: authSvc.DB(), Source: homeSource, Location: cfg.Location, Log: log,
			Demo: cfg.Demo, Interval: 5 * time.Second,
		})
		if err != nil {
			return nil, fmt.Errorf("set up MCP endpoint: %w", err)
		}
		for _, pattern := range []string{"POST /mcp", "GET /mcp", "DELETE /mcp"} {
			if err := webRouter.Handle(pattern, web.PolicyAPIToken, mcpServer); err != nil {
				return nil, err
			}
		}
	}
	return webRouter, nil
}

func bleUnavailableHint(err error) string {
	if err == nil || !strings.Contains(err.Error(), "AppArmor") {
		return ""
	}
	return ": AppArmor denied system D-Bus access. Load deploy/apparmor/vitawatt-docker on the host and set security_opt apparmor=vitawatt-docker (see docs/install.md)."
}

func newLogger(cfg *config.Config, w io.Writer) *slog.Logger {
	opts := &slog.HandlerOptions{Level: cfg.LogLevel}
	if cfg.LogFormat == "json" {
		return slog.New(slog.NewJSONHandler(w, opts))
	}
	return slog.New(slog.NewTextHandler(w, opts))
}

func runVersion(_ context.Context, _ []string, stdout, _ io.Writer) error {
	_, err := fmt.Fprintln(stdout, version.Get().String())
	return err
}

func runHealthcheck(ctx context.Context, _ []string, _, _ io.Writer) error {
	cfg, err := config.FromEnv()
	if err != nil {
		return err
	}
	host, port, err := net.SplitHostPort(cfg.Listen)
	if err != nil {
		return err
	}
	if host == "" || host == "0.0.0.0" || host == "::" {
		host = "127.0.0.1"
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+net.JoinHostPort(host, port)+"/healthz", nil)
	if err != nil {
		return err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<10))
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("unhealthy: %s", strings.TrimSpace(resp.Status))
	}
	return nil
}
