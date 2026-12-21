package web

import (
	"context"
	"html/template"
	"math"
	"time"

	"github.com/nugweb/vitawatt/internal/chart"
	"github.com/nugweb/vitawatt/internal/events"
	"github.com/nugweb/vitawatt/internal/history"
	"github.com/nugweb/vitawatt/internal/i18n"
	"github.com/nugweb/vitawatt/internal/metric"
	"github.com/nugweb/vitawatt/internal/order"
)

type batteryTrendRangeDef struct {
	Key      string
	Duration time.Duration
}

var batteryTrendRanges = []batteryTrendRangeDef{
	{"6h", 6 * time.Hour},
	{"24h", 24 * time.Hour},
	{"7d", 7 * 24 * time.Hour},
	{"30d", 30 * 24 * time.Hour},
}

type batteryTrendLegend struct {
	Label string
	Class string
}

type batteryTrendRow struct {
	Time  string
	Value string
	Range string
	at    time.Time
}

type batteryTrendChart struct {
	ID        string
	Title     string
	Summary   string
	Source    string
	Legend    []batteryTrendLegend
	NarrowSVG template.HTML
	WideSVG   template.HTML
	HasSVG    bool
	Rows      []batteryTrendRow
	Stats     []batteryStatView
	Children  []batteryTrendChart
}

type batteryTrendEvent struct {
	Time       string
	Sentence   string
	Duration   string
	LevelLabel string
	PillLevel  string
	Shape      string
	Class      string
	Ongoing    bool
}

type batteryTrendEventLegend struct {
	Label string
	Shape string
	Class string
}

type batteryTrendView struct {
	Ranges      []historyRangeLink
	Charts      []batteryTrendChart
	Events      []batteryTrendEvent
	EventLegend []batteryTrendEventLegend
	HasEvents   bool
	LastData    string
	ZoneName    string
}

type eventMarkerSpec struct {
	Class  string
	Shape  string
	Icon   string
	Charts map[string]bool
}

var eventMarkerSpecs = map[string]eventMarkerSpec{
	events.CodeGridOutage:         {"grid_outage", "square", "plug-zap", chartSet("soc", "voltage", "power")},
	events.CodeGridRestored:       {"grid_restored", "ring", "power", chartSet("soc", "voltage", "power")},
	events.CodeBatteryLow:         {"battery_low", "triangle", "battery-low", chartSet("soc", "voltage")},
	events.CodeBatteryCritical:    {"battery_critical", "diamond", "battery-warning", chartSet("soc", "voltage")},
	events.CodeBatteryFull:        {"battery_full", "circle", "battery-full", chartSet("soc")},
	events.CodeCellImbalance:      {"cell_imbalance", "cross", "activity", chartSet("cells")},
	events.CodeHighTemp:           {"high_temp", "hex", "thermometer", chartSet("temp")},
	events.CodeDeviceDisconnected: {"device_disconnected", "plus", "wifi-off", chartSet("soc", "voltage", "power", "temp", "cells")},
	events.CodeDeviceConnected:    {"device_connected", "oct", "plug", chartSet("soc", "voltage", "power", "temp", "cells")},
	events.CodeBMSProtection:      {"bms_protection", "star", "octagon-alert", chartSet("soc", "voltage", "power", "temp", "cells")},
}

func chartSet(names ...string) map[string]bool {
	m := make(map[string]bool, len(names))
	for _, n := range names {
		m[n] = true
	}
	return m
}

func (w *Web) buildBatteryTrend(ctx context.Context, l i18n.Localizer, values map[metric.ID]float64, now time.Time, rangeKey string, from, to time.Time) (batteryTrendView, error) {
	view := batteryTrendView{}
	for _, rr := range batteryTrendRanges {
		view.Ranges = append(view.Ranges, historyRangeLink{
			Key: rr.Key, Label: l.T("battery.trend.range." + rr.Key),
			Href: "/battery?range=" + rr.Key, Active: rr.Key == rangeKey,
		})
	}
	db := w.auth.DB()
	origin := w.dataOrigin(ctx)
	thresholds := events.LoadThresholds(ctx, db)

	historyMetrics := []metric.ID{
		metric.BMSSOC, metric.InvBattSOC, metric.BMSVoltage,
		metric.BMSCurrent, metric.BMSPower,
		metric.BMSTempMOSFET, metric.BMSTempBalancer, metric.BMSTempPack1, metric.BMSTempPack2,
		metric.BMSCellDelta, metric.BMSSOH, metric.BMSCycles,
	}
	trend, err := history.Trend(ctx, db, history.TrendOptions{
		Metrics: historyMetrics, From: from, To: to, Origin: origin, MaxPoints: history.DefaultTrendPoints,
	})
	if err != nil {
		return view, err
	}

	rawEvents, err := events.ListOverlapping(ctx, db, from, to, 200)
	if err != nil {
		return view, err
	}
	bands := map[string][]chart.Band{}
	markers := map[string][]chart.Marker{}
	relevant := make([]events.Event, 0, len(rawEvents))
	for _, ev := range rawEvents {
		spec, ok := eventMarkerSpecs[ev.Code]
		if !ok {
			continue
		}
		relevant = append(relevant, ev)
		sentence := events.Sentence(l, ev)
		isPeriod := ev.Ongoing() || ev.Duration() > 0
		for chartKey := range spec.Charts {
			if isPeriod {
				end := ev.EndedAt
				if ev.Ongoing() || end.IsZero() {
					end = to
				}
				bands[chartKey] = append(bands[chartKey], chart.Band{
					From: ev.StartedAt, To: end, Label: sentence, Class: spec.Class,
				})
			}
			markers[chartKey] = append(markers[chartKey], chart.Marker{
				At: ev.StartedAt, Label: sentence, Class: spec.Class, Shape: spec.Shape,
			})
		}
	}
	relevant = order.NewestFirst(relevant, func(ev events.Event) time.Time { return ev.StartedAt })
	seenLegend := map[string]bool{}
	for _, ev := range relevant {
		spec := eventMarkerSpecs[ev.Code]
		if !seenLegend[ev.Code] {
			seenLegend[ev.Code] = true
			view.EventLegend = append(view.EventLegend, batteryTrendEventLegend{
				Label: l.T("battery.trend.marker." + ev.Code),
				Shape: spec.Shape, Class: spec.Class,
			})
		}
		row := batteryTrendEvent{
			Time:       l.DateTime(ev.StartedAt),
			Sentence:   events.Sentence(l, ev),
			LevelLabel: l.T("events.level." + string(ev.Level)),
			Shape:      spec.Shape,
			Class:      spec.Class,
			Ongoing:    ev.Ongoing(),
		}
		switch ev.Level {
		case events.LevelDanger:
			row.PillLevel = "danger"
		case events.LevelInfo:
			row.PillLevel = "info"
		default:
			row.PillLevel = "warn"
		}
		switch {
		case ev.Ongoing():
			row.Duration = l.T("events.ongoing")
		case ev.Duration() > 0:
			row.Duration = l.Duration(ev.Duration())
		default:
			row.Duration = l.T("battery.trend.event_instant")
		}
		view.Events = append(view.Events, row)
	}
	view.HasEvents = len(view.Events) > 0

	timeFormatTable := l.DateTime

	buildChart := func(id, titleKey, class string, series []chart.Series, axes []chart.Axis, thresholdsList []chart.Threshold, legend []batteryTrendLegend, summary string, rangesOf []history.TrendSeries, rowFormats []func(float64) string) batteryTrendChart {
		title := l.T(titleKey)
		out := batteryTrendChart{
			ID: id, Title: title, Summary: summary, Legend: legend,
			Source: "", HasSVG: true,
		}
		base := chart.Options{
			ID: id, Title: title, Description: summary, Class: class,
			Series: series, Axes: axes, Thresholds: thresholdsList,
			Bands: bands[idClassToKey(id)], Markers: markers[idClassToKey(id)],
			Start: from, End: to, FormatTime: timeFormatTable, EmptyText: l.T("history.chart.no_data"),
		}
		out.NarrowSVG, out.WideSVG = renderChartVariants(l, base)
		for si, rs := range rangesOf {
			format := rowFormats[si]
			for _, p := range rs.Points {
				row := batteryTrendRow{Time: timeFormatTable(p.At), at: p.At}
				if !p.Valid {
					row.Value = l.T("history.gap")
				} else {
					row.Value = format(p.Value)
					if p.Max > p.Min {
						row.Range = l.T("battery.trend.table.range_value",
							"min", format(p.Min),
							"max", format(p.Max))
					}
				}
				out.Rows = append(out.Rows, row)
			}
		}
		out.Rows = order.NewestFirst(out.Rows, func(r batteryTrendRow) time.Time { return r.at })
		return out
	}

	// SOC: BMS first, inverter fallback with a visible source note.
	socMetric := metric.BMSSOC
	socSource := "battery.trend.source.bms"
	if !trendHasValid(trend.Series[metric.BMSSOC]) {
		if trendHasValid(trend.Series[metric.InvBattSOC]) {
			socMetric = metric.InvBattSOC
			socSource = "battery.trend.source.inverter"
		} else {
			socMetric = ""
		}
	}
	if socMetric != "" {
		pts := trend.Series[socMetric].Points
		series := []chart.Series{{
			Label: l.T("battery.trend.soc.title"), Class: "soc", Points: trendPoints(pts, 1, 0),
		}}
		axes := []chart.Axis{{
			Label: l.T("battery.trend.axis.soc"), Format: func(v float64) string { return l.Number(v, 0) },
			Min: 0, Max: 100,
		}}
		summary := socSummary(l, pts, from, to)
		c := buildChart("battery-trend-soc", "battery.trend.soc.title", "battery", series, axes, nil, nil, summary,
			[]history.TrendSeries{trend.Series[socMetric]},
			[]func(float64) string{func(v float64) string { return l.Quantity(v, 0, "%") }})
		c.Source = l.T(socSource)
		view.Charts = append(view.Charts, c)
	}

	if trendHasValid(trend.Series[metric.BMSVoltage]) {
		pts := trend.Series[metric.BMSVoltage].Points
		series := []chart.Series{{
			Label: l.T("battery.trend.voltage.title"), Class: "voltage", Points: trendPoints(pts, 1, 0),
		}}
		axes := []chart.Axis{{
			Label:  l.T("battery.trend.axis.voltage"),
			Format: func(v float64) string { return l.Number(v, 1) },
		}}
		summary := voltageSummary(l, pts, from, to)
		view.Charts = append(view.Charts, buildChart("battery-trend-voltage", "battery.trend.voltage.title", "battery", series, axes, nil, nil, summary,
			[]history.TrendSeries{trend.Series[metric.BMSVoltage]},
			[]func(float64) string{func(v float64) string { return l.Quantity(v, 2, "V") }}))
	}

	currentSeries := trend.Series[metric.BMSCurrent]
	powerSeries := trend.Series[metric.BMSPower]
	hasCurrent := trendHasValid(currentSeries)
	hasPower := trendHasValid(powerSeries)
	if hasCurrent || hasPower {
		var series []chart.Series
		var axes []chart.Axis
		var legend []batteryTrendLegend
		var queried []history.TrendSeries
		var rowFormats []func(float64) string
		axisCurrent, axisPower := -1, -1
		if hasCurrent && hasPower {
			axes = []chart.Axis{
				{Label: l.T("battery.trend.axis.current"), Format: func(v float64) string { return l.Number(v, 1) }, Symmetric: true},
				{Label: l.T("battery.trend.axis.power"), Format: func(v float64) string { return l.Number(v, 0) }, Symmetric: true},
			}
			axisCurrent, axisPower = 0, 1
		} else if hasCurrent {
			axes = []chart.Axis{{Label: l.T("battery.trend.axis.current"), Format: func(v float64) string { return l.Number(v, 1) }, Symmetric: true}}
			axisCurrent = 0
		} else {
			axes = []chart.Axis{{Label: l.T("battery.trend.axis.power"), Format: func(v float64) string { return l.Number(v, 0) }, Symmetric: true}}
			axisPower = 0
		}
		if hasCurrent {
			fill := !hasPower
			series = append(series, chart.Series{
				Label: l.T("battery.trend.series.current"), Class: "current", Axis: axisCurrent,
				Points: trendPoints(currentSeries.Points, 1, 0), Fill: fill,
			})
			legend = append(legend, batteryTrendLegend{Label: l.T("battery.trend.series.current"), Class: "trend-swatch--current"})
			queried = append(queried, currentSeries)
			rowFormats = append(rowFormats, func(v float64) string { return l.Quantity(v, 1, "A") })
		}
		if hasPower {
			series = append(series, chart.Series{
				Label: l.T("battery.trend.series.power"), Class: "power", Axis: axisPower,
				Points: trendPoints(powerSeries.Points, 1, 0), Fill: true, Dash: "dashed",
			})
			legend = append(legend, batteryTrendLegend{Label: l.T("battery.trend.series.power"), Class: "trend-swatch--power trend-swatch--dashed"})
			queried = append(queried, powerSeries)
			rowFormats = append(rowFormats, func(v float64) string { return l.Power(v) })
		}
		legend = append(legend,
			batteryTrendLegend{Label: l.T("battery.trend.series.charge"), Class: "trend-swatch--charge"},
			batteryTrendLegend{Label: l.T("battery.trend.series.discharge"), Class: "trend-swatch--discharge"},
		)
		summary := powerSummary(l, currentSeries, powerSeries, hasCurrent, hasPower, from, to)
		view.Charts = append(view.Charts, buildChart("battery-trend-power", "battery.trend.power.title", "power", series, axes, nil, legend, summary, queried, rowFormats))
	}

	tempSpecs := []struct {
		id    metric.ID
		label string
		class string
		dash  string
	}{
		{metric.BMSTempMOSFET, "battery.temp.mosfet", "temp-mosfet", ""},
		{metric.BMSTempBalancer, "battery.temp.balancer", "temp-balancer", "dashed"},
		{metric.BMSTempPack1, "battery.temp.pack1", "temp-pack1", "dotted"},
		{metric.BMSTempPack2, "battery.temp.pack2", "temp-pack2", "dashdot"},
	}
	var tempSeries []chart.Series
	var tempQueried []history.TrendSeries
	var tempLegend []batteryTrendLegend
	for _, spec := range tempSpecs {
		rs := trend.Series[spec.id]
		if !trendHasValid(rs) {
			continue
		}
		tempSeries = append(tempSeries, chart.Series{
			Label: l.T(spec.label), Class: spec.class, Points: trendPoints(rs.Points, 1, 0), Dash: spec.dash,
		})
		tempQueried = append(tempQueried, rs)
		swatchClass := "trend-swatch--temp"
		if spec.dash != "" {
			swatchClass += " trend-swatch--" + spec.dash
		}
		tempLegend = append(tempLegend, batteryTrendLegend{Label: l.T(spec.label), Class: swatchClass})
	}
	if len(tempSeries) > 0 {
		limit := thresholds.BMSTempC
		th := chart.Threshold{
			Value: limit, Class: "danger",
			Label: l.Quantity(limit, 0, "°C"),
		}
		tempLegend = append(tempLegend, batteryTrendLegend{
			Label: l.T("battery.trend.limit.temp") + " " + l.Quantity(limit, 0, "°C"),
			Class: "trend-swatch--threshold",
		})
		axes := []chart.Axis{{
			Label:  l.T("battery.trend.axis.temp"),
			Format: func(v float64) string { return l.Number(v, 0) },
		}}
		summary := tempSummary(l, tempQueried, limit)
		tempFormats := make([]func(float64) string, len(tempQueried))
		for i := range tempFormats {
			tempFormats[i] = func(v float64) string { return l.Quantity(v, 1, "°C") }
		}
		view.Charts = append(view.Charts, buildChart("battery-trend-temp", "battery.trend.temp.title", "temp", tempSeries, axes, []chart.Threshold{th}, tempLegend, summary, tempQueried, tempFormats))
	}

	cellSeries := trend.Series[metric.BMSCellDelta]
	if trendHasValid(cellSeries) {
		limitMV := thresholds.CellDeltaV * 1000
		pts := trendSeriesScaled(cellSeries, 1000)
		series := []chart.Series{{Label: l.T("battery.trend.cells.title"), Class: "cells", Points: trendPoints(pts.Points, 1, 0)}}
		axes := []chart.Axis{{
			Label:  l.T("battery.trend.axis.cells"),
			Format: func(v float64) string { return l.Number(v, 0) },
		}}
		th := chart.Threshold{
			Value: limitMV, Class: "danger",
			Label: l.Quantity(limitMV, 0, "mV"),
		}
		legend := []batteryTrendLegend{{
			Label: l.T("battery.trend.limit.cells") + " " + l.Quantity(limitMV, 0, "mV"),
			Class: "trend-swatch--threshold",
		}}
		summary := cellsSummary(l, cellSeries, thresholds.CellDeltaV)
		view.Charts = append(view.Charts, buildChart("battery-trend-cells", "battery.trend.cells.title", "battery", series, axes, []chart.Threshold{th}, legend, summary,
			[]history.TrendSeries{pts},
			[]func(float64) string{func(v float64) string { return l.Quantity(v, 0, "mV") }}))
	}

	if health := buildTrendHealth(l, values, trend, rangeDuration(from, to), from, to); health != nil {
		view.Charts = append(view.Charts, *health)
	}
	return view, nil
}

func idClassToKey(id string) string {
	switch id {
	case "battery-trend-soc":
		return "soc"
	case "battery-trend-voltage":
		return "voltage"
	case "battery-trend-power":
		return "power"
	case "battery-trend-temp":
		return "temp"
	case "battery-trend-cells":
		return "cells"
	}
	return ""
}

func rangeDuration(from, to time.Time) time.Duration { return to.Sub(from) }

func trendHasValid(s history.TrendSeries) bool {
	for _, p := range s.Points {
		if p.Valid && !math.IsNaN(p.Value) && !math.IsInf(p.Value, 0) {
			return true
		}
	}
	return false
}

func trendPoints(points []history.TrendPoint, scale, offset float64) []chart.Point {
	out := make([]chart.Point, 0, len(points))
	for _, p := range points {
		pt := chart.Point{At: p.At, Valid: p.Valid}
		if p.Valid {
			pt.Value = p.Value*scale + offset
		}
		out = append(out, pt)
	}
	return out
}

func trendSeriesScaled(s history.TrendSeries, scale float64) history.TrendSeries {
	out := s
	out.Points = make([]history.TrendPoint, len(s.Points))
	for i, p := range s.Points {
		out.Points[i] = p
		if p.Valid {
			out.Points[i].Value *= scale
			out.Points[i].Min *= scale
			out.Points[i].Max *= scale
		}
	}
	return out
}

func validTrendPoints(points []history.TrendPoint) []history.TrendPoint {
	out := make([]history.TrendPoint, 0, len(points))
	for _, p := range points {
		if p.Valid && !math.IsNaN(p.Value) && !math.IsInf(p.Value, 0) {
			out = append(out, p)
		}
	}
	return out
}

func spanForPoints(valid []history.TrendPoint, from, to time.Time) time.Duration {
	if len(valid) >= 2 {
		if d := valid[len(valid)-1].At.Sub(valid[0].At); d > 0 {
			return d
		}
	}
	return to.Sub(from)
}

func directionOf(first, last, tolerance float64) int {
	diff := last - first
	if diff > tolerance {
		return 1
	}
	if diff < -tolerance {
		return -1
	}
	return 0
}

func socSummary(l i18n.Localizer, points []history.TrendPoint, from, to time.Time) string {
	valid := validTrendPoints(points)
	if len(valid) == 0 {
		return l.T("history.chart.no_data")
	}
	first, last := valid[0], valid[len(valid)-1]
	dur := spanForPoints(valid, from, to)
	duration := l.Duration(dur)
	fromText := l.Quantity(first.Value, 0, "%")
	toText := l.Quantity(last.Value, 0, "%")
	dir := directionOf(first.Value, last.Value, 0.5)
	if dir == 0 {
		return l.T("battery.trend.soc.flat", "value", fromText, "duration", duration)
	}
	hours := dur.Hours()
	rate := 0.0
	if hours > 0 {
		rate = math.Abs(last.Value-first.Value) / hours
	}
	rateText := l.Quantity(rate, 1, "%")
	if dir > 0 {
		return l.T("battery.trend.soc.up", "from", fromText, "to", toText, "duration", duration, "rate", rateText)
	}
	return l.T("battery.trend.soc.down", "from", fromText, "to", toText, "duration", duration, "rate", rateText)
}

func trendMinMax(valid []history.TrendPoint) (minV, maxV float64) {
	minV, maxV = math.Inf(1), math.Inf(-1)
	for _, p := range valid {
		mn, mx := p.Value, p.Value
		if p.Count > 0 || p.Min != 0 || p.Max != 0 {
			mn, mx = p.Min, p.Max
		}
		if mn < minV {
			minV = mn
		}
		if mx > maxV {
			maxV = mx
		}
	}
	return minV, maxV
}

func voltageSummary(l i18n.Localizer, points []history.TrendPoint, from, to time.Time) string {
	valid := validTrendPoints(points)
	if len(valid) == 0 {
		return l.T("history.chart.no_data")
	}
	first, last := valid[0], valid[len(valid)-1]
	minV, maxV := trendMinMax(valid)
	dur := spanForPoints(valid, from, to)
	duration := l.Duration(dur)
	fromText := l.Quantity(first.Value, 1, "V")
	toText := l.Quantity(last.Value, 1, "V")
	minText := l.Quantity(minV, 1, "V")
	maxText := l.Quantity(maxV, 1, "V")
	dir := directionOf(first.Value, last.Value, 0.05)
	switch dir {
	case 1:
		return l.T("battery.trend.voltage.up", "from", fromText, "to", toText, "duration", duration, "min", minText, "max", maxText)
	case -1:
		return l.T("battery.trend.voltage.down", "from", fromText, "to", toText, "duration", duration, "min", minText, "max", maxText)
	default:
		return l.T("battery.trend.voltage.flat", "value", fromText, "duration", duration, "min", minText, "max", maxText)
	}
}

func powerSummary(l i18n.Localizer, current, power history.TrendSeries, hasCurrent, hasPower bool, from, to time.Time) string {
	maxChargeCurrent, maxDischargeCurrent := 0.0, 0.0
	maxChargePower, maxDischargePower := 0.0, 0.0
	firstAt, lastAt := time.Time{}, time.Time{}
	consider := func(s history.TrendSeries) {
		for _, p := range validTrendPoints(s.Points) {
			if firstAt.IsZero() || p.At.Before(firstAt) {
				firstAt = p.At
			}
			if lastAt.IsZero() || p.At.After(lastAt) {
				lastAt = p.At
			}
		}
	}
	if hasCurrent {
		consider(current)
		for _, p := range validTrendPoints(current.Points) {
			if p.Value > maxChargeCurrent {
				maxChargeCurrent = p.Value
			}
			if -p.Value > maxDischargeCurrent {
				maxDischargeCurrent = -p.Value
			}
		}
	}
	if hasPower {
		consider(power)
		for _, p := range validTrendPoints(power.Points) {
			if p.Value > maxChargePower {
				maxChargePower = p.Value
			}
			if -p.Value > maxDischargePower {
				maxDischargePower = -p.Value
			}
		}
	}
	dur := to.Sub(from)
	if !firstAt.IsZero() && !lastAt.IsZero() && lastAt.After(firstAt) {
		dur = lastAt.Sub(firstAt)
	}
	duration := l.Duration(dur)
	if hasCurrent && hasPower {
		chargeAny := maxChargeCurrent > 0 || maxChargePower > 0
		dischargeAny := maxDischargeCurrent > 0 || maxDischargePower > 0
		chCurrent := l.Quantity(maxChargeCurrent, 1, "A")
		chPower := l.Power(maxChargePower)
		dcCurrent := l.Quantity(maxDischargeCurrent, 1, "A")
		dcPower := l.Power(maxDischargePower)
		switch {
		case chargeAny && dischargeAny:
			return l.T("battery.trend.power.both", "charge_current", chCurrent, "charge_power", chPower, "discharge_current", dcCurrent, "discharge_power", dcPower, "duration", duration)
		case chargeAny:
			return l.T("battery.trend.power.charge_only", "charge_current", chCurrent, "charge_power", chPower, "duration", duration)
		case dischargeAny:
			return l.T("battery.trend.power.discharge_only", "discharge_current", dcCurrent, "discharge_power", dcPower, "duration", duration)
		default:
			return l.T("battery.trend.power.zero", "duration", duration)
		}
	}
	if hasCurrent {
		charge, discharge := maxChargeCurrent, maxDischargeCurrent
		unit := func(v float64) string { return l.Quantity(v, 1, "A") }
		switch {
		case charge > 0 && discharge > 0:
			return l.T("battery.trend.power.single_both", "charge", unit(charge), "discharge", unit(discharge), "duration", duration)
		case charge > 0:
			return l.T("battery.trend.power.single_charge_only", "charge", unit(charge), "duration", duration)
		case discharge > 0:
			return l.T("battery.trend.power.single_discharge_only", "discharge", unit(discharge), "duration", duration)
		default:
			return l.T("battery.trend.power.single_zero", "duration", duration)
		}
	}
	charge, discharge := maxChargePower, maxDischargePower
	unit := func(v float64) string { return l.Power(v) }
	switch {
	case charge > 0 && discharge > 0:
		return l.T("battery.trend.power.single_both", "charge", unit(charge), "discharge", unit(discharge), "duration", duration)
	case charge > 0:
		return l.T("battery.trend.power.single_charge_only", "charge", unit(charge), "duration", duration)
	case discharge > 0:
		return l.T("battery.trend.power.single_discharge_only", "discharge", unit(discharge), "duration", duration)
	default:
		return l.T("battery.trend.power.single_zero", "duration", duration)
	}
}

func tempSummary(l i18n.Localizer, series []history.TrendSeries, limit float64) string {
	if len(series) == 0 {
		return l.T("history.chart.no_data")
	}
	maxV := math.Inf(-1)
	var maxAt time.Time
	for _, s := range series {
		for _, p := range validTrendPoints(s.Points) {
			v := p.Value
			at := p.At
			if p.Count > 0 || p.Min != 0 || p.Max != 0 {
				v = p.Max
				if !p.MaxAt.IsZero() {
					at = p.MaxAt
				}
			}
			if v > maxV {
				maxV = v
				maxAt = at
			}
		}
	}
	if math.IsInf(maxV, -1) {
		return l.T("history.chart.no_data")
	}
	tempText := l.Quantity(maxV, 0, "°C")
	limitText := l.Quantity(limit, 0, "°C")
	timeText := l.Time(maxAt)
	if maxV > limit {
		return l.T("battery.trend.temp.above", "temp", tempText, "time", timeText, "limit", limitText)
	}
	return l.T("battery.trend.temp.below", "temp", tempText, "time", timeText, "limit", limitText)
}

func cellsSummary(l i18n.Localizer, series history.TrendSeries, limitV float64) string {
	valid := validTrendPoints(series.Points)
	if len(valid) == 0 {
		return l.T("history.chart.no_data")
	}
	maxV := math.Inf(-1)
	var maxAt time.Time
	for _, p := range valid {
		v, at := p.Value, p.At
		if p.Count > 0 || p.Min != 0 || p.Max != 0 {
			v = p.Max
			if !p.MaxAt.IsZero() {
				at = p.MaxAt
			}
		}
		if v > maxV {
			maxV = v
			maxAt = at
		}
	}
	maxMV := maxV * 1000
	limitMV := limitV * 1000
	maxText := l.Quantity(maxMV, 0, "mV")
	limitText := l.Quantity(limitMV, 0, "mV")
	if maxV > limitV {
		return l.T("battery.trend.cells.imbalanced", "max", maxText, "time", l.Time(maxAt), "limit", limitText)
	}
	return l.T("battery.trend.cells.balanced", "max", maxText, "limit", limitText)
}

func buildTrendHealth(l i18n.Localizer, values map[metric.ID]float64, trend history.TrendResult, rangeDur time.Duration, from, to time.Time) *batteryTrendChart {
	sohSeries := trend.Series[metric.BMSSOH]
	cyclesSeries := trend.Series[metric.BMSCycles]
	currentSOH, hasCurrentSOH := values[metric.BMSSOH]
	currentCycles, hasCurrentCycles := values[metric.BMSCycles]
	solValid := validTrendPoints(sohSeries.Points)
	cycValid := validTrendPoints(cyclesSeries.Points)
	hasSOH := hasCurrentSOH || len(solValid) > 0
	hasCycles := hasCurrentCycles || len(cycValid) > 0
	if !hasSOH && !hasCycles {
		return nil
	}
	card := &batteryTrendChart{
		ID:    "battery-trend-health",
		Title: l.T("battery.trend.health.title"),
	}
	if hasSOH {
		val := currentSOH
		if !hasCurrentSOH && len(solValid) > 0 {
			val = solValid[len(solValid)-1].Value
		}
		child := buildHealthTrendItem(l, "battery-trend-soh", l.T("battery.soh"), sohSeries, rangeDur, from, to, 0.05,
			func(v float64) string { return l.Quantity(v, 0, "%") })
		if child != nil {
			card.Children = append(card.Children, *child)
		} else {
			card.Stats = append(card.Stats, batteryStatView{
				Label: l.T("battery.soh"), Value: l.Quantity(val, 0, "%"),
			})
		}
	}
	if hasCycles {
		val := currentCycles
		if !hasCurrentCycles && len(cycValid) > 0 {
			val = cycValid[len(cycValid)-1].Value
		}
		child := buildHealthTrendItem(l, "battery-trend-cycles", l.T("battery.cycles"), cyclesSeries, rangeDur, from, to, 0.5,
			func(v float64) string { return l.Number(v, 0) })
		if child != nil {
			card.Children = append(card.Children, *child)
		} else {
			card.Stats = append(card.Stats, batteryStatView{
				Label: l.T("battery.cycles"), Value: l.Number(val, 0),
			})
		}
	}
	return card
}

func buildHealthTrendItem(l i18n.Localizer, id, title string, series history.TrendSeries, rangeDur time.Duration, from, to time.Time, tolerance float64, format func(float64) string) *batteryTrendChart {
	valid := validTrendPoints(series.Points)
	if len(valid) == 0 {
		return nil
	}
	first, last := valid[0], valid[len(valid)-1]
	distinct := 1
	prev := first.Value
	for _, p := range valid[1:] {
		if math.Abs(p.Value-prev) > tolerance {
			distinct++
			prev = p.Value
		}
	}
	changed := distinct >= 2
	canTrend := rangeDur >= 7*24*time.Hour && distinct >= 2
	duration := l.Duration(rangeDur)
	prefix := "soh"
	if id == "battery-trend-cycles" {
		prefix = "cycles"
	}
	item := &batteryTrendChart{ID: id, Title: title}
	for _, p := range series.Points {
		row := batteryTrendRow{Time: l.DateTime(p.At), at: p.At}
		if !p.Valid {
			row.Value = l.T("history.gap")
		} else {
			row.Value = format(p.Value)
		}
		item.Rows = append(item.Rows, row)
	}
	item.Rows = order.NewestFirst(item.Rows, func(r batteryTrendRow) time.Time { return r.at })
	switch {
	case !changed:
		if prefix == "soh" {
			item.Summary = l.T("battery.trend.soh.flat", "value", format(first.Value), "duration", duration)
		} else {
			item.Summary = l.T("battery.trend.cycles.flat", "value", format(first.Value), "duration", duration)
		}
		return item
	case !canTrend:
		if prefix == "soh" {
			item.Summary = l.T("battery.trend.soh.changed", "from", format(first.Value), "to", format(last.Value), "duration", duration)
		} else {
			item.Summary = l.T("battery.trend.cycles.changed", "from", format(first.Value), "to", format(last.Value), "duration", duration)
		}
		return item
	}
	dir := directionOf(first.Value, last.Value, tolerance)
	switch {
	case prefix == "soh" && dir > 0:
		item.Summary = l.T("battery.trend.soh.up", "from", format(first.Value), "to", format(last.Value), "duration", duration)
	case prefix == "soh" && dir < 0:
		item.Summary = l.T("battery.trend.soh.down", "from", format(first.Value), "to", format(last.Value), "duration", duration)
	case prefix == "soh":
		item.Summary = l.T("battery.trend.soh.changed", "from", format(first.Value), "to", format(last.Value), "duration", duration)
	case dir > 0:
		item.Summary = l.T("battery.trend.cycles.up", "from", format(first.Value), "to", format(last.Value), "duration", duration)
	case dir < 0:
		item.Summary = l.T("battery.trend.cycles.down", "from", format(first.Value), "to", format(last.Value), "duration", duration)
	default:
		item.Summary = l.T("battery.trend.cycles.changed", "from", format(first.Value), "to", format(last.Value), "duration", duration)
	}
	class := "soh"
	axisLabel := l.T("battery.trend.axis.soh")
	if prefix == "cycles" {
		class = "cycles"
		axisLabel = l.T("battery.trend.axis.cycles")
	}
	axes := []chart.Axis{{
		Label: axisLabel, Format: func(v float64) string { return l.Number(v, 0) },
	}}
	base := chart.Options{
		ID: id, Title: title, Description: item.Summary, Class: "battery",
		Series: []chart.Series{{Label: title, Class: class, Points: trendPoints(series.Points, 1, 0)}},
		Axes:   axes, Start: from, End: to, FormatTime: l.DateTime,
		EmptyText: l.T("history.chart.no_data"),
	}
	item.NarrowSVG, item.WideSVG = renderChartVariants(l, base)
	item.HasSVG = true
	return item
}

func renderChartVariants(l i18n.Localizer, base chart.Options) (template.HTML, template.HTML) {
	wide := base
	wide.Variant = "wide"
	wide.TimeTicks = chartTimeTicks(l, base.Start, base.End, false)
	narrow := base
	narrow.Variant = "narrow"
	narrow.ID = base.ID + "-narrow"
	narrow.TimeTicks = chartTimeTicks(l, base.Start, base.End, true)
	narrowSVG := chart.Render(narrow)
	wideSVG := chart.Render(wide)
	return template.HTML(narrowSVG), template.HTML(wideSVG) //nolint:gosec // chart.Render escapes all text
}
