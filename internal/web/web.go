package web

import (
	"log/slog"
	"net/netip"
	"time"

	"github.com/nugweb/vitawatt/internal/auth"
	"github.com/nugweb/vitawatt/internal/device"
	"github.com/nugweb/vitawatt/internal/settings"
	"github.com/nugweb/vitawatt/internal/status"
)

// Options configures the web layer.
type Options struct {
	// Dev turns on development-only pages such as /_styleguide.
	Dev      bool
	Location *time.Location
	Log      *slog.Logger
	// Auth enables the authentication pages and routes when non-nil.
	Auth *auth.Service
	// TrustedProxies are the reverse proxy CIDRs whose forwarded headers are
	// trusted. Empty means all forwarded headers are ignored.
	TrustedProxies []netip.Prefix
	// Home supplies current readings for the dashboard. Nil shows the empty
	// state; tests and the demo server provide a source.
	Home status.Source
	// HomeRefresh controls how often SSE pushes updated status. Default 1s.
	HomeRefresh time.Duration
	// Demo runs the simulator-backed wizard paths.
	Demo bool
	// Devices supplies scanner, port lister, prober and read tester for the wizard.
	Devices *device.Services
	// DeviceApplier receives the configured device list after wizard or
	// settings changes so the running collector applies them without restart.
	DeviceApplier device.Applier
	// TelegramConfigured reports whether a bot token is present in the environment.
	TelegramConfigured bool
	// InverterSettings coordinates gated inverter setting changes. Nil builds
	// the default service from Auth's database and clock.
	InverterSettings *settings.Service
}

// Web holds what handlers share.
type Web struct {
	opts     Options
	assets   *Assets
	r        *Renderer
	auth     *auth.Service
	inverter *settings.Service
	router   *Router
}

// Renderer exposes the page renderer to other handlers.
func (w *Web) Renderer() *Renderer { return w.r }
