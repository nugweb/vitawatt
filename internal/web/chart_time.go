package web

import (
	"time"

	"github.com/nugweb/vitawatt/internal/chart"
	"github.com/nugweb/vitawatt/internal/i18n"
)

type tickCandidate struct {
	times []time.Time
	score int
}

func pickTicks(candidates []tickCandidate, compact bool) []time.Time {
	best := tickCandidate{score: 1 << 30}
	found := false
	target := 5
	if compact {
		target = 4
	}
	for _, c := range candidates {
		n := len(c.times)
		if n < 4 || n > 6 {
			continue
		}
		score := absInt(n - target)
		if compact && n > 5 {
			score += 10
		}
		if !found || score < best.score {
			best = tickCandidate{times: c.times, score: score}
			found = true
		}
	}
	if !found {
		return nil
	}
	return best.times
}

func absInt(n int) int {
	if n < 0 {
		return -n
	}
	return n
}

func hourGrid(loc *time.Location, from, to time.Time, step int) []time.Time {
	day := time.Date(from.Year(), from.Month(), from.Day(), 0, 0, 0, 0, loc)
	last := time.Date(to.Year(), to.Month(), to.Day(), 0, 0, 0, 0, loc)
	var out []time.Time
	for !day.After(last) {
		for h := 0; h < 24; h += step {
			t := time.Date(day.Year(), day.Month(), day.Day(), h, 0, 0, 0, loc)
			if !t.Before(from) && !t.After(to) {
				out = append(out, t)
			}
		}
		day = day.AddDate(0, 0, 1)
	}
	return out
}

func dayGrid(loc *time.Location, from, to time.Time, step int) []time.Time {
	day := time.Date(from.Year(), from.Month(), from.Day(), 0, 0, 0, 0, loc)
	if day.Before(from) {
		day = day.AddDate(0, 0, 1)
	}
	var out []time.Time
	for !day.After(to) {
		out = append(out, day)
		day = day.AddDate(0, 0, step)
	}
	return out
}

func selectGrid(candidates []tickCandidate, compact bool) []time.Time {
	if compact {
		preferred := make([]tickCandidate, 0, len(candidates))
		for _, c := range candidates {
			if len(c.times) <= 5 {
				preferred = append(preferred, c)
			}
		}
		if ts := pickTicks(preferred, true); len(ts) > 0 {
			return ts
		}
	}
	return pickTicks(candidates, false)
}

// chartTimeTicks builds evenly spaced, clock-aligned x-axis ticks. Short
// ranges show clock hours (with the date under midnight), a week shows the
// weekday and date, and longer ranges show the date only.
func chartTimeTicks(l i18n.Localizer, from, to time.Time, compact bool) []chart.TimeTick {
	if !to.After(from) {
		return nil
	}
	loc := l.Loc
	if loc == nil {
		loc = time.UTC
	}
	fromL, toL := from.In(loc), to.In(loc)
	dur := to.Sub(from)

	buildHourTicks := func() []chart.TimeTick {
		var candidates []tickCandidate
		for _, step := range []int{1, 2, 3, 4, 6, 12} {
			candidates = append(candidates, tickCandidate{times: hourGrid(loc, fromL, toL, step)})
		}
		times := selectGrid(candidates, compact)
		out := make([]chart.TimeTick, 0, len(times))
		for _, t := range times {
			lt := t.In(loc)
			tick := chart.TimeTick{At: t, Label: l.Hour(t)}
			if lt.Hour() == 0 && lt.Minute() == 0 {
				tick.Sub = l.ShortDate(t)
			}
			out = append(out, tick)
		}
		return out
	}
	if dur <= 24*time.Hour {
		return buildHourTicks()
	}

	steps := []int{1, 2, 3, 5, 7, 8, 10, 14}
	var candidates []tickCandidate
	for _, step := range steps {
		candidates = append(candidates, tickCandidate{times: dayGrid(loc, fromL, toL, step)})
	}
	times := selectGrid(candidates, compact)
	if len(times) == 0 {
		return buildHourTicks()
	}
	weekdayMode := dur <= 8*24*time.Hour
	out := make([]chart.TimeTick, 0, len(times))
	for _, t := range times {
		if weekdayMode {
			if compact {
				out = append(out, chart.TimeTick{
					At: t, Label: l.Weekday(t.Weekday()), Sub: l.ShortDate(t),
				})
			} else {
				out = append(out, chart.TimeTick{At: t, Label: l.WeekdayDate(t)})
			}
			continue
		}
		out = append(out, chart.TimeTick{At: t, Label: l.ShortDate(t)})
	}
	return out
}
