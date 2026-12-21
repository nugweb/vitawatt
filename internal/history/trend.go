package history

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/nugweb/vitawatt/internal/driver"
	"github.com/nugweb/vitawatt/internal/metric"
	"github.com/nugweb/vitawatt/internal/store"
)

const (
	// DefaultTrendPoints caps the number of buckets in a detail trend so each
	// chart stays small enough to render and read on a phone.
	DefaultTrendPoints = 300
	// MaxTrendSamples bounds one detail trend query so a dense or corrupt
	// sample table cannot hold the database for long.
	MaxTrendSamples = 200000
)

// TrendOptions selects one or more metrics for a chart trend query.
type TrendOptions struct {
	Metrics    []metric.ID
	From, To   time.Time
	Resolution Resolution // empty picks detail up to 24h, then hourly, then daily
	Origin     driver.Origin
	Interval   time.Duration // nominal sample interval; default 5s
	MaxPoints  int           // detail bucket cap; default DefaultTrendPoints
}

// TrendPoint is one bucket of a trend. Value is the average, Min and Max are
// preserved so short peaks in temperature or cell difference are not lost.
type TrendPoint struct {
	At    time.Time `json:"at"`
	Value float64   `json:"value"`
	Min   float64   `json:"min"`
	Max   float64   `json:"max"`
	MinAt time.Time `json:"min_at,omitempty"`
	MaxAt time.Time `json:"max_at,omitempty"`
	Count int       `json:"count,omitempty"`
	Valid bool      `json:"valid"`
}

// TrendSeries is the series for one metric.
type TrendSeries struct {
	Metric metric.ID    `json:"metric"`
	Points []TrendPoint `json:"points"`
	Gaps   int          `json:"gaps"`
}

// TrendResult is the answer to a Trend query.
type TrendResult struct {
	From       time.Time                 `json:"from"`
	To         time.Time                 `json:"to"`
	Resolution Resolution                `json:"resolution"`
	Series     map[metric.ID]TrendSeries `json:"series"`
}

// Trend answers battery/report trend queries. Detail ranges are streamed from
// the samples table and downsampled into at most MaxPoints buckets, keeping
// the bucket average and its min/max. Gaps longer than 3x Interval split the
// series instead of drawing a line across them. Longer ranges use the hourly
// or daily summaries and are compacted to the same point cap.
func Trend(ctx context.Context, db *store.DB, opt TrendOptions) (TrendResult, error) {
	if len(opt.Metrics) == 0 {
		return TrendResult{}, errors.New("history: trend needs at least one metric")
	}
	if opt.From.IsZero() || opt.To.IsZero() || !opt.To.After(opt.From) {
		return TrendResult{}, errors.New("history: time range must have From before To")
	}
	span := opt.To.Sub(opt.From)
	if span > MaxRange {
		return TrendResult{}, fmt.Errorf("history: range %s exceeds the maximum of %s", span, MaxRange)
	}
	origin, err := databaseOrigin(ctx, db, opt.Origin)
	if err != nil {
		return TrendResult{}, err
	}
	interval := normalizeInterval(opt.Interval)
	maxPoints := opt.MaxPoints
	if maxPoints <= 0 {
		maxPoints = DefaultTrendPoints
	}
	if maxPoints > MaxResultPoints {
		return TrendResult{}, fmt.Errorf("history: trend max points %d exceeds the maximum of %d", maxPoints, MaxResultPoints)
	}

	metrics := make([]metric.ID, 0, len(opt.Metrics))
	seenMetric := map[metric.ID]bool{}
	sources := map[metric.Source]bool{}
	for _, id := range opt.Metrics {
		if id == "" {
			return TrendResult{}, errors.New("history: metric is required")
		}
		def, ok := metric.Lookup(id)
		if !ok {
			return TrendResult{}, fmt.Errorf("history: unknown metric %q", id)
		}
		if seenMetric[id] {
			continue
		}
		seenMetric[id] = true
		metrics = append(metrics, id)
		sources[def.Source] = true
	}

	res := opt.Resolution
	if res == "" {
		res = ResolutionAuto
	}
	switch res {
	case ResolutionAuto:
		switch {
		case span <= 24*time.Hour:
			res = ResolutionDetail
		case span <= 60*24*time.Hour:
			res = ResolutionHourly
		default:
			res = ResolutionDaily
		}
	case ResolutionDetail, ResolutionHourly, ResolutionDaily:
	default:
		return TrendResult{}, fmt.Errorf("history: unknown resolution %q", opt.Resolution)
	}

	result := TrendResult{From: opt.From, To: opt.To, Resolution: res, Series: map[metric.ID]TrendSeries{}}
	switch res {
	case ResolutionDetail:
		series, err := detailTrend(ctx, db, origin, metrics, sources, opt.From, opt.To, interval, maxPoints)
		if err != nil {
			return TrendResult{}, err
		}
		for _, id := range metrics {
			result.Series[id] = series[id]
		}
	case ResolutionHourly, ResolutionDaily:
		series, err := summaryTrend(ctx, db, origin, metrics, opt.From, opt.To, interval, maxPoints, res)
		if err != nil {
			return TrendResult{}, err
		}
		for _, id := range metrics {
			result.Series[id] = series[id]
		}
	}
	return result, nil
}

type trendBucket struct {
	idx       int
	first     time.Time
	last      time.Time
	sumMs     int64
	sum       float64
	count     int
	min       float64
	max       float64
	minAt     time.Time
	maxAt     time.Time
	gapBefore bool
}

func detailTrend(ctx context.Context, db *store.DB, origin driver.Origin, metrics []metric.ID, sources map[metric.Source]bool, from, to time.Time, interval time.Duration, maxPoints int) (map[metric.ID]TrendSeries, error) {
	span := to.Sub(from)
	bucketDur := span / time.Duration(maxPoints)
	if bucketDur < interval {
		bucketDur = interval
	}
	numBuckets := int((span + bucketDur - 1) / bucketDur)
	if numBuckets < 1 {
		numBuckets = 1
	}

	aggs := make(map[metric.ID]*detailAgg, len(metrics))
	out := make(map[metric.ID]TrendSeries, len(metrics))
	for _, id := range metrics {
		aggs[id] = &detailAgg{id: id, from: from, bucketDur: bucketDur, numBuckets: numBuckets, interval: interval}
		out[id] = TrendSeries{Metric: id}
	}

	args := []any{string(origin), from.UTC().UnixMilli(), to.UTC().UnixMilli()}
	sourceList := make([]metric.Source, 0, len(sources))
	for src := range sources {
		sourceList = append(sourceList, src)
	}
	// The source set is small and fixed; order keeps SQL parameter order stable.
	if len(sourceList) == 2 {
		sourceList[0], sourceList[1] = metric.Inverter, metric.BMS
	}
	placeholders := ""
	for i, src := range sourceList {
		if i > 0 {
			placeholders += ", "
		}
		placeholders += "?"
		args = append(args, string(src))
	}
	q := `SELECT at, payload FROM samples WHERE origin = ? AND at >= ? AND at < ? AND source IN (` + placeholders + `) ORDER BY at LIMIT ?`
	args = append(args, MaxTrendSamples+1)
	rows, err := db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("history: read trend samples: %w", err)
	}
	defer func() { _ = rows.Close() }()

	scanned := 0
	for rows.Next() {
		var (
			atMs int64
			raw  string
		)
		if err := rows.Scan(&atMs, &raw); err != nil {
			return nil, err
		}
		scanned++
		if scanned > MaxTrendSamples {
			return nil, fmt.Errorf("history: trend query exceeds %d detail samples; use a shorter range or summary resolution", MaxTrendSamples)
		}
		var values map[metric.ID]float64
		if err := json.Unmarshal([]byte(raw), &values); err != nil {
			return nil, fmt.Errorf("decode sample values: %w", err)
		}
		at := time.UnixMilli(atMs).UTC()
		for _, id := range metrics {
			v, ok := values[id]
			if !ok || math.IsNaN(v) || math.IsInf(v, 0) {
				continue
			}
			aggs[id].add(at, v)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for _, id := range metrics {
		agg := aggs[id]
		out[id] = TrendSeries{Metric: id, Points: agg.points(), Gaps: agg.gaps}
	}
	return out, nil
}

type detailAgg struct {
	id         metric.ID
	from       time.Time
	bucketDur  time.Duration
	numBuckets int
	interval   time.Duration
	segs       []trendBucket
	prev       time.Time
	gaps       int
}

func (a *detailAgg) add(at time.Time, v float64) {
	gap := !a.prev.IsZero() && at.Sub(a.prev) > 3*a.interval
	idx := int(at.Sub(a.from) / a.bucketDur)
	if idx < 0 {
		idx = 0
	}
	if idx >= a.numBuckets {
		idx = a.numBuckets - 1
	}
	newSeg := len(a.segs) == 0 || gap || a.segs[len(a.segs)-1].idx != idx
	if newSeg {
		seg := trendBucket{
			idx: idx, first: at, last: at, sumMs: at.UnixMilli(), sum: v,
			count: 1, min: v, max: v, minAt: at, maxAt: at,
		}
		if gap {
			a.gaps++
			seg.gapBefore = true
		}
		a.segs = append(a.segs, seg)
	} else {
		seg := &a.segs[len(a.segs)-1]
		seg.last = at
		seg.sumMs += at.UnixMilli()
		seg.sum += v
		seg.count++
		if v < seg.min {
			seg.min = v
			seg.minAt = at
		}
		if v > seg.max {
			seg.max = v
			seg.maxAt = at
		}
	}
	a.prev = at
}

func (a *detailAgg) bucketAt(idx int) time.Time {
	t := a.from.Add(time.Duration(idx)*a.bucketDur + a.bucketDur/2)
	if t.After(a.from.Add(time.Duration(a.numBuckets) * a.bucketDur)) {
		t = a.from.Add(time.Duration(a.numBuckets) * a.bucketDur)
	}
	return t.UTC()
}

func (a *detailAgg) points() []TrendPoint {
	points := make([]TrendPoint, 0, a.numBuckets+len(a.segs))
	segIdx := 0
	for idx := 0; idx < a.numBuckets; idx++ {
		start := segIdx
		for segIdx < len(a.segs) && a.segs[segIdx].idx == idx {
			segIdx++
		}
		if start == segIdx {
			points = append(points, TrendPoint{At: a.bucketAt(idx), Valid: false})
			continue
		}
		for _, seg := range a.segs[start:segIdx] {
			if seg.gapBefore {
				at := seg.first.Add(-time.Millisecond)
				if at.After(a.from) {
					points = append(points, TrendPoint{At: at.UTC(), Valid: false})
				}
			}
			at := time.UnixMilli(seg.sumMs / int64(seg.count)).UTC()
			if at.Before(seg.first) || at.After(seg.last) {
				at = seg.first.UTC()
			}
			points = append(points, TrendPoint{
				At:    at,
				Value: seg.sum / float64(seg.count),
				Min:   seg.min,
				Max:   seg.max,
				MinAt: seg.minAt.UTC(),
				MaxAt: seg.maxAt.UTC(),
				Count: seg.count,
				Valid: true,
			})
		}
	}
	return points
}

func summaryTrend(ctx context.Context, db *store.DB, origin driver.Origin, metrics []metric.ID, from, to time.Time, interval time.Duration, maxPoints int, res Resolution) (map[metric.ID]TrendSeries, error) {
	if err := EnsureSummaries(ctx, db, from, to, origin, interval); err != nil {
		return nil, err
	}
	step := time.Hour
	table, col := "hourly_summary", "hour_start"
	if res == ResolutionDaily {
		step = 24 * time.Hour
		table, col = "daily_summary", "day_start"
	}
	start := from.UTC().Truncate(step)
	if start.Before(from.UTC()) {
		start = start.Add(step)
	}
	summaries, err := querySummaries(ctx, db, table, col, start, to, origin)
	if err != nil {
		return nil, err
	}
	byStart := make(map[time.Time]Summary, len(summaries))
	for _, s := range summaries {
		byStart[s.Start.UTC()] = s
	}
	var slots []time.Time
	for t := start; t.Before(to.UTC()); t = t.Add(step) {
		slots = append(slots, t)
	}
	group := 1
	if len(slots) > maxPoints {
		group = (len(slots) + maxPoints - 1) / maxPoints
	}
	out := make(map[metric.ID]TrendSeries, len(metrics))
	for _, id := range metrics {
		series := TrendSeries{Metric: id}
		for i := 0; i < len(slots); i += group {
			end := i + group
			if end > len(slots) {
				end = len(slots)
			}
			var (
				sum          float64
				count        int
				weightedAt   float64
				min, max     = math.Inf(1), math.Inf(-1)
				minAt, maxAt time.Time
				firstAt      time.Time
			)
			gaps := 0
			for _, slot := range slots[i:end] {
				if firstAt.IsZero() {
					firstAt = slot
				}
				s, ok := byStart[slot]
				if !ok {
					continue
				}
				gaps += s.Gaps
				st, ok := s.Metrics[id]
				if !ok || st.Count == 0 {
					continue
				}
				sum += st.Sum
				count += st.Count
				weightedAt += float64(st.Count) * float64(slot.UnixMilli())
				if st.Min < min {
					min = st.Min
					minAt = slot
				}
				if st.Max > max {
					max = st.Max
					maxAt = slot
				}
			}
			series.Gaps += gaps
			if count == 0 {
				series.Points = append(series.Points, TrendPoint{At: firstAt, Valid: false})
				continue
			}
			at := time.UnixMilli(int64(weightedAt / float64(count))).UTC()
			series.Points = append(series.Points, TrendPoint{
				At:    at,
				Value: sum / float64(count),
				Min:   min,
				Max:   max,
				MinAt: minAt,
				MaxAt: maxAt,
				Count: count,
				Valid: true,
			})
		}
		out[id] = series
	}
	return out, nil
}
