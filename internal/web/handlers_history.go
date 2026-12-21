package web

import (
	"context"
	"html/template"
	"math"
	"net/http"
	"time"

	"github.com/nugweb/vitawatt/internal/auth"
	"github.com/nugweb/vitawatt/internal/chart"
	"github.com/nugweb/vitawatt/internal/driver"
	"github.com/nugweb/vitawatt/internal/history"
	"github.com/nugweb/vitawatt/internal/metric"
	"github.com/nugweb/vitawatt/internal/order"
	"github.com/nugweb/vitawatt/internal/store"
)

type historyRangeDef struct {
	Key      string
	Duration time.Duration
}

var historyRanges = []historyRangeDef{
	{"1h", time.Hour},
	{"24h", 24 * time.Hour},
	{"7d", 7 * 24 * time.Hour},
	{"30d", 30 * 24 * time.Hour},
	{"1y", 365 * 24 * time.Hour},
}

type historyRangeLink struct {
	Key    string
	Label  string
	Href   string
	Active bool
}

type tableRow struct {
	Time  string
	Value string
}

type historyChartView struct {
	ID      string
	Title   string
	Summary string
	Source  string
	SVG     template.HTML
	Rows    []tableRow
}

type historyView struct {
	Ranges   []historyRangeLink
	Totals   string
	Charts   []historyChartView
	LastData string
	ZoneName string
}

func (w *Web) dataOrigin(ctx context.Context) driver.Origin {
	if w.auth == nil || w.auth.DB() == nil {
		return driver.OriginReal
	}
	db := w.auth.DB()
	if raw, ok, err := db.GetSetting(ctx, "data_origin"); err == nil && ok && raw != "" {
		return driver.Origin(raw)
	}
	if sim, known := store.PathMode(db.Path()); known && sim {
		return driver.OriginSimulator
	}
	return driver.OriginReal
}

func (w *Web) handleHistory(wr http.ResponseWriter, r *http.Request, user auth.User, _ auth.Session) {
	rangeKey := r.URL.Query().Get("range")
	def := historyRanges[1]
	found := false
	for _, candidate := range historyRanges {
		if candidate.Key == rangeKey {
			def = candidate
			found = true
			break
		}
	}
	if !found {
		rangeKey = def.Key
	}
	now := time.Now()
	from := now.Add(-def.Duration)
	to := now
	db := w.auth.DB()
	origin := w.dataOrigin(r.Context())

	p := w.r.NewPage(r, w.opts.Location, "history.title")
	p.Current = "history"
	p.Nav = buildNav(w.navItems(p.L, user.IsAdmin()))
	p.Scripts = []string{"js/chart.js"}
	if !auth.RequestHTTPS(r) {
		p.Banners = append(p.Banners, InsecureBanner(p.L))
	}

	view := historyView{}
	for _, rr := range historyRanges {
		view.Ranges = append(view.Ranges, historyRangeLink{
			Key: rr.Key, Label: p.L.T("history.range." + rr.Key), Href: "/history?range=" + rr.Key, Active: rr.Key == rangeKey,
		})
	}

	type historySpec struct {
		metric metric.ID
		title  string
		class  string
		source string
		format func(float64) string
	}
	specs := []historySpec{
		{metric.PVPower, "history.metric.production", "solar", "", func(v float64) string { return p.L.Power(v) }},
		{metric.OutputPower, "history.metric.consumption", "load", "", func(v float64) string { return p.L.Power(v) }},
	}
	// Battery SOC prefers the BMS because a BMS-only setup has no inverter SOC.
	// Fall back to the inverter value and state which source was used.
	socRes, err := history.History(r.Context(), db, history.HistoryOptions{
		Metric: metric.BMSSOC, From: from, To: to, Origin: origin,
	})
	if err != nil {
		w.opts.Log.Error("history chart", "metric", metric.BMSSOC, "err", err)
		w.renderError(wr, r, auth.User{}, http.StatusInternalServerError, "error.internal")
		return
	}
	socSource := "history.soc_source.bms"
	if len(socRes.Points) == 0 {
		socRes, err = history.History(r.Context(), db, history.HistoryOptions{
			Metric: metric.InvBattSOC, From: from, To: to, Origin: origin,
		})
		if err != nil {
			w.opts.Log.Error("history chart", "metric", metric.InvBattSOC, "err", err)
			w.renderError(wr, r, auth.User{}, http.StatusInternalServerError, "error.internal")
			return
		}
		socSource = "history.soc_source.inverter"
	}
	specs = append(specs, historySpec{
		metric: metric.BMSSOC, title: "history.metric.soc", class: "battery", source: socSource,
		format: func(v float64) string { return p.L.Quantity(v, 0, "%") },
	})
	// Keep the selected SOC result instead of querying the metric again.
	socResult := socRes
	var lastResolution history.Resolution
	for _, spec := range specs {
		var res history.HistoryResult
		if spec.class == "battery" {
			res = socResult
		} else {
			res, err = history.History(r.Context(), db, history.HistoryOptions{
				Metric: spec.metric, From: from, To: to, Origin: origin,
			})
			if err != nil {
				w.opts.Log.Error("history chart", "metric", spec.metric, "err", err)
				w.renderError(wr, r, auth.User{}, http.StatusInternalServerError, "error.internal")
				return
			}
		}
		lastResolution = res.Resolution
		points := chartPoints(res, from, to)
		chartView := buildHistoryChart(p.L, spec.title, spec.class, points, res, spec.format)
		if spec.source != "" {
			chartView.Source = p.L.T(spec.source)
		}
		view.Charts = append(view.Charts, chartView)
	}

	// Grid outage comes from the summaries' dedicated column.
	outagePoints, err := w.gridOutagePoints(r.Context(), db, origin, from, to)
	if err != nil {
		w.opts.Log.Error("history grid outage", "err", err)
		w.renderError(wr, r, auth.User{}, http.StatusInternalServerError, "error.internal")
		return
	}
	view.Charts = append(view.Charts, buildHistoryChart(p.L, "history.metric.grid_outage", "grid", outagePoints, history.HistoryResult{Resolution: lastResolution}, func(v float64) string { return p.L.Quantity(v, 0, "s") }))

	prod, cons, grid, available, err := w.rangeTotals(r.Context(), db, origin, from, to, lastResolution)
	if err != nil {
		w.opts.Log.Error("history totals", "err", err)
		w.renderError(wr, r, auth.User{}, http.StatusInternalServerError, "error.internal")
		return
	}
	text := func(ok bool, wh float64) string {
		if !ok {
			return p.L.T("history.unavailable")
		}
		return p.L.Energy(wh)
	}
	view.Totals = p.L.T("history.totals_sentence",
		"production", text(available[0], prod),
		"consumption", text(available[1], cons),
		"grid", text(available[2], grid))
	var latestAt time.Time
	if snaps, lerr := history.Latest(r.Context(), db, origin); lerr == nil {
		for _, snap := range snaps {
			if snap.At.After(latestAt) {
				latestAt = snap.At
			}
		}
	}
	view.LastData = lastDataLine(p.L, latestAt)
	view.ZoneName = p.L.LocationName()
	p.Data = view
	w.r.Render(wr, http.StatusOK, "history", p)
}

func chartPoints(res history.HistoryResult, from, to time.Time) []chart.Point {
	byTime := make(map[time.Time]history.Point, len(res.Points))
	for _, pt := range res.Points {
		byTime[pt.At.UTC()] = pt
	}
	if res.Resolution == history.ResolutionDetail {
		points := make([]chart.Point, 0, len(res.Points)+4)
		interval := history.DefaultInterval
		var prev time.Time
		for _, pt := range res.Points {
			if !prev.IsZero() && pt.At.Sub(prev) > 3*interval {
				points = append(points, chart.Point{At: prev.Add(interval), Valid: false})
			}
			points = append(points, chart.Point{At: pt.At, Value: pt.Value, Valid: true})
			prev = pt.At
		}
		return points
	}
	step := time.Hour
	if res.Resolution == history.ResolutionDaily {
		step = 24 * time.Hour
	}
	start := from.UTC().Truncate(step)
	if start.Before(from.UTC()) {
		start = start.Add(step)
	}
	points := make([]chart.Point, 0, int(to.Sub(from)/step)+2)
	for t := start; t.Before(to.UTC()); t = t.Add(step) {
		if pt, ok := byTime[t]; ok {
			points = append(points, chart.Point{At: t, Value: pt.Value, Valid: true})
		} else {
			points = append(points, chart.Point{At: t, Valid: false})
		}
	}
	return points
}

func (w *Web) gridOutagePoints(ctx context.Context, db *store.DB, origin driver.Origin, from, to time.Time) ([]chart.Point, error) {
	if err := history.EnsureSummaries(ctx, db, from, to, origin, history.DefaultInterval); err != nil {
		return nil, err
	}
	step := time.Hour
	table := history.ResolutionHourly
	if to.Sub(from) > 60*24*time.Hour {
		step = 24 * time.Hour
		table = history.ResolutionDaily
	}
	var summaries []history.Summary
	var err error
	if table == history.ResolutionDaily {
		summaries, err = history.DailySummaries(ctx, db, from, to, origin)
	} else {
		summaries, err = history.HourlySummaries(ctx, db, from, to, origin)
	}
	if err != nil {
		return nil, err
	}
	byTime := make(map[time.Time]float64, len(summaries))
	for _, s := range summaries {
		byTime[s.Start.UTC()] = s.GridOutageSeconds
	}
	start := from.UTC().Truncate(step)
	if start.Before(from.UTC()) {
		start = start.Add(step)
	}
	var points []chart.Point
	for t := start; t.Before(to.UTC()); t = t.Add(step) {
		if v, ok := byTime[t]; ok {
			points = append(points, chart.Point{At: t, Value: v, Valid: true})
		} else {
			points = append(points, chart.Point{At: t, Valid: false})
		}
	}
	return points, nil
}

func buildHistoryChart(l i18nLocalizer, titleKey, class string, points []chart.Point, res history.HistoryResult, format func(float64) string) historyChartView {
	title := l.T(titleKey)
	id := "chart-" + class
	validCount := 0
	minimum, maximum := math.Inf(1), math.Inf(-1)
	for _, p := range points {
		if !p.Valid || math.IsNaN(p.Value) || math.IsInf(p.Value, 0) {
			continue
		}
		validCount++
		if p.Value < minimum {
			minimum = p.Value
		}
		if p.Value > maximum {
			maximum = p.Value
		}
	}
	summary := l.T("history.chart.no_data")
	if validCount > 0 {
		summary = l.T("history.chart.summary", "count", validCount, "min", format(minimum), "max", format(maximum))
	}
	timeFormat := func(t time.Time) string {
		if res.Resolution == history.ResolutionDaily {
			return l.Date(t)
		}
		return l.DateTime(t)
	}
	svg := chart.Render(chart.Options{
		ID: id, Title: title, Description: summary, Class: class,
		Kind: chooseKind(class), Points: points, Format: format, FormatTime: timeFormat, EmptyText: l.T("history.chart.no_data"),
	})
	rows := make([]tableRow, 0, len(points))
	for _, p := range order.NewestFirst(points, func(pt chart.Point) time.Time { return pt.At }) {
		row := tableRow{Time: timeFormat(p.At)}
		if p.Valid {
			row.Value = format(p.Value)
		} else {
			row.Value = l.T("history.gap")
		}
		rows = append(rows, row)
	}
	return historyChartView{ID: id, Title: title, Summary: summary, SVG: template.HTML(svg), Rows: rows} //nolint:gosec // chart.Render escapes all text
}

func chooseKind(class string) string {
	if class == "grid" {
		return "bar"
	}
	return "line"
}

func (w *Web) rangeTotals(ctx context.Context, db *store.DB, origin driver.Origin, from, to time.Time, res history.Resolution) (float64, float64, float64, [3]bool, error) {
	var prod, cons, grid float64
	var available [3]bool
	if res == history.ResolutionDetail || res == "" {
		t, err := history.EnergyBetween(ctx, db, from, to, origin, history.DefaultInterval)
		if err != nil {
			return 0, 0, 0, available, err
		}
		return t.Production.Wh, t.Consumption.Wh, t.GridImport.Wh,
			[3]bool{t.Production.Available, t.Consumption.Available, t.GridImport.Available}, nil
	}
	var summaries []history.Summary
	var err error
	if res == history.ResolutionDaily {
		summaries, err = history.DailySummaries(ctx, db, from, to, origin)
	} else {
		summaries, err = history.HourlySummaries(ctx, db, from, to, origin)
	}
	if err != nil {
		return 0, 0, 0, available, err
	}
	for _, s := range summaries {
		if s.Production.Available {
			prod += s.Production.Wh
			available[0] = true
		}
		if s.Consumption.Available {
			cons += s.Consumption.Wh
			available[1] = true
		}
		if s.GridImport.Available {
			grid += s.GridImport.Wh
			available[2] = true
		}
	}
	return prod, cons, grid, available, nil
}

// i18nLocalizer is the subset of i18n.Localizer used by chart builders.
type i18nLocalizer interface {
	T(key string, params ...any) string
	Number(v float64, decimals int) string
	Quantity(v float64, decimals int, unit string) string
	Energy(wh float64) string
	Power(w float64) string
	Date(time.Time) string
	Time(time.Time) string
	DateTime(time.Time) string
	Duration(time.Duration) string
}
