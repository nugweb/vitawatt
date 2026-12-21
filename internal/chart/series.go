package chart

import (
	"fmt"
	"html"
	"math"
	"strconv"
	"strings"
	"time"
)

// Axis describes one vertical scale in a multi-series chart.
type Axis struct {
	Label     string
	Format    func(float64) string
	Min, Max  float64
	Symmetric bool
}

// Series is one named line in a multi-series chart.
type Series struct {
	Label  string
	Class  string
	Points []Point
	Axis   int
	Format func(float64) string
	Fill   bool   // fill the signed area relative to zero
	Dash   string // optional line style suffix: dashed, dotted, dashdot
}

// Threshold is a horizontal reference line.
type Threshold struct {
	Axis  int
	Value float64
	Label string
	Class string
}

// Band is a time period highlighted behind the plot, such as an event episode.
type Band struct {
	From, To time.Time
	Label    string
	Class    string
}

// Marker is a point event shown above the plot.
type Marker struct {
	At    time.Time
	Label string
	Class string
	Shape string
}

func safeClass(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_':
			b.WriteRune(r)
		default:
			b.WriteByte('-')
		}
	}
	if b.Len() == 0 {
		return "default"
	}
	return b.String()
}

func renderSeries(opt Options) string {
	formatTime := opt.FormatTime
	if formatTime == nil {
		formatTime = func(t time.Time) string { return t.UTC().Format("15:04") }
	}
	var b strings.Builder
	b.WriteString(`<svg class="chart chart--`)
	b.WriteString(html.EscapeString(safeClass(opt.Class)))
	b.WriteString(`" viewBox="0 0 640 300" role="img" aria-labelledby="`)
	b.WriteString(html.EscapeString(opt.ID))
	b.WriteString(`-title `)
	b.WriteString(html.EscapeString(opt.ID))
	b.WriteString(`-desc">`)
	fmt.Fprintf(&b, `<title id="%s-title">%s</title>`, html.EscapeString(opt.ID), html.EscapeString(opt.Title))
	fmt.Fprintf(&b, `<desc id="%s-desc">%s</desc>`, html.EscapeString(opt.ID), html.EscapeString(opt.Description))

	validCount := 0
	for _, s := range opt.Series {
		for _, p := range s.Points {
			if p.Valid && !math.IsNaN(p.Value) && !math.IsInf(p.Value, 0) {
				validCount++
			}
		}
	}
	if validCount == 0 {
		b.WriteString(`<rect class="chart-frame" x="0" y="0" width="640" height="300"></rect>`)
		fmt.Fprintf(&b, `<text class="chart-empty" x="320" y="160" text-anchor="middle">%s</text>`, html.EscapeString(opt.EmptyText))
		b.WriteString(`</svg>`)
		return b.String()
	}

	axes := opt.Axes
	if len(axes) == 0 {
		axes = []Axis{{Format: opt.Format, Min: opt.Min, Max: opt.Max}}
	}
	formatOf := func(axis int, s *Series) func(float64) string {
		if s != nil && s.Format != nil {
			return s.Format
		}
		if axis >= 0 && axis < len(axes) && axes[axis].Format != nil {
			return axes[axis].Format
		}
		return func(v float64) string { return strconv.FormatFloat(v, 'f', 1, 64) }
	}

	// Time range: fixed when the caller wants the full requested range shown.
	start, end := opt.Start, opt.End
	if start.IsZero() || end.IsZero() || !end.After(start) {
		first, last := true, true
		for _, s := range opt.Series {
			for _, p := range s.Points {
				if p.At.IsZero() {
					continue
				}
				if first || p.At.Before(start) {
					start = p.At
					first = false
				}
				if last || p.At.After(end) {
					end = p.At
					last = false
				}
			}
		}
	}
	if !end.After(start) {
		end = start.Add(time.Second)
	}

	// Axis ranges include thresholds and zero when needed.
	type axisRange struct{ min, max float64 }
	ranges := make([]axisRange, len(axes))
	for i := range axes {
		ranges[i] = axisRange{min: math.Inf(1), max: math.Inf(-1)}
	}
	addValue := func(axis int, v float64) {
		if axis < 0 || axis >= len(ranges) || math.IsNaN(v) || math.IsInf(v, 0) {
			return
		}
		if v < ranges[axis].min {
			ranges[axis].min = v
		}
		if v > ranges[axis].max {
			ranges[axis].max = v
		}
	}
	signedAxis := make([]bool, len(axes))
	for _, s := range opt.Series {
		axis := s.Axis
		if axis < 0 || axis >= len(ranges) {
			axis = 0
		}
		found := false
		for _, p := range s.Points {
			if p.Valid && !math.IsNaN(p.Value) && !math.IsInf(p.Value, 0) {
				addValue(axis, p.Value)
				found = true
			}
		}
		if found && s.Fill {
			signedAxis[axis] = true
		}
	}
	for _, th := range opt.Thresholds {
		addValue(th.Axis, th.Value)
	}
	for i := range axes {
		ax := axes[i]
		if ranges[i].max < ranges[i].min {
			ranges[i] = axisRange{min: 0, max: 1}
		}
		if ax.Min != 0 || ax.Max != 0 {
			ranges[i] = axisRange{min: ax.Min, max: ax.Max}
		} else if ax.Symmetric {
			m := math.Max(math.Abs(ranges[i].min), math.Abs(ranges[i].max))
			if m == 0 {
				m = 1
			}
			ranges[i] = axisRange{min: -m, max: m}
		} else if opt.ZeroBase || signedAxis[i] {
			if ranges[i].min > 0 {
				ranges[i].min = 0
			}
			if ranges[i].max < 0 {
				ranges[i].max = 0
			}
			if ranges[i].min == ranges[i].max {
				ranges[i].min = 0
				ranges[i].max = 1
			}
		} else if ranges[i].min == ranges[i].max {
			delta := math.Abs(ranges[i].max) * 0.1
			if delta == 0 {
				delta = 1
			}
			ranges[i].min -= delta
			ranges[i].max += delta
		} else {
			pad := (ranges[i].max - ranges[i].min) * 0.06
			ranges[i].min -= pad
			ranges[i].max += pad
		}
		if ranges[i].max <= ranges[i].min {
			ranges[i].max = ranges[i].min + 1
		}
	}

	const (
		width  = 640.0
		height = 300.0
		padT   = 74.0
		padB   = 42.0
	)
	padL := 78.0
	padR := 18.0
	if len(axes) > 1 {
		padR = 78.0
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
	yOf := func(axis int, v float64) float64 {
		if axis < 0 || axis >= len(ranges) {
			axis = 0
		}
		frac := (v - ranges[axis].min) / (ranges[axis].max - ranges[axis].min)
		return padT + (1-frac)*plotH
	}

	hasFill := false
	for _, s := range opt.Series {
		if s.Fill {
			hasFill = true
			break
		}
	}
	if hasFill {
		patternID := opt.ID + "-discharge"
		b.WriteString(`<defs><pattern id="`)
		b.WriteString(html.EscapeString(patternID))
		b.WriteString(`" width="7" height="7" patternUnits="userSpaceOnUse" patternTransform="rotate(45)">`)
		b.WriteString(`<rect class="chart-hatch-bg" width="7" height="7"></rect>`)
		b.WriteString(`<line class="chart-hatch-line" x1="0" y1="0" x2="0" y2="7"></line>`)
		b.WriteString(`</pattern></defs>`)
	}

	// Event period bands sit behind the plot marks.
	for _, band := range opt.Bands {
		from, to := band.From, band.To
		if !to.After(from) {
			to = from.Add(time.Minute)
		}
		if !to.After(start) || !from.Before(end) {
			continue
		}
		if from.Before(start) {
			from = start
		}
		if to.After(end) {
			to = end
		}
		x1, x2 := xOf(from), xOf(to)
		if x2-x1 < 2 {
			x2 = x1 + 2
		}
		fmt.Fprintf(&b, `<rect class="chart-band chart-band--%s" data-tip="%s" x="%.1f" y="%.1f" width="%.1f" height="%.1f"></rect>`,
			html.EscapeString(safeClass(band.Class)), html.EscapeString(band.Label), x1, padT, x2-x1, plotH)
	}

	// Grid, axes and tick labels.
	for i, ax := range axes {
		format := formatOf(i, nil)
		for k := 0; k <= 3; k++ {
			val := ranges[i].min + (ranges[i].max-ranges[i].min)*float64(k)/3
			y := yOf(i, val)
			switch i {
			case 0:
				fmt.Fprintf(&b, `<line class="chart-grid" x1="%.1f" y1="%.1f" x2="%.1f" y2="%.1f"></line>`, padL, y, width-padR, y)
				fmt.Fprintf(&b, `<text class="chart-axis-text" x="%.1f" y="%.1f" text-anchor="end">%s</text>`, padL-7, y+4, html.EscapeString(format(val)))
			case 1:
				fmt.Fprintf(&b, `<text class="chart-axis-text" x="%.1f" y="%.1f" text-anchor="start">%s</text>`, width-padR+7, y+4, html.EscapeString(format(val)))
			}
		}
		if ax.Label != "" {
			anchor := "start"
			x := padL
			if i == 1 {
				anchor = "end"
				x = width - padR
			}
			fmt.Fprintf(&b, `<text class="chart-axis-label chart-axis-label--%d" x="%.1f" y="24" text-anchor="%s">%s</text>`, i, x, anchor, html.EscapeString(ax.Label))
		}
	}
	// Zero line must be visible for signed charts.
	if ranges[0].min < 0 && ranges[0].max > 0 {
		y0 := yOf(0, 0)
		fmt.Fprintf(&b, `<line class="chart-zero" x1="%.1f" y1="%.1f" x2="%.1f" y2="%.1f"></line>`, padL, y0, width-padR, y0)
	}
	fmt.Fprintf(&b, `<line class="chart-axis" x1="%.1f" y1="%.1f" x2="%.1f" y2="%.1f"></line>`, padL, height-padB, width-padR, height-padB)
	fmt.Fprintf(&b, `<text class="chart-axis-text" x="%.1f" y="%.1f" text-anchor="start">%s</text>`, padL, height-12, html.EscapeString(formatTime(start)))
	fmt.Fprintf(&b, `<text class="chart-axis-text" x="%.1f" y="%.1f" text-anchor="end">%s</text>`, width-padR, height-12, html.EscapeString(formatTime(end)))

	// Threshold lines.
	for _, th := range opt.Thresholds {
		axis := th.Axis
		if axis < 0 || axis >= len(ranges) {
			axis = 0
		}
		y := yOf(axis, th.Value)
		fmt.Fprintf(&b, `<line class="chart-threshold chart-threshold--%s" data-tip="%s" x1="%.1f" y1="%.1f" x2="%.1f" y2="%.1f"></line>`,
			html.EscapeString(safeClass(th.Class)), html.EscapeString(th.Label), padL, y, width-padR, y)
		if th.Label != "" {
			ly := y - 6
			if ly < padT+12 {
				ly = y + 14
			}
			fmt.Fprintf(&b, `<text class="chart-threshold-label chart-threshold-label--%s" x="%.1f" y="%.1f" text-anchor="start">%s</text>`,
				html.EscapeString(safeClass(th.Class)), padL+5, ly, html.EscapeString(th.Label))
		}
	}

	// Series fills and lines.
	totalValid := 0
	for _, s := range opt.Series {
		for _, p := range s.Points {
			if p.Valid && !math.IsNaN(p.Value) && !math.IsInf(p.Value, 0) {
				totalValid++
			}
		}
	}
	showPoints := totalValid <= 120
	for _, s := range opt.Series {
		axis := s.Axis
		if axis < 0 || axis >= len(ranges) {
			axis = 0
		}
		cls := safeClass(s.Class)
		format := formatOf(axis, &s)
		if s.Fill {
			renderSignedFills(&b, s, axis, xOf, yOf, opt.ID+"-discharge", cls)
		}
		var seg strings.Builder
		inSeg := false
		flush := func() {
			if !inSeg {
				return
			}
			lineCls := "chart-line chart-line--" + cls
			if s.Dash != "" {
				lineCls += " chart-line--" + safeClass(s.Dash)
			}
			fmt.Fprintf(&b, `<polyline class="%s" points="%s"></polyline>`, lineCls, strings.TrimSpace(seg.String()))
			seg.Reset()
			inSeg = false
		}
		for _, p := range s.Points {
			if !p.Valid || math.IsNaN(p.Value) || math.IsInf(p.Value, 0) {
				flush()
				continue
			}
			fmt.Fprintf(&seg, "%.1f,%.1f ", xOf(p.At), yOf(axis, p.Value))
			inSeg = true
		}
		flush()
		if showPoints {
			for _, p := range s.Points {
				if !p.Valid || math.IsNaN(p.Value) || math.IsInf(p.Value, 0) {
					continue
				}
				tip := html.EscapeString(fmt.Sprintf("%s: %s", formatTime(p.At), format(p.Value)))
				pointCls := "chart-point chart-point--" + cls
				fmt.Fprintf(&b, `<circle class="%s" data-tip="%s" cx="%.1f" cy="%.1f" r="2.2"></circle>`, pointCls, tip, xOf(p.At), yOf(axis, p.Value))
			}
		}
	}
	if !showPoints && validCount > 0 {
		fmt.Fprintf(&b, `<rect class="chart-hit" data-tip="%s" x="%.1f" y="%.1f" width="%.1f" height="%.1f" fill="transparent"></rect>`,
			html.EscapeString(opt.Description), padL, padT, plotW, plotH)
	}

	// Point event markers in the strip above the plot.
	markerY := padT - 22
	for _, m := range opt.Markers {
		if m.At.Before(start) || m.At.After(end) {
			continue
		}
		x := xOf(m.At)
		renderMarker(&b, x, markerY, m)
	}
	b.WriteString(`</svg>`)
	return b.String()
}

func renderSignedFills(b *strings.Builder, s Series, axis int, xOf func(time.Time) float64, yOf func(int, float64) float64, patternID, cls string) {
	zeroY := yOf(axis, 0)
	var signPoints []Point
	currentSign := 0
	flush := func(points []Point, sign int) {
		if len(points) < 2 || sign == 0 {
			return
		}
		var d strings.Builder
		d.WriteString("M ")
		fmt.Fprintf(&d, "%.1f %.1f", xOf(points[0].At), zeroY)
		for _, p := range points {
			fmt.Fprintf(&d, " L %.1f %.1f", xOf(p.At), yOf(axis, p.Value))
		}
		fmt.Fprintf(&d, " L %.1f %.1f Z", xOf(points[len(points)-1].At), zeroY)
		if sign > 0 {
			fmt.Fprintf(b, `<path class="chart-area chart-area--charge chart-area--%s" d="%s"></path>`, cls, d.String())
		} else {
			fmt.Fprintf(b, `<path class="chart-area chart-area--discharge chart-area--%s" fill="url(#%s)" d="%s"></path>`, cls, html.EscapeString(patternID), d.String())
		}
	}
	signOf := func(v float64) int {
		if v > 0 {
			return 1
		}
		if v < 0 {
			return -1
		}
		return 0
	}
	var cross Point
	appendPoint := func(p Point) {
		sign := signOf(p.Value)
		if currentSign == 0 {
			currentSign = sign
			signPoints = []Point{p}
			return
		}
		if sign == currentSign || sign == 0 {
			signPoints = append(signPoints, p)
			return
		}
		// Interpolate the zero crossing between the last point and p.
		prev := signPoints[len(signPoints)-1]
		denom := prev.Value - p.Value
		frac := 0.0
		if denom != 0 {
			frac = prev.Value / denom
		}
		at := prev.At.Add(time.Duration(frac * float64(p.At.Sub(prev.At))))
		cross = Point{At: at, Value: 0, Valid: true}
		signPoints = append(signPoints, cross)
		flush(signPoints, currentSign)
		signPoints = []Point{cross, p}
		currentSign = sign
	}
	for _, p := range s.Points {
		if !p.Valid || math.IsNaN(p.Value) || math.IsInf(p.Value, 0) {
			if currentSign != 0 {
				flush(signPoints, currentSign)
			}
			signPoints = nil
			currentSign = 0
			continue
		}
		appendPoint(p)
	}
	if currentSign != 0 {
		flush(signPoints, currentSign)
	}
}

func renderMarker(b *strings.Builder, cx, cy float64, m Marker) {
	cls := "chart-marker chart-marker--" + safeClass(m.Class) + " chart-marker-shape--" + safeClass(m.Shape)
	tip := html.EscapeString(m.Label)
	size := 6.2
	shape := m.Shape
	if shape == "" {
		shape = "circle"
	}
	writePoly := func(points [][2]float64) {
		var sb strings.Builder
		for i, p := range points {
			if i > 0 {
				sb.WriteByte(' ')
			}
			fmt.Fprintf(&sb, "%.1f,%.1f", cx+p[0]*size, cy+p[1]*size)
		}
		fmt.Fprintf(b, `<polygon class="%s" data-tip="%s" points="%s"></polygon>`, cls, tip, sb.String())
	}
	switch shape {
	case "square":
		fmt.Fprintf(b, `<rect class="%s" data-tip="%s" x="%.1f" y="%.1f" width="%.1f" height="%.1f"></rect>`, cls, tip, cx-size*0.75, cy-size*0.75, size*1.5, size*1.5)
	case "triangle":
		writePoly([][2]float64{{0, -1}, {-0.95, 0.8}, {0.95, 0.8}})
	case "diamond":
		writePoly([][2]float64{{0, -1}, {0.85, 0}, {0, 1}, {-0.85, 0}})
	case "hex":
		writePoly([][2]float64{{-0.9, -0.5}, {0, -1}, {0.9, -0.5}, {0.9, 0.5}, {0, 1}, {-0.9, 0.5}})
	case "oct":
		writePoly([][2]float64{{-0.4, -0.95}, {0.4, -0.95}, {0.95, -0.4}, {0.95, 0.4}, {0.4, 0.95}, {-0.4, 0.95}, {-0.95, 0.4}, {-0.95, -0.4}})
	case "star":
		var pts [][2]float64
		for i := 0; i < 10; i++ {
			r := 1.0
			if i%2 == 1 {
				r = 0.45
			}
			ang := -math.Pi/2 + float64(i)*math.Pi/5
			pts = append(pts, [2]float64{math.Cos(ang) * r, math.Sin(ang) * r})
		}
		writePoly(pts)
	case "cross":
		fmt.Fprintf(b, `<path class="%s chart-marker--outline" data-tip="%s" d="M %.1f %.1f L %.1f %.1f M %.1f %.1f L %.1f %.1f"></path>`,
			cls, tip, cx-size*0.75, cy-size*0.75, cx+size*0.75, cy+size*0.75, cx+size*0.75, cy-size*0.75, cx-size*0.75, cy+size*0.75)
	case "plus":
		fmt.Fprintf(b, `<path class="%s chart-marker--outline" data-tip="%s" d="M %.1f %.1f L %.1f %.1f M %.1f %.1f L %.1f %.1f"></path>`,
			cls, tip, cx-size*0.85, cy, cx+size*0.85, cy, cx, cy-size*0.85, cx, cy+size*0.85)
	case "ring":
		fmt.Fprintf(b, `<circle class="%s chart-marker--outline" data-tip="%s" cx="%.1f" cy="%.1f" r="%.1f"></circle>`, cls, tip, cx, cy, size*0.72)
	default:
		fmt.Fprintf(b, `<circle class="%s" data-tip="%s" cx="%.1f" cy="%.1f" r="%.1f"></circle>`, cls, tip, cx, cy, size*0.72)
	}
}
