package web

import (
	"net/http"
	"time"
)

// styleguideTokens lists the color tokens shown as swatches. A test checks
// that each one exists in tokens.css.
var styleguideTokens = []string{
	"bg", "surface", "surface-2", "text", "muted", "border", "border-strong", "accent", "link", "focus",
	"solar-ink", "solar-fill", "solar-tint", "battery-ink", "battery-fill", "battery-tint",
	"grid-ink", "grid-fill", "grid-tint", "load-ink", "load-fill", "load-tint",
	"ok-ink", "ok-tint", "info-ink", "info-tint", "warn-ink", "warn-tint", "danger-ink", "danger-tint",
}

type styleguideData struct {
	Tokens  []string
	Banners []Banner
}

// styleguide shows every component and state. It is registered only in
// development mode and is plain English: it is a tool for people building
// VitaWatt, not part of the product.
func (w *Web) styleguide(rw http.ResponseWriter, req *http.Request) {
	p := w.r.NewPage(req, w.opts.Location, "")
	p.Title = "Style guide"
	p.Current = "home"
	p.Nav = buildNav([]NavItem{
		{Key: "home", Href: "#", Icon: "house", Label: "Home"},
		{Key: "history", Href: "#", Icon: "history", Label: "History"},
		{Key: "battery", Href: "#", Icon: "battery-full", Label: "Battery"},
		{Key: "events", Href: "#", Icon: "list", Label: "Events"},
		{Key: "settings", Href: "#", Icon: "settings", Label: "Settings"},
	})
	p.Data = styleguideData{
		Tokens: styleguideTokens,
		Banners: []Banner{
			DemoBanner(p.L),
			StaleBanner(p.L, 26*time.Minute),
			DisconnectedBanner(p.L, "Battery pack"),
			InsecureBanner(p.L),
		},
	}
	w.r.Render(rw, http.StatusOK, "styleguide", p)
}
