package web

import (
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/OWNER/vitawatt/internal/auth"
	"github.com/OWNER/vitawatt/internal/export"
	"github.com/OWNER/vitawatt/internal/history"
)

const exportDateLayout = "2006-01-02"

type exportKindOption struct {
	Value string
	Label string
}

type exportView struct {
	From     string
	To       string
	Kind     string
	Kinds    []exportKindOption
	ErrorKey string
}

func (w *Web) navItems(l i18nLocalizer, current string) []NavItem {
	return []NavItem{
		{Key: "home", Href: "/", Icon: "house", Label: l.T("nav.home")},
		{Key: "history", Href: "/history", Icon: "history", Label: l.T("nav.history")},
		{Key: "battery", Href: "/battery", Icon: "battery-full", Label: l.T("nav.battery")},
		{Key: "inverter", Href: "/inverter", Icon: "settings", Label: l.T("nav.inverter")},
		{Key: "events", Href: "/events", Icon: "list", Label: l.T("nav.events")},
		{Key: "learn", Href: "/learn", Icon: "book-open", Label: l.T("nav.learn")},
		{Key: "export", Href: "/export", Icon: "download", Label: l.T("nav.export")},
		{Key: "account", Href: "/account", Icon: "user", Label: l.T("nav.account")},
	}
}

func (w *Web) exportDefaults() (from, to time.Time) {
	now := time.Now().In(w.opts.Location)
	day := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, w.opts.Location)
	return day, day
}

func (w *Web) parseExport(r *http.Request) (from, to time.Time, kind export.Kind, fromRaw, toRaw, kindRaw, errorKey string) {
	q := r.URL.Query()
	defFrom, defTo := w.exportDefaults()
	fromRaw = q.Get("from")
	toRaw = q.Get("to")
	kindRaw = q.Get("kind")
	if kindRaw == "" {
		kindRaw = string(export.KindDetail)
	}
	var err error
	if kind, err = export.ParseKind(kindRaw); err != nil {
		return time.Time{}, time.Time{}, "", fromRaw, toRaw, kindRaw, "export.error.kind"
	}
	parseDate := func(raw string, def time.Time) (time.Time, error) {
		if raw == "" {
			return def, nil
		}
		t, err := time.ParseInLocation(exportDateLayout, raw, w.opts.Location)
		if err != nil {
			return time.Time{}, err
		}
		return t, nil
	}
	fromDay, err := parseDate(fromRaw, defFrom)
	if err != nil {
		return time.Time{}, time.Time{}, kind, fromRaw, toRaw, kindRaw, "export.error.bad_date"
	}
	toDay, err := parseDate(toRaw, defTo)
	if err != nil {
		return time.Time{}, time.Time{}, kind, fromRaw, toRaw, kindRaw, "export.error.bad_date"
	}
	from = fromDay
	to = toDay.AddDate(0, 0, 1)
	if err := export.ValidateRange(kind, from, to); err != nil {
		switch {
		case errors.Is(err, export.ErrRangeTooLong):
			return from, to, kind, fromRaw, toRaw, kindRaw, "export.error.too_long"
		case errors.Is(err, export.ErrInvalidKind):
			return from, to, kind, fromRaw, toRaw, kindRaw, "export.error.kind"
		default:
			return from, to, kind, fromRaw, toRaw, kindRaw, "export.error.range"
		}
	}
	return from, to, kind, fromDay.Format(exportDateLayout), toDay.Format(exportDateLayout), string(kind), ""
}

func (w *Web) renderExport(wr http.ResponseWriter, r *http.Request, status int, fromRaw, toRaw, kindRaw, errorKey string) {
	p := w.r.NewPage(r, w.opts.Location, "export.title")
	p.Current = "export"
	p.Nav = w.navItems(p.L, "export")
	if !auth.RequestHTTPS(r) {
		p.Banners = append(p.Banners, InsecureBanner(p.L))
	}
	if fromRaw == "" {
		defFrom, _ := w.exportDefaults()
		fromRaw = defFrom.Format(exportDateLayout)
	}
	if toRaw == "" {
		_, defTo := w.exportDefaults()
		toRaw = defTo.Format(exportDateLayout)
	}
	if kindRaw == "" {
		kindRaw = string(export.KindDetail)
	}
	view := exportView{
		From: fromRaw, To: toRaw, Kind: kindRaw, ErrorKey: errorKey,
		Kinds: []exportKindOption{
			{Value: string(export.KindDetail), Label: p.L.T("export.kind.detail")},
			{Value: string(export.KindHourly), Label: p.L.T("export.kind.hourly")},
			{Value: string(export.KindDaily), Label: p.L.T("export.kind.daily")},
		},
	}
	p.Data = view
	w.r.Render(wr, status, "export", p)
}

func (w *Web) handleExport(wr http.ResponseWriter, r *http.Request, _ auth.User, _ auth.Session) {
	_, _, _, fromRaw, toRaw, kindRaw, errKey := w.parseExport(r)
	status := http.StatusOK
	if errKey != "" {
		status = http.StatusBadRequest
	}
	w.renderExport(wr, r, status, fromRaw, toRaw, kindRaw, errKey)
}

func (w *Web) handleExportDownload(wr http.ResponseWriter, r *http.Request, _ auth.User, _ auth.Session) {
	from, to, kind, fromRaw, toRaw, kindRaw, errKey := w.parseExport(r)
	if errKey != "" {
		w.renderExport(wr, r, http.StatusBadRequest, fromRaw, toRaw, kindRaw, errKey)
		return
	}
	db := w.auth.DB()
	origin := w.dataOrigin(r.Context())
	if kind == export.KindHourly || kind == export.KindDaily {
		if err := history.EnsureSummaries(r.Context(), db, from, to, origin, history.DefaultInterval); err != nil {
			w.opts.Log.Error("export ensure summaries", "err", err)
			w.renderError(wr, r, auth.User{}, http.StatusInternalServerError, "error.internal")
			return
		}
	}
	columns := export.DetailColumns
	if kind != export.KindDetail {
		columns = export.SummaryColumns
	}
	headers := make(map[string]string, len(columns))
	// Build localized header names before streaming starts.
	loc := w.r.NewPage(r, w.opts.Location, "").L
	for _, id := range columns {
		headers[id] = loc.T("export.col." + id)
	}
	filename := fmt.Sprintf("vitawatt-%s-%s-%s.csv", kind, from.Format("20060102"), to.AddDate(0, 0, -1).Format("20060102"))
	wr.Header().Set("Content-Type", "text/csv; charset=utf-8")
	wr.Header().Set("Content-Disposition", `attachment; filename="`+filename+`"`)
	if err := export.WriteCSV(r.Context(), wr, export.Options{
		DB: db, Origin: origin, From: from, To: to, Kind: kind, Headers: headers,
	}); err != nil {
		w.opts.Log.Error("stream export", "err", err)
	}
}
