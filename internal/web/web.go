package web

import (
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/OWNER/vitawatt/internal/i18n"
)

// Options configures the web layer.
type Options struct {
	// Dev turns on development-only pages such as /_styleguide.
	Dev      bool
	Location *time.Location
	Log      *slog.Logger
}

// Web holds what handlers share.
type Web struct {
	opts   Options
	assets *Assets
	r      *Renderer
}

// Register adds the web layer's routes to mux.
func Register(mux *http.ServeMux, opts Options) (*Web, error) {
	if opts.Log == nil {
		opts.Log = slog.Default()
	}
	if opts.Location == nil {
		opts.Location = time.UTC
	}
	assets, err := NewAssets()
	if err != nil {
		return nil, err
	}
	bundle, err := i18n.Default()
	if err != nil {
		return nil, fmt.Errorf("load translations: %w", err)
	}
	r, err := NewRenderer(assets, bundle, opts.Log)
	if err != nil {
		return nil, err
	}
	r.AllowQueryOverrides = opts.Dev
	w := &Web{opts: opts, assets: assets, r: r}

	mux.Handle("GET /static/", assets.Handler())
	if opts.Dev {
		mux.HandleFunc("GET /_styleguide", w.styleguide)
	}
	return w, nil
}

// Renderer exposes the page renderer to other handlers.
func (w *Web) Renderer() *Renderer { return w.r }
