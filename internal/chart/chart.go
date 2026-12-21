// Package chart renders small, dependency-free SVG charts on the server.
// Missing points are real gaps: no line or bar is drawn across them.
package chart

import (
	"fmt"
	"html"
	"math"
	"strconv"
	"strings"
	"time"
)

// Point is one chart position. Valid false leaves a gap.
type Point struct {
	At    time.Time
	Value float64
	Valid bool
}

// Options configures one chart. The legacy single-series fields (Points,
// Min, Max, Format, Kind) keep working; Series and Axes enable multi-series
// charts with thresholds, event bands and event markers.
type Options struct {
	ID          string
	Title       string
	Description string
	Class       string
	Kind        string // "line" (default) or "bar"
	Points      []Point
	Min         float64
	Max         float64
	Format      func(float64) string
	FormatTime  func(time.Time) string
	EmptyText   string

	Series     []Series
	Axes       []Axis
	Thresholds []Threshold
	Bands      []Band
	Markers    []Marker
	TimeTicks  []TimeTick
	Start      time.Time
	End        time.Time
	ZeroBase   bool
	// Variant selects a responsive layout: "narrow" (phone), "wide" (desktop)
	// or empty for the legacy 640 px layout.
	Variant string
}

// TimeTick is one labeled x-axis tick. Sub is an optional second line, used
// for a date under a midnight hour in a short range.
type TimeTick struct {
	At    time.Time
	Label string
	Sub   string
}

const (
	width  = 640.0
	height = 220.0
	padL   = 48.0
	padR   = 12.0
	padT   = 12.0
	padB   = 28.0
)

// Render returns a complete, accessible SVG element. All text is escaped.
func Render(opt Options) string {
	if opt.ID == "" {
		opt.ID = "chart"
	}
	if len(opt.Series) > 0 {
		return renderSeries(opt)
	}
	format := opt.Format
	if format == nil {
		format = func(v float64) string { return strconv.FormatFloat(v, 'f', 1, 64) }
	}
	formatTime := opt.FormatTime
	if formatTime == nil {
		formatTime = func(t time.Time) string { return t.UTC().Format("15:04") }
	}
	var b strings.Builder
	b.WriteString(`<svg class="chart`)
	if opt.Class != "" {
		b.WriteString(" chart--")
		b.WriteString(html.EscapeString(opt.Class))
	}
	b.WriteString(`" viewBox="0 0 640 220" role="img" aria-labelledby="`)
	b.WriteString(html.EscapeString(opt.ID))
	b.WriteString(`-title `)
	b.WriteString(html.EscapeString(opt.ID))
	b.WriteString(`-desc">`)
	fmt.Fprintf(&b, `<title id="%s-title">%s</title>`, html.EscapeString(opt.ID), html.EscapeString(opt.Title))
	fmt.Fprintf(&b, `<desc id="%s-desc">%s</desc>`, html.EscapeString(opt.ID), html.EscapeString(opt.Description))

	valid := make([]Point, 0, len(opt.Points))
	for _, p := range opt.Points {
		if p.Valid && !math.IsNaN(p.Value) && !math.IsInf(p.Value, 0) {
			valid = append(valid, p)
		}
	}
	if len(valid) == 0 || len(opt.Points) == 0 {
		b.WriteString(`<rect class="chart-frame" x="0" y="0" width="640" height="220"></rect>`)
		fmt.Fprintf(&b, `<text class="chart-empty" x="320" y="112" text-anchor="middle">%s</text>`, html.EscapeString(opt.EmptyText))
		b.WriteString(`</svg>`)
		return b.String()
	}

	minV, maxV := opt.Min, opt.Max
	if minV == 0 && maxV == 0 {
		minV, maxV = valid[0].Value, valid[0].Value
		for _, p := range valid[1:] {
			if p.Value < minV {
				minV = p.Value
			}
			if p.Value > maxV {
				maxV = p.Value
			}
		}
		if minV > 0 && opt.Kind == "bar" {
			minV = 0
		}
		if minV == maxV {
			delta := math.Abs(maxV) * 0.1
			if delta == 0 {
				delta = 1
			}
			minV -= delta
			maxV += delta
		} else if opt.Kind == "bar" && minV > 0 {
			minV = 0
		}
	}
	if maxV <= minV {
		maxV = minV + 1
	}

	start, end := opt.Points[0].At, opt.Points[len(opt.Points)-1].At
	if !end.After(start) {
		end = start.Add(time.Second)
	}
	plotW := width - padL - padR
	plotH := height - padT - padB
	xOf := func(t time.Time) float64 {
		frac := float64(t.Sub(start)) / float64(end.Sub(start))
		if frac < 0 {
			frac = 0
		}
		if frac > 1 {
			frac = 1
		}
		return padL + frac*plotW
	}
	yOf := func(v float64) float64 {
		frac := (v - minV) / (maxV - minV)
		return padT + (1-frac)*plotH
	}

	// Grid and y labels.
	for i := 0; i <= 3; i++ {
		val := minV + (maxV-minV)*float64(i)/3
		y := yOf(val)
		fmt.Fprintf(&b, `<line class="chart-grid" x1="%.1f" y1="%.1f" x2="%.1f" y2="%.1f"></line>`, padL, y, width-padR, y)
		fmt.Fprintf(&b, `<text class="chart-axis-text" x="%.1f" y="%.1f" text-anchor="end">%s</text>`, padL-6, y+4, html.EscapeString(format(val)))
	}
	fmt.Fprintf(&b, `<text class="chart-axis-text" x="%.1f" y="%.1f" text-anchor="start">%s</text>`, padL, height-8, html.EscapeString(formatTime(start)))
	fmt.Fprintf(&b, `<text class="chart-axis-text" x="%.1f" y="%.1f" text-anchor="end">%s</text>`, width-padR, height-8, html.EscapeString(formatTime(end)))
	fmt.Fprintf(&b, `<line class="chart-axis" x1="%.1f" y1="%.1f" x2="%.1f" y2="%.1f"></line>`, padL, height-padB, width-padR, height-padB)

	if opt.Kind == "bar" {
		n := len(opt.Points)
		if n > 0 {
			slot := plotW / float64(n)
			barW := slot * 0.72
			if barW < 1 {
				barW = 1
			}
			for i, p := range opt.Points {
				if !p.Valid || math.IsNaN(p.Value) || math.IsInf(p.Value, 0) {
					continue
				}
				x := padL + float64(i)*slot + (slot-barW)/2
				y := yOf(p.Value)
				h := height - padB - y
				if h < 0 {
					h = 0
				}
				tip := html.EscapeString(fmt.Sprintf("%s: %s", formatTime(p.At), format(p.Value)))
				fmt.Fprintf(&b, `<rect class="chart-bar" data-tip="%s" x="%.1f" y="%.1f" width="%.1f" height="%.1f"></rect>`, tip, x, y, barW, h)
			}
		}
	} else {
		// Split into contiguous segments so missing data is visibly a gap.
		var seg strings.Builder
		inSeg := false
		segCount := 0
		pointCount := 0
		flush := func() {
			if !inSeg {
				return
			}
			fmt.Fprintf(&b, `<polyline class="chart-line" points="%s"></polyline>`, strings.TrimSpace(seg.String()))
			seg.Reset()
			inSeg = false
			segCount++
		}
		for _, p := range opt.Points {
			if !p.Valid || math.IsNaN(p.Value) || math.IsInf(p.Value, 0) {
				flush()
				continue
			}
			fmt.Fprintf(&seg, "%.1f,%.1f ", xOf(p.At), yOf(p.Value))
			inSeg = true
			pointCount++
		}
		flush()
		_ = segCount
		if len(opt.Points) <= 400 {
			for _, p := range opt.Points {
				if !p.Valid || math.IsNaN(p.Value) || math.IsInf(p.Value, 0) {
					continue
				}
				tip := html.EscapeString(fmt.Sprintf("%s: %s", formatTime(p.At), format(p.Value)))
				fmt.Fprintf(&b, `<circle class="chart-point" data-tip="%s" cx="%.1f" cy="%.1f" r="2.5"></circle>`, tip, xOf(p.At), yOf(p.Value))
			}
		} else if pointCount > 0 {
			// Still provide a coarse hover surface for very dense detail ranges.
			fmt.Fprintf(&b, `<rect class="chart-hit" data-tip="%s" x="%.1f" y="%.1f" width="%.1f" height="%.1f" fill="transparent"></rect>`, html.EscapeString(opt.Description), padL, padT, plotW, plotH)
		}
	}
	b.WriteString(`</svg>`)
	return b.String()
}
