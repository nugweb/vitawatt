package web

import (
	"strings"
	"testing"
	"time"

	"github.com/nugweb/vitawatt/internal/i18n"
)

func TestChartTimeTicksCountFormatAndRangeBoundaries(t *testing.T) {
	loc := time.FixedZone("WIB", 7*3600)
	en := i18n.MustDefault().For("en", loc)
	id := i18n.MustDefault().For("id", loc)

	at14 := time.Date(2026, 12, 20, 14, 0, 0, 0, loc)
	if got := id.Hour(at14); got != "14.00" {
		t.Errorf("id Hour(14:00) = %q, want 14.00", got)
	}
	if got := en.Hour(at14); got != "2 PM" {
		t.Errorf("en Hour(14:00) = %q, want 2 PM", got)
	}

	check := func(name string, l i18n.Localizer, from, to time.Time, compact bool) []map[string]string {
		t.Helper()
		ticks := chartTimeTicks(l, from, to, compact)
		if len(ticks) < 4 || len(ticks) > 6 {
			t.Errorf("%s/%s: ticks = %d, want 4 to 6: %+v", name, l.Lang, len(ticks), ticks)
		}
		out := make([]map[string]string, 0, len(ticks))
		for i, tick := range ticks {
			if tick.At.Before(from) || tick.At.After(to) {
				t.Errorf("%s/%s: tick %v outside range %v..%v", name, l.Lang, tick.At, from, to)
			}
			if i > 0 && !tick.At.After(ticks[i-1].At) {
				t.Errorf("%s/%s: ticks not increasing", name, l.Lang)
			}
			out = append(out, map[string]string{"label": tick.Label, "sub": tick.Sub})
		}
		return out
	}

	// 6 hours: clock hours, including the localized 14:00 tick.
	start6 := time.Date(2026, 12, 20, 10, 0, 0, 0, loc)
	for _, l := range []i18n.Localizer{en, id} {
		for _, compact := range []bool{false, true} {
			ticks := chartTimeTicks(l, start6, start6.Add(6*time.Hour), compact)
			if len(ticks) < 4 || len(ticks) > 6 {
				t.Errorf("6h/%s compact=%v ticks = %d", l.Lang, compact, len(ticks))
			}
			want := "2 PM"
			if l.Lang == "id" {
				want = "14.00"
			}
			found := false
			for _, tick := range ticks {
				if tick.Label == want {
					found = true
				}
			}
			if !found {
				t.Errorf("6h/%s compact=%v missing tick %q: %+v", l.Lang, compact, want, ticks)
			}
		}
	}

	// Exactly 24 hours: clock ticks and a date under midnight.
	start24 := time.Date(2026, 12, 20, 6, 0, 0, 0, loc)
	for _, l := range []i18n.Localizer{en, id} {
		for _, compact := range []bool{false, true} {
			ticks := chartTimeTicks(l, start24, start24.Add(24*time.Hour), compact)
			if len(ticks) < 4 || len(ticks) > 6 {
				t.Errorf("24h/%s compact=%v ticks = %d", l.Lang, compact, len(ticks))
			}
			midnight := false
			for _, tick := range ticks {
				local := tick.At.In(loc)
				if local.Hour() == 0 && local.Minute() == 0 {
					midnight = true
					wantSub := "Dec 21"
					if l.Lang == "id" {
						wantSub = "21 Des"
					}
					if tick.Sub != wantSub {
						t.Errorf("24h/%s midnight sub = %q, want %q", l.Lang, tick.Sub, wantSub)
					}
				}
			}
			if !midnight {
				t.Errorf("24h/%s compact=%v has no midnight tick: %+v", l.Lang, compact, ticks)
			}
		}
	}

	// Multi-day ranges switch to weekday + date ticks.
	start4d := time.Date(2026, 12, 20, 12, 0, 0, 0, loc)
	ticks4d := chartTimeTicks(en, start4d, start4d.Add(4*24*time.Hour), false)
	if len(ticks4d) < 4 || len(ticks4d) > 6 {
		t.Errorf("4d ticks = %d, want 4 to 6", len(ticks4d))
	}
	if len(ticks4d) > 0 && !strings.Contains(ticks4d[0].Label, en.Weekday(ticks4d[0].At.Weekday())) {
		t.Errorf("4d tick = %+v, want weekday + date", ticks4d[0])
	}
	if len(ticks4d) > 0 && (strings.Contains(ticks4d[0].Label, "AM") || strings.Contains(ticks4d[0].Label, "PM")) {
		t.Errorf("4d tick still uses clock time: %+v", ticks4d[0])
	}

	// 7 days: weekday and date.
	start7 := time.Date(2026, 12, 20, 12, 0, 0, 0, loc)
	for _, l := range []i18n.Localizer{en, id} {
		for _, compact := range []bool{false, true} {
			_ = check("7d", l, start7, start7.Add(7*24*time.Hour), compact)
			ticks := chartTimeTicks(l, start7, start7.Add(7*24*time.Hour), compact)
			for _, tick := range ticks {
				text := tick.Label
				if compact {
					text += " " + tick.Sub
				}
				if !strings.Contains(text, l.Weekday(tick.At.In(loc).Weekday())) {
					t.Errorf("7d/%s compact=%v tick %+v missing weekday", l.Lang, compact, tick)
				}
				if !strings.Contains(text, l.ShortDate(tick.At)) {
					t.Errorf("7d/%s compact=%v tick %+v missing date", l.Lang, compact, tick)
				}
			}
		}
	}

	// 30 days: date only.
	start30 := time.Date(2026, 12, 20, 12, 0, 0, 0, loc)
	for _, l := range []i18n.Localizer{en, id} {
		for _, compact := range []bool{false, true} {
			_ = check("30d", l, start30, start30.Add(30*24*time.Hour), compact)
			ticks := chartTimeTicks(l, start30, start30.Add(30*24*time.Hour), compact)
			for _, tick := range ticks {
				if tick.Sub != "" {
					t.Errorf("30d/%s compact=%v unexpected sub label %+v", l.Lang, compact, tick)
				}
				if tick.Label != l.ShortDate(tick.At) {
					t.Errorf("30d/%s compact=%v tick label = %q, want %q", l.Lang, compact, tick.Label, l.ShortDate(tick.At))
				}
			}
		}
	}
}
