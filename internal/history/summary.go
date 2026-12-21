// Package history stores sampled readings and rolls them up into hourly and
// daily summaries, integrates energy from instantaneous power, applies
// retention, and answers range queries for the rest of the application.
package history

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/nugweb/vitawatt/internal/driver"
	"github.com/nugweb/vitawatt/internal/metric"
	"github.com/nugweb/vitawatt/internal/store"
)

// MetricStat summarizes one metric over a bucket.
type MetricStat struct {
	Count int     `json:"count"`
	Min   float64 `json:"min"`
	Max   float64 `json:"max"`
	Sum   float64 `json:"sum"`
	First float64 `json:"first"`
	Last  float64 `json:"last"`
}

// Avg returns the arithmetic mean, or 0 when the metric never appeared.
func (m MetricStat) Avg() float64 {
	if m.Count == 0 {
		return 0
	}
	return m.Sum / float64(m.Count)
}

// Energy is an integrated amount. Available is false when the driver did not
// provide the metrics needed to compute it; that is different from a measured 0.
type Energy struct {
	Available bool    `json:"available"`
	Wh        float64 `json:"wh"`
}

func energyOf(p *float64) Energy {
	if p == nil {
		return Energy{}
	}
	return Energy{Available: true, Wh: *p}
}

// Summary is one hourly or daily bucket.
type Summary struct {
	Start             time.Time                `json:"start"`
	Origin            driver.Origin            `json:"origin"`
	Samples           int                      `json:"samples"`
	Gaps              int                      `json:"gaps"`
	GridOutageSeconds float64                  `json:"grid_outage_seconds"`
	SOCMin            *float64                 `json:"soc_min,omitempty"`
	SOCMax            *float64                 `json:"soc_max,omitempty"`
	Production        Energy                   `json:"production"`
	Consumption       Energy                   `json:"consumption"`
	BatteryCharge     Energy                   `json:"battery_charge"`
	BatteryDischarge  Energy                   `json:"battery_discharge"`
	GridImport        Energy                   `json:"grid_import"`
	Metrics           map[metric.ID]MetricStat `json:"metrics"`
}

type summaryRow struct {
	Start             time.Time
	Origin            driver.Origin
	Samples           int
	Gaps              int
	GridOutageSeconds float64
	SOCMin            *float64
	SOCMax            *float64
	Production        *float64
	Consumption       *float64
	BatteryCharge     *float64
	BatteryDischarge  *float64
	GridImport        *float64
	Metrics           map[metric.ID]MetricStat
}

func (r summaryRow) summary() Summary {
	metrics := r.Metrics
	if metrics == nil {
		metrics = map[metric.ID]MetricStat{}
	}
	return Summary{
		Start:             r.Start,
		Origin:            r.Origin,
		Samples:           r.Samples,
		Gaps:              r.Gaps,
		GridOutageSeconds: r.GridOutageSeconds,
		SOCMin:            r.SOCMin,
		SOCMax:            r.SOCMax,
		Production:        energyOf(r.Production),
		Consumption:       energyOf(r.Consumption),
		BatteryCharge:     energyOf(r.BatteryCharge),
		BatteryDischarge:  energyOf(r.BatteryDischarge),
		GridImport:        energyOf(r.GridImport),
		Metrics:           metrics,
	}
}

const summaryRestColumns = `origin, samples, gaps, grid_outage_seconds, soc_min, soc_max,
	production_wh, consumption_wh, battery_charge_wh, battery_discharge_wh, grid_import_wh, metric_stats`

func nullFloat(p *float64) any {
	if p == nil {
		return nil
	}
	return *p
}

func floatPtr(n sql.NullFloat64) *float64 {
	if !n.Valid {
		return nil
	}
	v := n.Float64
	return &v
}

func decodeValues(raw string) (map[metric.ID]float64, error) {
	var v map[metric.ID]float64
	if err := json.Unmarshal([]byte(raw), &v); err != nil {
		return nil, fmt.Errorf("decode sample values: %w", err)
	}
	if v == nil {
		v = map[metric.ID]float64{}
	}
	return v, nil
}

func previousSamples(ctx context.Context, db *store.DB, origin driver.Origin, beforeMs int64) (map[metric.Source]sampleRow, error) {
	out := map[metric.Source]sampleRow{}
	for _, src := range []metric.Source{metric.Inverter, metric.BMS} {
		var (
			atMs int64
			raw  string
		)
		err := db.QueryRowContext(ctx,
			`SELECT at, payload FROM samples WHERE source = ? AND origin = ? AND at < ? ORDER BY at DESC LIMIT 1`,
			string(src), string(origin), beforeMs).Scan(&atMs, &raw)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("read previous %s sample: %w", src, err)
		}
		values, err := decodeValues(raw)
		if err != nil {
			return nil, err
		}
		out[src] = sampleRow{At: time.UnixMilli(atMs).UTC(), Source: src, Values: values}
	}
	return out, nil
}

// RollupHour computes and stores the hourly summary for one UTC hour from the
// detail samples. The previous sample before the hour seeds the first
// trapezoid so energy is continuous across the boundary.
func RollupHour(ctx context.Context, db *store.DB, hourStart time.Time, origin driver.Origin, interval time.Duration) error {
	start := hourStart.UTC().Truncate(time.Hour)
	endMs := start.Add(time.Hour).UnixMilli()
	rows, err := loadSamples(ctx, db, origin, start.UnixMilli(), endMs)
	if err != nil {
		return err
	}
	if len(rows) == 0 {
		return nil
	}
	prev, err := previousSamples(ctx, db, origin, start.UnixMilli())
	if err != nil {
		return err
	}

	stats := map[metric.ID]MetricStat{}
	for _, r := range rows {
		for id, v := range r.Values {
			if math.IsNaN(v) || math.IsInf(v, 0) {
				continue
			}
			st := stats[id]
			if st.Count == 0 {
				st = MetricStat{Count: 1, Min: v, Max: v, Sum: v, First: v, Last: v}
			} else {
				st.Count++
				st.Sum += v
				st.Min = math.Min(st.Min, v)
				st.Max = math.Max(st.Max, v)
				st.Last = v
			}
			stats[id] = st
		}
	}

	interval = normalizeInterval(interval)
	energies := integrateEnergies(rows, prev, interval)
	socMin, socMax := socRange(rows)
	row := summaryRow{
		Start:             start,
		Origin:            origin,
		Samples:           len(rows),
		Gaps:              countGaps(rows, prev, interval),
		GridOutageSeconds: gridOutageSeconds(rows, prev, interval),
		SOCMin:            socMin,
		SOCMax:            socMax,
		Production:        energies.production,
		Consumption:       energies.consumption,
		BatteryCharge:     energies.batteryCharge,
		BatteryDischarge:  energies.batteryDischarge,
		GridImport:        energies.gridImport,
		Metrics:           stats,
	}
	return upsertSummary(ctx, db, "hourly_summary", "hour_start", row)
}

// RollupDay combines the hourly summaries of one UTC day into the daily row.
// It reads summaries, not detail samples, so it keeps working after retention
// has removed old samples or when an hour had no data.
func RollupDay(ctx context.Context, db *store.DB, dayStart time.Time, origin driver.Origin) error {
	start := dayStart.UTC().Truncate(24 * time.Hour)
	startSec := start.Unix()
	endSec := start.Add(24 * time.Hour).Unix()
	rows, err := db.QueryContext(ctx,
		`SELECT hour_start AS start, `+summaryRestColumns+` FROM hourly_summary WHERE origin = ? AND hour_start >= ? AND hour_start < ? ORDER BY hour_start`,
		string(origin), startSec, endSec)
	if err != nil {
		return fmt.Errorf("read hourly summaries: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var hours []summaryRow
	for rows.Next() {
		r, err := scanSummary(rows)
		if err != nil {
			return err
		}
		hours = append(hours, r)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if len(hours) == 0 {
		return nil
	}

	out := summaryRow{Start: start, Origin: origin, Metrics: map[metric.ID]MetricStat{}}
	for _, h := range hours {
		out.Samples += h.Samples
		out.Gaps += h.Gaps
		out.GridOutageSeconds += h.GridOutageSeconds
		out.SOCMin = minPtr(out.SOCMin, h.SOCMin)
		out.SOCMax = maxPtr(out.SOCMax, h.SOCMax)
		out.Production = addEnergyPtr(out.Production, h.Production)
		out.Consumption = addEnergyPtr(out.Consumption, h.Consumption)
		out.BatteryCharge = addEnergyPtr(out.BatteryCharge, h.BatteryCharge)
		out.BatteryDischarge = addEnergyPtr(out.BatteryDischarge, h.BatteryDischarge)
		out.GridImport = addEnergyPtr(out.GridImport, h.GridImport)
		for id, st := range h.Metrics {
			cur, ok := out.Metrics[id]
			if !ok {
				out.Metrics[id] = st
				continue
			}
			cur.Count += st.Count
			cur.Sum += st.Sum
			cur.Min = math.Min(cur.Min, st.Min)
			cur.Max = math.Max(cur.Max, st.Max)
			cur.Last = st.Last
			out.Metrics[id] = cur
		}
	}
	return upsertSummary(ctx, db, "daily_summary", "day_start", out)
}

func minPtr(a, b *float64) *float64 {
	switch {
	case a == nil:
		return b
	case b == nil:
		return a
	case *a <= *b:
		return a
	default:
		return b
	}
}

func maxPtr(a, b *float64) *float64 {
	switch {
	case a == nil:
		return b
	case b == nil:
		return a
	case *a >= *b:
		return a
	default:
		return b
	}
}

func addEnergyPtr(a, b *float64) *float64 {
	if a == nil && b == nil {
		return nil
	}
	if a == nil {
		v := *b
		return &v
	}
	if b == nil {
		return a
	}
	v := *a + *b
	return &v
}

func upsertSummary(ctx context.Context, db *store.DB, table, startCol string, r summaryRow) error {
	raw, err := json.Marshal(r.Metrics)
	if err != nil {
		return fmt.Errorf("encode metric stats: %w", err)
	}
	_, err = db.ExecContext(ctx, `
		INSERT INTO `+table+` (`+startCol+`, origin, samples, gaps, grid_outage_seconds, soc_min, soc_max,
			production_wh, consumption_wh, battery_charge_wh, battery_discharge_wh, grid_import_wh, metric_stats)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(`+startCol+`, origin) DO UPDATE SET
			samples = excluded.samples,
			gaps = excluded.gaps,
			grid_outage_seconds = excluded.grid_outage_seconds,
			soc_min = excluded.soc_min,
			soc_max = excluded.soc_max,
			production_wh = excluded.production_wh,
			consumption_wh = excluded.consumption_wh,
			battery_charge_wh = excluded.battery_charge_wh,
			battery_discharge_wh = excluded.battery_discharge_wh,
			grid_import_wh = excluded.grid_import_wh,
			metric_stats = excluded.metric_stats`,
		r.Start.Unix(), string(r.Origin), r.Samples, r.Gaps, r.GridOutageSeconds,
		nullFloat(r.SOCMin), nullFloat(r.SOCMax),
		nullFloat(r.Production), nullFloat(r.Consumption),
		nullFloat(r.BatteryCharge), nullFloat(r.BatteryDischarge), nullFloat(r.GridImport),
		string(raw))
	if err != nil {
		return fmt.Errorf("write %s: %w", table, err)
	}
	return nil
}

type rowScanner interface {
	Scan(dest ...any) error
}

func scanSummary(sc rowScanner) (summaryRow, error) {
	var (
		startSec int64
		origin   string
		r        summaryRow
		socMin   sql.NullFloat64
		socMax   sql.NullFloat64
		prod     sql.NullFloat64
		cons     sql.NullFloat64
		charge   sql.NullFloat64
		disch    sql.NullFloat64
		grid     sql.NullFloat64
		statsRaw string
	)
	if err := sc.Scan(&startSec, &origin, &r.Samples, &r.Gaps, &r.GridOutageSeconds,
		&socMin, &socMax, &prod, &cons, &charge, &disch, &grid, &statsRaw); err != nil {
		return summaryRow{}, fmt.Errorf("scan summary: %w", err)
	}
	r.Start = time.Unix(startSec, 0).UTC()
	r.Origin = driver.Origin(origin)
	r.SOCMin, r.SOCMax = floatPtr(socMin), floatPtr(socMax)
	r.Production, r.Consumption = floatPtr(prod), floatPtr(cons)
	r.BatteryCharge, r.BatteryDischarge, r.GridImport = floatPtr(charge), floatPtr(disch), floatPtr(grid)
	if err := json.Unmarshal([]byte(statsRaw), &r.Metrics); err != nil {
		return summaryRow{}, fmt.Errorf("decode metric stats: %w", err)
	}
	if r.Metrics == nil {
		r.Metrics = map[metric.ID]MetricStat{}
	}
	return r, nil
}

func loadSamples(ctx context.Context, db *store.DB, origin driver.Origin, fromMs, toMs int64) ([]sampleRow, error) {
	rows, err := db.QueryContext(ctx,
		`SELECT at, source, payload FROM samples WHERE origin = ? AND at >= ? AND at < ? ORDER BY at, source`,
		string(origin), fromMs, toMs)
	if err != nil {
		return nil, fmt.Errorf("read samples: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []sampleRow
	for rows.Next() {
		var (
			atMs   int64
			source string
			raw    string
		)
		if err := rows.Scan(&atMs, &source, &raw); err != nil {
			return nil, err
		}
		values, err := decodeValues(raw)
		if err != nil {
			return nil, err
		}
		out = append(out, sampleRow{At: time.UnixMilli(atMs).UTC(), Source: metric.Source(source), Values: values})
	}
	return out, rows.Err()
}

// EnsureSummaries fills in any hourly or daily summary missing for buckets
// that have detail samples in the range. Existing summaries are left alone.
func EnsureSummaries(ctx context.Context, db *store.DB, from, to time.Time, origin driver.Origin, interval time.Duration) error {
	if !to.After(from) {
		return nil
	}
	from = from.UTC()
	to = to.UTC()
	rows, err := db.QueryContext(ctx,
		`SELECT DISTINCT (at / 3600000) * 3600000 FROM samples WHERE origin = ? AND at >= ? AND at < ? ORDER BY 1`,
		string(origin), from.UnixMilli(), to.UnixMilli())
	if err != nil {
		return fmt.Errorf("list sample hours: %w", err)
	}
	var hoursMs []int64
	for rows.Next() {
		var h int64
		if err := rows.Scan(&h); err != nil {
			_ = rows.Close()
			return err
		}
		hoursMs = append(hoursMs, h)
	}
	if err := rows.Close(); err != nil {
		return err
	}
	for _, hMs := range hoursMs {
		hSec := hMs / 1000
		exists, err := rowExists(ctx, db, "hourly_summary", "hour_start", hSec, origin)
		if err != nil {
			return err
		}
		if exists {
			continue
		}
		if err := RollupHour(ctx, db, time.UnixMilli(hMs), origin, interval); err != nil {
			return err
		}
	}

	fromSec := from.Truncate(time.Hour).Unix()
	toSec := to.Truncate(time.Hour).Add(time.Hour).Unix()
	dayRows, err := db.QueryContext(ctx,
		`SELECT DISTINCT (hour_start / 86400) * 86400 FROM hourly_summary WHERE origin = ? AND hour_start >= ? AND hour_start < ? ORDER BY 1`,
		string(origin), fromSec, toSec)
	if err != nil {
		return fmt.Errorf("list summary days: %w", err)
	}
	var days []int64
	for dayRows.Next() {
		var d int64
		if err := dayRows.Scan(&d); err != nil {
			_ = dayRows.Close()
			return err
		}
		days = append(days, d)
	}
	if err := dayRows.Close(); err != nil {
		return err
	}
	for _, d := range days {
		exists, err := rowExists(ctx, db, "daily_summary", "day_start", d, origin)
		if err != nil {
			return err
		}
		if exists {
			continue
		}
		if err := RollupDay(ctx, db, time.Unix(d, 0).UTC(), origin); err != nil {
			return err
		}
	}
	return nil
}

func rowExists(ctx context.Context, db *store.DB, table, col string, start int64, origin driver.Origin) (bool, error) {
	var one int
	err := db.QueryRowContext(ctx,
		`SELECT 1 FROM `+table+` WHERE `+col+` = ? AND origin = ?`, start, string(origin)).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("check %s: %w", table, err)
	}
	return true, nil
}

// HourlySummaries returns stored hourly summaries overlapping [from, to).
func HourlySummaries(ctx context.Context, db *store.DB, from, to time.Time, origin driver.Origin) ([]Summary, error) {
	return querySummaries(ctx, db, "hourly_summary", "hour_start", from, to, origin)
}

// DailySummaries returns stored daily summaries overlapping [from, to).
func DailySummaries(ctx context.Context, db *store.DB, from, to time.Time, origin driver.Origin) ([]Summary, error) {
	return querySummaries(ctx, db, "daily_summary", "day_start", from, to, origin)
}

func querySummaries(ctx context.Context, db *store.DB, table, col string, from, to time.Time, origin driver.Origin) ([]Summary, error) {
	rows, err := db.QueryContext(ctx,
		`SELECT `+col+` AS start, `+summaryRestColumns+` FROM `+table+` WHERE origin = ? AND `+col+` >= ? AND `+col+` < ? ORDER BY `+col,
		string(origin), from.UTC().Unix(), to.UTC().Unix())
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", table, err)
	}
	defer func() { _ = rows.Close() }()
	var out []Summary
	for rows.Next() {
		r, err := scanSummary(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r.summary())
	}
	return out, rows.Err()
}
