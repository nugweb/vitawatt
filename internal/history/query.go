package history

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"time"

	"github.com/nugweb/vitawatt/internal/driver"
	"github.com/nugweb/vitawatt/internal/metric"
	"github.com/nugweb/vitawatt/internal/store"
)

// Query limits keep responses small enough for the web layer and for MCP.
const (
	MaxResultPoints = 5000
	MaxRange        = 3 * 365 * 24 * time.Hour
)

// Resolution selects how a history query is answered.
type Resolution string

const (
	ResolutionAuto   Resolution = "auto"
	ResolutionDetail Resolution = "detail"
	ResolutionHourly Resolution = "hourly"
	ResolutionDaily  Resolution = "daily"
)

// ReadingSnapshot is the newest stored reading of one source.
type ReadingSnapshot struct {
	At     time.Time
	Source metric.Source
	Origin driver.Origin
	Values map[metric.ID]float64
}

// Latest returns the most recent stored reading for each source that has data.
func Latest(ctx context.Context, db *store.DB, origin driver.Origin) ([]ReadingSnapshot, error) {
	origin, err := databaseOrigin(ctx, db, origin)
	if err != nil {
		return nil, err
	}
	var out []ReadingSnapshot
	for _, src := range []metric.Source{metric.Inverter, metric.BMS} {
		var (
			atMs int64
			orig string
			raw  string
		)
		err := db.QueryRowContext(ctx,
			`SELECT at, origin, payload FROM samples WHERE source = ? AND origin = ? ORDER BY at DESC LIMIT 1`,
			string(src), string(origin)).Scan(&atMs, &orig, &raw)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("history: read latest %s: %w", src, err)
		}
		values, err := decodeValues(raw)
		if err != nil {
			return nil, err
		}
		out = append(out, ReadingSnapshot{
			At:     time.UnixMilli(atMs).UTC(),
			Source: src,
			Origin: driver.Origin(orig),
			Values: values,
		})
	}
	return out, nil
}

// HistoryOptions selects one metric over a time range.
type HistoryOptions struct {
	Metric     metric.ID
	From, To   time.Time
	Resolution Resolution // empty means ResolutionAuto
	Origin     driver.Origin
	Interval   time.Duration // nominal sample interval; default 5s
}

// Point is one value in a history series.
type Point struct {
	At    time.Time `json:"at"`
	Value float64   `json:"value"`
	Min   float64   `json:"min,omitempty"`
	Max   float64   `json:"max,omitempty"`
	Count int       `json:"count,omitempty"`
}

// HistoryResult is the selected series plus any gaps recorded in its buckets.
type HistoryResult struct {
	Metric     metric.ID  `json:"metric"`
	Resolution Resolution `json:"resolution"`
	From       time.Time  `json:"from"`
	To         time.Time  `json:"to"`
	Points     []Point    `json:"points"`
	Gaps       int        `json:"gaps"`
}

// History answers a metric range query, picking detail samples or hourly/daily
// summaries when Resolution is auto. It rejects ranges or requested
// resolutions that would return more than MaxResultPoints or span more than
// MaxRange.
func History(ctx context.Context, db *store.DB, opt HistoryOptions) (HistoryResult, error) {
	if opt.Metric == "" {
		return HistoryResult{}, errors.New("history: metric is required")
	}
	if opt.From.IsZero() || opt.To.IsZero() || !opt.To.After(opt.From) {
		return HistoryResult{}, errors.New("history: time range must have From before To")
	}
	span := opt.To.Sub(opt.From)
	if span > MaxRange {
		return HistoryResult{}, fmt.Errorf("history: range %s exceeds the maximum of %s", span, MaxRange)
	}
	origin, err := databaseOrigin(ctx, db, opt.Origin)
	if err != nil {
		return HistoryResult{}, err
	}
	interval := normalizeInterval(opt.Interval)
	res := opt.Resolution
	if res == "" {
		res = ResolutionAuto
	}
	switch res {
	case ResolutionAuto:
		switch {
		case span/interval <= MaxResultPoints:
			res = ResolutionDetail
		case span <= 60*24*time.Hour:
			res = ResolutionHourly
		default:
			res = ResolutionDaily
		}
	case ResolutionDetail:
		if span/interval > MaxResultPoints {
			return HistoryResult{}, fmt.Errorf("history: detail resolution for %s would exceed %d points; use hourly or daily or a shorter range", span, MaxResultPoints)
		}
	case ResolutionHourly:
		if span/time.Hour > MaxResultPoints {
			return HistoryResult{}, fmt.Errorf("history: hourly resolution for %s exceeds %d points; use daily or a shorter range", span, MaxResultPoints)
		}
	case ResolutionDaily:
		if span/(24*time.Hour) > MaxResultPoints {
			return HistoryResult{}, fmt.Errorf("history: daily resolution for %s exceeds %d points; narrow the range", span, MaxResultPoints)
		}
	default:
		return HistoryResult{}, fmt.Errorf("history: unknown resolution %q", opt.Resolution)
	}

	result := HistoryResult{Metric: opt.Metric, Resolution: res, From: opt.From, To: opt.To, Points: []Point{}}
	switch res {
	case ResolutionDetail:
		rows, err := loadSamples(ctx, db, origin, opt.From.UTC().UnixMilli(), opt.To.UTC().UnixMilli())
		if err != nil {
			return HistoryResult{}, err
		}
		for _, r := range rows {
			v, ok := r.Values[opt.Metric]
			if !ok {
				continue
			}
			result.Points = append(result.Points, Point{At: r.At, Value: v, Min: v, Max: v, Count: 1})
		}
		if len(result.Points) > MaxResultPoints {
			return HistoryResult{}, fmt.Errorf("history: query returned more than %d points; narrow the range", MaxResultPoints)
		}
	case ResolutionHourly, ResolutionDaily:
		if err := EnsureSummaries(ctx, db, opt.From, opt.To, origin, interval); err != nil {
			return HistoryResult{}, err
		}
		table, col := "hourly_summary", "hour_start"
		if res == ResolutionDaily {
			table, col = "daily_summary", "day_start"
		}
		summaries, err := querySummaries(ctx, db, table, col, opt.From, opt.To, origin)
		if err != nil {
			return HistoryResult{}, err
		}
		sort.Slice(summaries, func(i, j int) bool { return summaries[i].Start.Before(summaries[j].Start) })
		for _, s := range summaries {
			result.Gaps += s.Gaps
			st, ok := s.Metrics[opt.Metric]
			if !ok {
				continue
			}
			result.Points = append(result.Points, Point{
				At:    s.Start,
				Value: st.Avg(),
				Min:   st.Min,
				Max:   st.Max,
				Count: st.Count,
			})
		}
		if len(result.Points) > MaxResultPoints {
			return HistoryResult{}, fmt.Errorf("history: query returned more than %d points; narrow the range", MaxResultPoints)
		}
	}
	return result, nil
}
