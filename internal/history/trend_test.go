package history_test

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"testing"
	"time"

	"github.com/nugweb/vitawatt/internal/driver"
	"github.com/nugweb/vitawatt/internal/history"
	"github.com/nugweb/vitawatt/internal/metric"
	"github.com/nugweb/vitawatt/internal/store"
)

func addTrendSample(t *testing.T, ctx context.Context, db *store.DB, at time.Time, values map[metric.ID]float64) {
	t.Helper()
	raw, err := json.Marshal(values)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx,
		`INSERT OR REPLACE INTO samples (at, source, origin, payload) VALUES (?, ?, ?, ?)`,
		at.UTC().UnixMilli(), string(metric.BMS), string(driver.OriginSimulator), string(raw)); err != nil {
		t.Fatal(err)
	}
}

func TestTrendDetailDownsamplesPreservesMinMaxAndGaps(t *testing.T) {
	ctx := context.Background()
	db, _ := openDB(t, true)
	from := time.Date(2026, 12, 21, 0, 0, 0, 0, time.UTC)
	to := from.Add(2 * time.Hour)
	interval := 10 * time.Second

	// First bucket: 20, 30 and a 90 spike (average 46.67, min 20, max 90).
	base := from.Add(5 * time.Second)
	for i, v := range []float64{20, 30, 90} {
		addTrendSample(t, ctx, db, base.Add(time.Duration(i)*interval), map[metric.ID]float64{metric.BMSTempPack1: v})
	}
	// Big quiet gap, then two samples in a later bucket.
	later := from.Add(50 * time.Minute)
	for i, v := range []float64{40, 50} {
		addTrendSample(t, ctx, db, later.Add(time.Duration(i)*interval), map[metric.ID]float64{metric.BMSTempPack1: v})
	}

	res, err := history.Trend(ctx, db, history.TrendOptions{
		Metrics: []metric.ID{metric.BMSTempPack1}, From: from, To: to,
		Origin: driver.OriginSimulator, Interval: interval, MaxPoints: 24,
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Resolution != history.ResolutionDetail {
		t.Fatalf("resolution = %s, want detail", res.Resolution)
	}
	series := res.Series[metric.BMSTempPack1]
	if len(series.Points) > 24+4 {
		t.Errorf("detail points = %d, want bounded near 24", len(series.Points))
	}
	var first *history.TrendPoint
	invalidGap := false
	for i := range series.Points {
		p := &series.Points[i]
		if p.Valid && first == nil {
			first = p
		}
		if !p.Valid {
			invalidGap = true
		}
		if i > 0 && series.Points[i].At.Before(series.Points[i-1].At) {
			t.Errorf("points out of time order at %d: %v before %v", i, p.At, series.Points[i-1].At)
		}
	}
	if first == nil {
		t.Fatal("no valid points returned")
	}
	if math.Abs(first.Value-46.6667) > 0.01 {
		t.Errorf("bucket average = %.2f, want 46.67", first.Value)
	}
	if first.Min != 20 || first.Max != 90 {
		t.Errorf("bucket min/max = %v/%v, want 20/90", first.Min, first.Max)
	}
	if !first.MaxAt.Equal(base.Add(2 * interval)) {
		t.Errorf("MaxAt = %v, want spike time %v", first.MaxAt, base.Add(2*interval))
	}
	if !invalidGap {
		t.Error("large sample gap should produce invalid points")
	}
	if series.Gaps == 0 {
		t.Error("gap counter should be non-zero")
	}
}

func TestTrendHourlyUsesSummariesAndCompactsMonth(t *testing.T) {
	ctx := context.Background()
	db, _ := openDB(t, true)
	from := time.Date(2026, 12, 21, 0, 0, 0, 0, time.UTC)
	stats, err := json.Marshal(map[metric.ID]history.MetricStat{
		metric.BMSSOC: {Count: 4, Min: 40, Max: 80, Sum: 240, First: 40, Last: 80},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, offset := range []time.Duration{0, 24 * time.Hour, 25 * time.Hour} {
		hour := from.Add(offset)
		if _, err := db.ExecContext(ctx, `
			INSERT OR REPLACE INTO hourly_summary (hour_start, origin, samples, gaps, grid_outage_seconds,
				soc_min, soc_max, production_wh, consumption_wh, battery_charge_wh, battery_discharge_wh,
				grid_import_wh, metric_stats) VALUES (?, ?, 4, 0, 0, 40, 80, NULL, NULL, NULL, NULL, NULL, ?)`,
			hour.Unix(), string(driver.OriginSimulator), string(stats)); err != nil {
			t.Fatal(err)
		}
	}

	res, err := history.Trend(ctx, db, history.TrendOptions{
		Metrics: []metric.ID{metric.BMSSOC}, From: from, To: from.Add(7 * 24 * time.Hour), Origin: driver.OriginSimulator,
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Resolution != history.ResolutionHourly {
		t.Fatalf("7d resolution = %s, want hourly", res.Resolution)
	}
	series := res.Series[metric.BMSSOC]
	if len(series.Points) != 168 {
		t.Errorf("7d hourly points = %d, want 168", len(series.Points))
	}
	valid := 0
	for _, p := range series.Points {
		if p.Valid {
			valid++
			if p.Min != 40 || p.Max != 80 || p.Value != 60 {
				t.Errorf("summary point = %+v, want avg 60 min 40 max 80", p)
			}
		}
	}
	if valid != 3 {
		t.Errorf("valid summary points = %d, want 3", valid)
	}

	month, err := history.Trend(ctx, db, history.TrendOptions{
		Metrics: []metric.ID{metric.BMSSOC}, From: from, To: from.Add(30 * 24 * time.Hour), Origin: driver.OriginSimulator,
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := len(month.Series[metric.BMSSOC].Points); got > history.DefaultTrendPoints {
		t.Errorf("30d compacted points = %d, want <= %d", got, history.DefaultTrendPoints)
	}
}

func TestTrendRejectsInvalidRangeAndLimits(t *testing.T) {
	ctx := context.Background()
	db, _ := openDB(t, true)
	now := time.Now().UTC()
	cases := []struct {
		name string
		opt  history.TrendOptions
	}{
		{"no metric", history.TrendOptions{From: now.Add(-time.Hour), To: now}},
		{"unknown metric", history.TrendOptions{Metrics: []metric.ID{"nope"}, From: now.Add(-time.Hour), To: now}},
		{"reversed", history.TrendOptions{Metrics: []metric.ID{metric.BMSSOC}, From: now, To: now.Add(-time.Hour)}},
		{"same time", history.TrendOptions{Metrics: []metric.ID{metric.BMSSOC}, From: now, To: now}},
		{"too long", history.TrendOptions{Metrics: []metric.ID{metric.BMSSOC}, From: now.Add(-history.MaxRange - time.Hour), To: now}},
		{"unknown resolution", history.TrendOptions{Metrics: []metric.ID{metric.BMSSOC}, From: now.Add(-time.Hour), To: now, Resolution: history.Resolution("weekly")}},
		{"too many points", history.TrendOptions{Metrics: []metric.ID{metric.BMSSOC}, From: now.Add(-time.Hour), To: now, MaxPoints: history.MaxResultPoints + 1}},
	}
	for _, tc := range cases {
		if _, err := history.Trend(ctx, db, tc.opt); err == nil {
			t.Errorf("%s: expected an error", tc.name)
		}
	}
	// A valid but empty range still answers with explicit invalid buckets.
	res, err := history.Trend(ctx, db, history.TrendOptions{
		Metrics: []metric.ID{metric.BMSSOC}, From: now.Add(-time.Hour), To: now, Origin: driver.OriginSimulator,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Series[metric.BMSSOC].Points) == 0 {
		t.Error("empty range should still have gap buckets")
	}
	if errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}
