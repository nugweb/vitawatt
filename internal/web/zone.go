package web

import (
	"context"
	"time"

	"github.com/nugweb/vitawatt/internal/i18n"
	"github.com/nugweb/vitawatt/internal/store"
)

// instanceLocationFor returns the effective instance time zone: the zone saved
// at setup when present, otherwise VITAWATT_TZ / the system zone from config.
func (w *Web) instanceLocationFor(ctx context.Context, db *store.DB) *time.Location {
	if db != nil {
		if raw, ok, err := db.GetSetting(ctx, "instance_timezone"); err == nil && ok && raw != "" {
			if loc, err := time.LoadLocation(raw); err == nil {
				return loc
			}
		}
	}
	if w.opts.Location != nil {
		return w.opts.Location
	}
	return time.UTC
}

func (w *Web) instanceTimezoneNameFor(ctx context.Context) string {
	var db *store.DB
	if w.auth != nil {
		db = w.auth.DB()
	}
	return i18n.LocationName(w.instanceLocationFor(ctx, db))
}

func (w *Web) instanceTimezoneName() string {
	return w.instanceTimezoneNameFor(context.Background())
}

// lastDataLine formats the newest received sample with its explicit zone.
func lastDataLine(l i18n.Localizer, t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return l.T("data.last_received", "time", l.DateTime(t), "zone", l.ZoneLabel(t))
}
