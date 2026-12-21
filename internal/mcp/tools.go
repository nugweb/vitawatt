package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/nugweb/vitawatt/internal/events"
	"github.com/nugweb/vitawatt/internal/history"
	"github.com/nugweb/vitawatt/internal/i18n"
	"github.com/nugweb/vitawatt/internal/metric"
	"github.com/nugweb/vitawatt/internal/status"
	"github.com/nugweb/vitawatt/internal/version"
)

const maxDailyRangeDays = 366

type energyOut struct {
	Available bool    `json:"available"`
	Wh        float64 `json:"wh"`
}

func energyOutOf(ev status.EnergyValue) energyOut {
	return energyOut{Available: ev.Available, Wh: ev.Wh}
}

func historyEnergyOut(ev history.Energy) energyOut {
	return energyOut{Available: ev.Available, Wh: ev.Wh}
}

func floatPtr(v float64, ok bool) *float64 {
	if !ok {
		return nil
	}
	c := v
	return &c
}

func valuePtr(vals map[metric.ID]float64, id metric.ID) *float64 {
	v, ok := vals[id]
	if !ok {
		return nil
	}
	c := v
	return &c
}

func boolPtr(v bool, ok bool) *bool {
	if !ok {
		return nil
	}
	c := v
	return &c
}

func (s *Server) currentReport(ctx context.Context) (status.Report, error) {
	var in status.Input
	if s.source != nil {
		snap, err := s.source.Snapshot(ctx)
		if err != nil {
			return status.Report{}, err
		}
		in = snap
	} else {
		snaps, err := history.Latest(ctx, s.db, s.origin)
		if err != nil {
			return status.Report{}, err
		}
		in.Values = map[metric.ID]float64{}
		for _, snap := range snaps {
			for id, v := range snap.Values {
				in.Values[id] = v
			}
		}
	}
	if in.Now.IsZero() {
		in.Now = s.clock.Now()
	}
	if s.source == nil {
		day := startOfDay(in.Now, s.location)
		totals, err := history.EnergyBetween(ctx, s.db, day, in.Now, s.origin, s.interval)
		if err != nil {
			return status.Report{}, err
		}
		in.Production = status.EnergyValue{Available: totals.Production.Available, Wh: totals.Production.Wh}
		in.Consumption = status.EnergyValue{Available: totals.Consumption.Available, Wh: totals.Consumption.Wh}
		in.GridImport = status.EnergyValue{Available: totals.GridImport.Available, Wh: totals.GridImport.Wh}
	}
	in.Demo = s.demo
	rep := status.Analyze(in)
	if rep.LastUpdate.IsZero() {
		if snaps, err := history.Latest(ctx, s.db, s.origin); err == nil {
			for _, snap := range snaps {
				if snap.At.After(rep.LastUpdate) {
					rep.LastUpdate = snap.At
				}
			}
		}
	}
	return rep, nil
}

func startOfDay(t time.Time, loc *time.Location) time.Time {
	t = t.In(loc)
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, loc)
}

func formatCondition(l i18n.Localizer, c status.Condition) string {
	args := make([]any, 0, len(c.Params)*2)
	for name, value := range c.Params {
		switch v := value.(type) {
		case time.Time:
			value = l.Time(v)
		case time.Duration:
			value = l.Duration(v)
		}
		args = append(args, name, value)
	}
	return l.T(c.Key, args...)
}

type currentStatusArgs struct {
	Lang string `json:"lang,omitempty" jsonschema:"optional language code for the summary text (en or id)"`
}

type currentStatusOutput struct {
	Summary           string             `json:"summary"`
	StatusCode        string             `json:"status_code"`
	StatusLevel       string             `json:"status_level"`
	GeneratedAt       string             `json:"generated_at"`
	UpdatedAt         string             `json:"updated_at,omitempty"`
	Stale             bool               `json:"stale"`
	StaleAgeSeconds   float64            `json:"stale_age_seconds,omitempty"`
	Disconnected      bool               `json:"disconnected"`
	Demo              bool               `json:"demo"`
	BatterySOC        *float64           `json:"battery_soc_percent,omitempty"`
	BatteryVoltage    *float64           `json:"battery_voltage_volt,omitempty"`
	PVPower           *float64           `json:"pv_power_watt,omitempty"`
	OutputPower       *float64           `json:"output_power_watt,omitempty"`
	GridPresent       *bool              `json:"grid_present,omitempty"`
	RuntimeSeconds    *int64             `json:"runtime_seconds,omitempty"`
	SolarSharePercent *float64           `json:"solar_share_percent,omitempty"`
	Production        energyOut          `json:"production"`
	Consumption       energyOut          `json:"consumption"`
	GridImport        energyOut          `json:"grid_import"`
	Values            map[string]float64 `json:"values"`
	Units             map[string]string  `json:"units"`
}

func (s *Server) registerTools(server *sdk.Server, tokenID int64) {
	sdk.AddTool(server, &sdk.Tool{Name: "get_current_status", Description: "Current system condition, machine values in base units, and an optional localized summary sentence."},
		func(ctx context.Context, _ *sdk.CallToolRequest, in currentStatusArgs) (*sdk.CallToolResult, currentStatusOutput, error) {
			s.recordToolCall(ctx, tokenID, "get_current_status")
			rep, err := s.currentReport(ctx)
			if err != nil {
				return nil, currentStatusOutput{}, err
			}
			l := s.localizer(in.Lang)
			values := map[string]float64{}
			units := map[string]string{}
			for id, v := range rep.Values {
				values[string(id)] = v
				if def, ok := metric.Lookup(id); ok && def.Unit != "" {
					units[string(id)] = string(def.Unit)
				}
			}
			soc, socOK := rep.Value(metric.BMSSOC)
			if !socOK {
				soc, socOK = rep.Value(metric.InvBattSOC)
			}
			out := currentStatusOutput{
				Summary:           formatCondition(l, rep.Condition),
				StatusCode:        rep.Condition.Key,
				StatusLevel:       string(rep.Condition.Level),
				GeneratedAt:       rep.Now.UTC().Format(time.RFC3339),
				Stale:             rep.Stale,
				StaleAgeSeconds:   rep.StaleAge.Seconds(),
				Disconnected:      rep.Disconnected,
				Demo:              rep.Demo,
				BatterySOC:        floatPtr(soc, socOK),
				GridPresent:       boolPtr(rep.GridPresent, rep.GridPresentKnown),
				SolarSharePercent: floatPtr(rep.SolarSharePercent, rep.SolarShareKnown),
				Production:        energyOutOf(rep.Production),
				Consumption:       energyOutOf(rep.Consumption),
				GridImport:        energyOutOf(rep.GridImport),
				Values:            values,
				Units:             units,
			}
			if !rep.LastUpdate.IsZero() {
				out.UpdatedAt = rep.LastUpdate.UTC().Format(time.RFC3339)
			}
			if v, ok := rep.Value(metric.BMSVoltage); ok {
				out.BatteryVoltage = &v
			}
			if v, ok := rep.Value(metric.PVPower); ok {
				out.PVPower = &v
			}
			if v, ok := rep.Value(metric.OutputPower); ok {
				out.OutputPower = &v
			}
			if rep.RuntimeKnown {
				secs := int64(math.Round(rep.Runtime.Seconds()))
				out.RuntimeSeconds = &secs
			}
			return nil, out, nil
		})

	sdk.AddTool(server, &sdk.Tool{Name: "get_history", Description: "Read one metric over a time range, using automatic, detail, hourly, or daily resolution."},
		func(ctx context.Context, _ *sdk.CallToolRequest, in historyArgs) (*sdk.CallToolResult, historyOutput, error) {
			s.recordToolCall(ctx, tokenID, "get_history")
			return s.toolHistory(ctx, in)
		})

	sdk.AddTool(server, &sdk.Tool{Name: "get_daily_summary", Description: "Read stored daily summary rows for one day or an inclusive date range."},
		func(ctx context.Context, _ *sdk.CallToolRequest, in dailySummaryArgs) (*sdk.CallToolResult, dailySummaryOutput, error) {
			s.recordToolCall(ctx, tokenID, "get_daily_summary")
			return s.toolDailySummary(ctx, in)
		})

	sdk.AddTool(server, &sdk.Tool{Name: "get_events", Description: "Read recorded events in a time range with optional level filtering."},
		func(ctx context.Context, _ *sdk.CallToolRequest, in eventsArgs) (*sdk.CallToolResult, eventsOutput, error) {
			s.recordToolCall(ctx, tokenID, "get_events")
			return s.toolEvents(ctx, in)
		})

	sdk.AddTool(server, &sdk.Tool{Name: "get_battery_cells", Description: "Read per-cell voltages, cell spread, temperature, health, MOSFET state, balancing, and alarms."},
		func(ctx context.Context, _ *sdk.CallToolRequest, in batteryArgs) (*sdk.CallToolResult, batteryOutput, error) {
			s.recordToolCall(ctx, tokenID, "get_battery_cells")
			return s.toolBattery(ctx, in)
		})

	sdk.AddTool(server, &sdk.Tool{Name: "get_device_settings", Description: "Read configured device records and non-secret connection parameters."},
		func(ctx context.Context, _ *sdk.CallToolRequest, in deviceSettingsArgs) (*sdk.CallToolResult, deviceSettingsOutput, error) {
			s.recordToolCall(ctx, tokenID, "get_device_settings")
			return s.toolDeviceSettings(ctx, in)
		})

	sdk.AddTool(server, &sdk.Tool{Name: "get_system_info", Description: "Read VitaWatt version, configured devices, driver support status, demo mode, and the last data time."},
		func(ctx context.Context, _ *sdk.CallToolRequest, in systemInfoArgs) (*sdk.CallToolResult, systemInfoOutput, error) {
			s.recordToolCall(ctx, tokenID, "get_system_info")
			return s.toolSystemInfo(ctx, in)
		})
}

type historyArgs struct {
	Metric     string `json:"metric" jsonschema:"metric ID such as pv.power or bms.soc"`
	From       string `json:"from,omitempty" jsonschema:"start as RFC3339 or YYYY-MM-DD; default 24 hours ago"`
	To         string `json:"to,omitempty" jsonschema:"end as RFC3339 or YYYY-MM-DD; default now"`
	Resolution string `json:"resolution,omitempty" jsonschema:"auto, detail, hourly, or daily"`
	Lang       string `json:"lang,omitempty" jsonschema:"optional summary language (en or id)"`
}

type historyPointOut struct {
	At    string  `json:"at"`
	Value float64 `json:"value"`
	Min   float64 `json:"min,omitempty"`
	Max   float64 `json:"max,omitempty"`
	Count int     `json:"count,omitempty"`
}

type historyOutput struct {
	Summary    string            `json:"summary"`
	Metric     string            `json:"metric"`
	Unit       string            `json:"unit,omitempty"`
	Resolution string            `json:"resolution"`
	From       string            `json:"from"`
	To         string            `json:"to"`
	Points     []historyPointOut `json:"points"`
	Gaps       int               `json:"gaps"`
}

func (s *Server) parseTimeArg(raw string, endOfDay bool) (time.Time, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return time.Time{}, nil
	}
	if t, err := time.Parse(time.RFC3339, raw); err == nil {
		return t, nil
	}
	t, err := time.ParseInLocation("2006-01-02", raw, s.location)
	if err != nil {
		return time.Time{}, fmt.Errorf("invalid time %q; use RFC3339 or YYYY-MM-DD", raw)
	}
	if endOfDay {
		return t.AddDate(0, 0, 1), nil
	}
	return t, nil
}

func (s *Server) toolHistory(ctx context.Context, in historyArgs) (*sdk.CallToolResult, historyOutput, error) {
	now := s.clock.Now()
	from, err := s.parseTimeArg(in.From, false)
	if err != nil {
		return nil, historyOutput{}, err
	}
	to, err := s.parseTimeArg(in.To, true)
	if err != nil {
		return nil, historyOutput{}, err
	}
	if from.IsZero() {
		from = now.Add(-24 * time.Hour)
	}
	if to.IsZero() {
		to = now
	}
	res, err := history.History(ctx, s.db, history.HistoryOptions{
		Metric: metric.ID(in.Metric), From: from, To: to,
		Resolution: history.Resolution(strings.ToLower(strings.TrimSpace(in.Resolution))),
		Origin:     s.origin, Interval: s.interval,
	})
	if err != nil {
		return nil, historyOutput{}, err
	}
	l := s.localizer(in.Lang)
	out := historyOutput{
		Summary: l.T("mcp.summary.history", "count", len(res.Points), "metric", res.Metric),
		Metric:  string(res.Metric), Resolution: string(res.Resolution),
		From: res.From.UTC().Format(time.RFC3339), To: res.To.UTC().Format(time.RFC3339),
		Points: make([]historyPointOut, 0, len(res.Points)), Gaps: res.Gaps,
	}
	if def, ok := metric.Lookup(res.Metric); ok {
		out.Unit = string(def.Unit)
	}
	for _, p := range res.Points {
		out.Points = append(out.Points, historyPointOut{
			At: p.At.UTC().Format(time.RFC3339), Value: p.Value, Min: p.Min, Max: p.Max, Count: p.Count,
		})
	}
	return nil, out, nil
}

type dailySummaryArgs struct {
	From string `json:"from,omitempty" jsonschema:"start date YYYY-MM-DD; default today"`
	To   string `json:"to,omitempty" jsonschema:"end date YYYY-MM-DD inclusive; default same as from"`
	Lang string `json:"lang,omitempty" jsonschema:"optional summary language (en or id)"`
}

type metricStatOut struct {
	Count int     `json:"count"`
	Min   float64 `json:"min"`
	Max   float64 `json:"max"`
	Sum   float64 `json:"sum"`
	First float64 `json:"first"`
	Last  float64 `json:"last"`
}

type dailySummaryRowOut struct {
	Date              string                   `json:"date"`
	Origin            string                   `json:"origin"`
	Samples           int                      `json:"samples"`
	Gaps              int                      `json:"gaps"`
	GridOutageSeconds float64                  `json:"grid_outage_seconds"`
	SOCMin            *float64                 `json:"soc_min,omitempty"`
	SOCMax            *float64                 `json:"soc_max,omitempty"`
	Production        energyOut                `json:"production"`
	Consumption       energyOut                `json:"consumption"`
	BatteryCharge     energyOut                `json:"battery_charge"`
	BatteryDischarge  energyOut                `json:"battery_discharge"`
	GridImport        energyOut                `json:"grid_import"`
	Metrics           map[string]metricStatOut `json:"metrics,omitempty"`
}

type dailySummaryOutput struct {
	Summary string               `json:"summary"`
	From    string               `json:"from"`
	To      string               `json:"to"`
	Days    []dailySummaryRowOut `json:"days"`
}

func parseUTCDate(raw string) (time.Time, error) {
	t, err := time.Parse("2006-01-02", strings.TrimSpace(raw))
	if err != nil {
		return time.Time{}, fmt.Errorf("invalid date %q; use YYYY-MM-DD", raw)
	}
	return t, nil
}

func (s *Server) toolDailySummary(ctx context.Context, in dailySummaryArgs) (*sdk.CallToolResult, dailySummaryOutput, error) {
	now := s.clock.Now()
	fromRaw := strings.TrimSpace(in.From)
	if fromRaw == "" {
		fromRaw = now.In(s.location).Format("2006-01-02")
	}
	toRaw := strings.TrimSpace(in.To)
	if toRaw == "" {
		toRaw = fromRaw
	}
	from, err := parseUTCDate(fromRaw)
	if err != nil {
		return nil, dailySummaryOutput{}, err
	}
	to, err := parseUTCDate(toRaw)
	if err != nil {
		return nil, dailySummaryOutput{}, err
	}
	if to.Before(from) {
		return nil, dailySummaryOutput{}, errors.New("mcp: to date must not be before from date")
	}
	if to.Sub(from) > maxDailyRangeDays*24*time.Hour {
		return nil, dailySummaryOutput{}, fmt.Errorf("mcp: daily summary range exceeds %d days", maxDailyRangeDays)
	}
	toExclusive := to.AddDate(0, 0, 1)
	rows, err := history.DailySummaries(ctx, s.db, from, toExclusive, s.origin)
	if err != nil {
		return nil, dailySummaryOutput{}, err
	}
	l := s.localizer(in.Lang)
	out := dailySummaryOutput{
		Summary: l.T("mcp.summary.daily", "count", len(rows)),
		From:    from.Format("2006-01-02"), To: to.Format("2006-01-02"),
		Days: make([]dailySummaryRowOut, 0, len(rows)),
	}
	for _, row := range rows {
		d := dailySummaryRowOut{
			Date: row.Start.UTC().Format("2006-01-02"), Origin: string(row.Origin),
			Samples: row.Samples, Gaps: row.Gaps, GridOutageSeconds: row.GridOutageSeconds,
			SOCMin: row.SOCMin, SOCMax: row.SOCMax,
			Production: historyEnergyOut(row.Production), Consumption: historyEnergyOut(row.Consumption),
			BatteryCharge: historyEnergyOut(row.BatteryCharge), BatteryDischarge: historyEnergyOut(row.BatteryDischarge),
			GridImport: historyEnergyOut(row.GridImport),
		}
		if len(row.Metrics) > 0 {
			d.Metrics = map[string]metricStatOut{}
			for id, st := range row.Metrics {
				d.Metrics[string(id)] = metricStatOut{Count: st.Count, Min: st.Min, Max: st.Max, Sum: st.Sum, First: st.First, Last: st.Last}
			}
		}
		out.Days = append(out.Days, d)
	}
	return nil, out, nil
}

type eventsArgs struct {
	From  string `json:"from,omitempty" jsonschema:"start as RFC3339 or YYYY-MM-DD"`
	To    string `json:"to,omitempty" jsonschema:"end as RFC3339 or YYYY-MM-DD inclusive"`
	Level string `json:"level,omitempty" jsonschema:"info, warning, or danger"`
	Limit int    `json:"limit,omitempty" jsonschema:"maximum rows, default 50 and at most 500"`
	Lang  string `json:"lang,omitempty" jsonschema:"optional summary language (en or id)"`
}

type eventOut struct {
	Time            string         `json:"time"`
	EndedAt         string         `json:"ended_at,omitempty"`
	Code            string         `json:"code"`
	Level           string         `json:"level"`
	Ongoing         bool           `json:"ongoing"`
	DurationSeconds float64        `json:"duration_seconds"`
	Device          string         `json:"device,omitempty"`
	Params          map[string]any `json:"params,omitempty"`
	Sentence        string         `json:"sentence"`
}

type eventsOutput struct {
	Summary string     `json:"summary"`
	Events  []eventOut `json:"events"`
}

func (s *Server) toolEvents(ctx context.Context, in eventsArgs) (*sdk.CallToolResult, eventsOutput, error) {
	from, err := s.parseTimeArg(in.From, false)
	if err != nil {
		return nil, eventsOutput{}, err
	}
	to, err := s.parseTimeArg(in.To, true)
	if err != nil {
		return nil, eventsOutput{}, err
	}
	level := events.Level(strings.ToLower(strings.TrimSpace(in.Level)))
	if level != "" && !level.Valid() {
		return nil, eventsOutput{}, fmt.Errorf("mcp: unknown event level %q", in.Level)
	}
	limit := in.Limit
	if limit <= 0 {
		limit = 50
	}
	if limit > 500 {
		limit = 500
	}
	rows, err := events.List(ctx, s.db, events.Filter{From: from, To: to, Level: level, Limit: limit})
	if err != nil {
		return nil, eventsOutput{}, err
	}
	l := s.localizer(in.Lang)
	out := eventsOutput{
		Summary: l.T("mcp.summary.events", "count", len(rows)),
		Events:  make([]eventOut, 0, len(rows)),
	}
	for _, ev := range rows {
		e := eventOut{
			Time: ev.StartedAt.UTC().Format(time.RFC3339), Code: ev.Code, Level: string(ev.Level),
			Ongoing: ev.Ongoing(), DurationSeconds: ev.Duration().Seconds(),
			Device: ev.Device, Params: ev.Params, Sentence: events.Sentence(l, ev),
		}
		if !ev.EndedAt.IsZero() {
			e.EndedAt = ev.EndedAt.UTC().Format(time.RFC3339)
		}
		out.Events = append(out.Events, e)
	}
	return nil, out, nil
}

type batteryArgs struct {
	Lang string `json:"lang,omitempty" jsonschema:"optional summary language (en or id)"`
}

type cellOut struct {
	Number  int     `json:"number"`
	Voltage float64 `json:"voltage_volt"`
}

type batteryOutput struct {
	Summary         string             `json:"summary"`
	SOCPercent      *float64           `json:"soc_percent,omitempty"`
	SOHPercent      *float64           `json:"soh_percent,omitempty"`
	VoltageVolt     *float64           `json:"voltage_volt,omitempty"`
	CurrentAmpere   *float64           `json:"current_ampere,omitempty"`
	PowerWatt       *float64           `json:"power_watt,omitempty"`
	RemainingAh     *float64           `json:"remaining_ah,omitempty"`
	CapacityAh      *float64           `json:"capacity_ah,omitempty"`
	Cycles          *float64           `json:"cycles,omitempty"`
	CellCount       int                `json:"cell_count"`
	CellMinVolt     *float64           `json:"cell_min_volt,omitempty"`
	CellMaxVolt     *float64           `json:"cell_max_volt,omitempty"`
	CellDeltaVolt   *float64           `json:"cell_delta_volt,omitempty"`
	Cells           []cellOut          `json:"cells"`
	TemperaturesC   map[string]float64 `json:"temperatures_c,omitempty"`
	ChargeMOSFET    *bool              `json:"charge_mosfet,omitempty"`
	DischargeMOSFET *bool              `json:"discharge_mosfet,omitempty"`
	Balancing       *bool              `json:"balancing,omitempty"`
	AlarmsBitmask   int                `json:"alarms_bitmask"`
}

func (s *Server) toolBattery(ctx context.Context, in batteryArgs) (*sdk.CallToolResult, batteryOutput, error) {
	rep, err := s.currentReport(ctx)
	if err != nil {
		return nil, batteryOutput{}, err
	}
	vals := rep.Values
	l := s.localizer(in.Lang)
	out := batteryOutput{Cells: []cellOut{}, TemperaturesC: map[string]float64{}}
	var cells []cellOut
	for id, val := range vals {
		if n, ok := metric.CellNumber(id); ok {
			cells = append(cells, cellOut{Number: n, Voltage: val})
		}
	}
	sort.Slice(cells, func(i, j int) bool { return cells[i].Number < cells[j].Number })
	out.Cells = cells
	out.CellCount = len(cells)
	soc, socOK := vals[metric.BMSSOC]
	if !socOK {
		soc, socOK = vals[metric.InvBattSOC]
	}
	out.SOCPercent = floatPtr(soc, socOK)
	out.SOHPercent = valuePtr(vals, metric.BMSSOH)
	out.VoltageVolt = valuePtr(vals, metric.BMSVoltage)
	out.CurrentAmpere = valuePtr(vals, metric.BMSCurrent)
	out.PowerWatt = valuePtr(vals, metric.BMSPower)
	out.RemainingAh = valuePtr(vals, metric.BMSRemainingAh)
	out.CapacityAh = valuePtr(vals, metric.BMSCapacityAh)
	out.Cycles = valuePtr(vals, metric.BMSCycles)
	out.CellMinVolt = valuePtr(vals, metric.BMSCellMin)
	out.CellMaxVolt = valuePtr(vals, metric.BMSCellMax)
	if v, ok := vals[metric.BMSCellDelta]; ok {
		out.CellDeltaVolt = &v
	}
	for name, id := range map[string]metric.ID{
		"mosfet": metric.BMSTempMOSFET, "balancer": metric.BMSTempBalancer,
		"pack1": metric.BMSTempPack1, "pack2": metric.BMSTempPack2, "inverter": metric.InvTemperature,
	} {
		if v, ok := vals[id]; ok {
			out.TemperaturesC[name] = v
		}
	}
	if len(out.TemperaturesC) == 0 {
		out.TemperaturesC = nil
	}
	if v, ok := vals[metric.BMSChargeMOSFET]; ok {
		on := v != 0
		out.ChargeMOSFET = &on
	}
	if v, ok := vals[metric.BMSDischMOSFET]; ok {
		on := v != 0
		out.DischargeMOSFET = &on
	}
	if v, ok := vals[metric.BMSBalancing]; ok {
		on := v != 0
		out.Balancing = &on
	}
	if v, ok := vals[metric.BMSAlarms]; ok {
		out.AlarmsBitmask = int(math.Round(v))
	}
	socText := l.T("mcp.value.unavailable")
	if socOK {
		socText = l.Quantity(soc, 0, "%")
	}
	out.Summary = l.T("mcp.summary.battery", "soc", socText, "cells", len(cells))
	return nil, out, nil
}

type deviceSettingsArgs struct {
	Lang string `json:"lang,omitempty" jsonschema:"optional summary language (en or id)"`
}

type storedDeviceOut struct {
	ID        string            `json:"id"`
	Name      string            `json:"name"`
	Kind      string            `json:"kind"`
	Driver    string            `json:"driver"`
	Params    map[string]string `json:"params"`
	CreatedAt string            `json:"created_at"`
	UpdatedAt string            `json:"updated_at"`
}

type deviceSettingsOutput struct {
	Summary string            `json:"summary"`
	Devices []storedDeviceOut `json:"devices"`
}

func (s *Server) readDevices(ctx context.Context) ([]storedDeviceOut, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, name, kind, driver, params, created_at, updated_at
		FROM devices ORDER BY kind, name, id`)
	if err != nil {
		return nil, fmt.Errorf("mcp: list devices: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []storedDeviceOut
	for rows.Next() {
		var (
			d      storedDeviceOut
			params string
		)
		if err := rows.Scan(&d.ID, &d.Name, &d.Kind, &d.Driver, &params, &d.CreatedAt, &d.UpdatedAt); err != nil {
			return nil, err
		}
		d.Params = map[string]string{}
		if params != "" {
			if err := json.Unmarshal([]byte(params), &d.Params); err != nil {
				return nil, fmt.Errorf("mcp: decode device params: %w", err)
			}
		}
		out = append(out, d)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

func (s *Server) toolDeviceSettings(ctx context.Context, in deviceSettingsArgs) (*sdk.CallToolResult, deviceSettingsOutput, error) {
	devices, err := s.readDevices(ctx)
	if err != nil {
		return nil, deviceSettingsOutput{}, err
	}
	if devices == nil {
		devices = []storedDeviceOut{}
	}
	l := s.localizer(in.Lang)
	return nil, deviceSettingsOutput{
		Summary: l.T("mcp.summary.device_settings", "count", len(devices)),
		Devices: devices,
	}, nil
}

type systemInfoArgs struct {
	Lang string `json:"lang,omitempty" jsonschema:"optional summary language (en or id)"`
}

type driverStatusOut struct {
	Name    string `json:"name"`
	Kind    string `json:"kind"`
	Support string `json:"support"`
}

type systemDeviceOut struct {
	ID            string `json:"id"`
	Name          string `json:"name"`
	Kind          string `json:"kind"`
	Driver        string `json:"driver"`
	DriverSupport string `json:"driver_support"`
}

type systemInfoOutput struct {
	Summary    string            `json:"summary"`
	Version    string            `json:"version"`
	Commit     string            `json:"commit,omitempty"`
	Demo       bool              `json:"demo"`
	MCPEnabled bool              `json:"mcp_enabled"`
	LastDataAt string            `json:"last_data_at,omitempty"`
	Devices    []systemDeviceOut `json:"devices"`
	Drivers    []driverStatusOut `json:"drivers"`
}

var builtinDriverStatuses = []driverStatusOut{
	{Name: "ant-ble", Kind: "bms", Support: "experimental"},
	{Name: "pi30", Kind: "inverter", Support: "experimental"},
	{Name: "simulator", Kind: "inverter", Support: "verified"},
	{Name: "simulator-bms", Kind: "bms", Support: "verified"},
}

func (s *Server) toolSystemInfo(ctx context.Context, in systemInfoArgs) (*sdk.CallToolResult, systemInfoOutput, error) {
	devices, err := s.readDevices(ctx)
	if err != nil {
		return nil, systemInfoOutput{}, err
	}
	support := map[string]string{}
	for _, d := range builtinDriverStatuses {
		support[d.Name] = d.Support
	}
	info := version.Get()
	out := systemInfoOutput{
		Version: info.Version, Commit: info.Commit,
		Demo: s.demo, MCPEnabled: Enabled(ctx, s.db),
		Devices: make([]systemDeviceOut, 0, len(devices)),
		Drivers: append([]driverStatusOut(nil), builtinDriverStatuses...),
	}
	for _, d := range devices {
		sup := support[d.Driver]
		if sup == "" {
			sup = "unknown"
		}
		out.Devices = append(out.Devices, systemDeviceOut{
			ID: d.ID, Name: d.Name, Kind: d.Kind, Driver: d.Driver, DriverSupport: sup,
		})
	}
	if rep, rerr := s.currentReport(ctx); rerr == nil && !rep.LastUpdate.IsZero() {
		out.LastDataAt = rep.LastUpdate.UTC().Format(time.RFC3339)
	}
	l := s.localizer(in.Lang)
	demoText := l.T("mcp.value.no")
	if s.demo {
		demoText = l.T("mcp.value.yes")
	}
	out.Summary = l.T("mcp.summary.system_info", "version", info.Version, "demo", demoText)
	return nil, out, nil
}
