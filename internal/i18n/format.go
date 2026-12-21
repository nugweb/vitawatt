package i18n

import (
	"math"
	"strconv"
	"strings"
	"time"
)

// meta returns a locale convention (decimal mark, time layout, ...) from the
// language's own catalog, so a new language carries its conventions with it.
func (b *Bundle) meta(lang, key string) string {
	m, _ := b.lookup(lang, key)
	return m.text
}

// Number formats v with the language's decimal and grouping marks.
func (b *Bundle) Number(lang string, v float64, decimals int) string {
	if decimals < 0 {
		decimals = 0
	}
	s := strconv.FormatFloat(math.Abs(v), 'f', decimals, 64)
	intPart, frac, _ := strings.Cut(s, ".")

	group := b.meta(lang, "meta.group")
	var sb strings.Builder
	for i, r := range intPart {
		if i > 0 && (len(intPart)-i)%3 == 0 {
			sb.WriteString(group)
		}
		sb.WriteRune(r)
	}
	if frac != "" {
		sb.WriteString(b.meta(lang, "meta.decimal"))
		sb.WriteString(frac)
	}
	out := sb.String()
	// Rounding can turn a small negative into zero; never print "-0".
	if v < 0 && strings.Trim(s, "0.") != "" {
		out = "-" + out
	}
	return out
}

// Quantity formats a measured value followed by its unit, for example "12,5 V".
// A percent sign sticks to the number.
func (b *Bundle) Quantity(lang string, v float64, decimals int, unit string) string {
	n := b.Number(lang, v, decimals)
	if unit == "%" {
		return n + "%"
	}
	return n + " " + unit
}

// Energy formats watt-hours. Below 1,000 Wh it shows whole Wh; from there on
// it switches to kWh with two decimals (one decimal from 10 kWh up).
func (b *Bundle) Energy(lang string, wh float64) string {
	if math.Round(math.Abs(wh)) < 1000 {
		return b.Quantity(lang, math.Round(wh), 0, "Wh")
	}
	decimals := 2
	if math.Abs(wh) >= 10000 {
		decimals = 1
	}
	return b.Quantity(lang, wh/1000, decimals, "kWh")
}

// Power formats watts as whole numbers.
func (b *Bundle) Power(lang string, w float64) string {
	return b.Quantity(lang, math.Round(w), 0, "W")
}

// Date formats the calendar date of t in loc.
func (b *Bundle) Date(lang string, t time.Time, loc *time.Location) string {
	t = t.In(loc)
	return b.T(lang, "meta.date",
		"day", t.Day(),
		"month", b.T(lang, "date.month."+strconv.Itoa(int(t.Month()))),
		"year", t.Year())
}

// Time formats the clock time of t in loc using the language's convention.
func (b *Bundle) Time(lang string, t time.Time, loc *time.Location) string {
	return t.In(loc).Format(b.meta(lang, "meta.time"))
}

// Hour formats a clock tick on the hour, such as "2 PM" or "14.00".
func (b *Bundle) Hour(lang string, t time.Time, loc *time.Location) string {
	return t.In(loc).Format(b.meta(lang, "meta.time_hour"))
}

// ShortDate formats the calendar date of t without the year.
func (b *Bundle) ShortDate(lang string, t time.Time, loc *time.Location) string {
	t = t.In(loc)
	return b.T(lang, "meta.date_short",
		"day", t.Day(),
		"month", b.T(lang, "date.month."+strconv.Itoa(int(t.Month()))))
}

// Weekday returns the short weekday name for a calendar day.
func (b *Bundle) Weekday(lang string, day time.Weekday) string {
	return b.T(lang, "date.weekday."+strconv.Itoa(int(day)))
}

// WeekdayDate formats the weekday followed by a short date.
func (b *Bundle) WeekdayDate(lang string, t time.Time, loc *time.Location) string {
	t = t.In(loc)
	return b.T(lang, "meta.weekday_date",
		"weekday", b.Weekday(lang, t.Weekday()),
		"date", b.ShortDate(lang, t, loc))
}

// DateTime formats both the date and the clock time of t in loc.
func (b *Bundle) DateTime(lang string, t time.Time, loc *time.Location) string {
	return b.T(lang, "meta.datetime", "date", b.Date(lang, t, loc), "time", b.Time(lang, t, loc))
}

// Duration formats d in its two largest units, for example "6 hours 20 minutes".
func (b *Bundle) Duration(lang string, d time.Duration) string {
	if d < time.Minute {
		return b.T(lang, "duration.less_than_minute")
	}
	total := int(d / time.Minute)
	days, hours, minutes := total/(24*60), total/60%24, total%60

	var parts []string
	if days > 0 {
		parts = append(parts, b.T(lang, "duration.days", "count", days))
		// Past a day, minutes are noise.
		if hours > 0 {
			parts = append(parts, b.T(lang, "duration.hours", "count", hours))
		}
	} else {
		if hours > 0 {
			parts = append(parts, b.T(lang, "duration.hours", "count", hours))
		}
		if minutes > 0 {
			parts = append(parts, b.T(lang, "duration.minutes", "count", minutes))
		}
	}
	out := parts[0]
	for _, p := range parts[1:] {
		out = b.T(lang, "duration.join", "first", out, "second", p)
	}
	return out
}
