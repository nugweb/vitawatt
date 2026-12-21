package web

import (
	"io/fs"
	"math"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// These tests enforce the design system's rules on the CSS itself: contrast,
// tokens as the single source of color, and the list of things VitaWatt does
// not do (decorative gradients, glass effects).

func readAsset(t *testing.T, name string) string {
	t.Helper()
	b, err := fs.ReadFile(assetFiles, "assets/"+name)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

var hexVar = regexp.MustCompile(`--([a-z0-9-]+):\s*(#[0-9a-fA-F]{6})\s*;`)

// themeBlocks returns the hex color variables of the light palette and of the
// two dark palette copies in tokens.css.
func themeBlocks(t *testing.T) (light, darkMedia, darkAttr map[string]string) {
	t.Helper()
	css := readAsset(t, "css/tokens.css")

	lightStart := strings.Index(css, ":root {")
	mediaStart := strings.Index(css, "@media (prefers-color-scheme: dark)")
	attrStart := strings.Index(css, `:root[data-theme="dark"]`)
	reduceStart := strings.Index(css, "@media (prefers-reduced-motion")
	if lightStart < 0 || mediaStart < 0 || attrStart < 0 || reduceStart < 0 {
		t.Fatal("tokens.css must contain the light, dark-media, dark-attribute and reduced-motion blocks")
	}
	parse := func(s string) map[string]string {
		m := map[string]string{}
		for _, v := range hexVar.FindAllStringSubmatch(s, -1) {
			m[v[1]] = strings.ToLower(v[2])
		}
		return m
	}
	return parse(css[lightStart:mediaStart]), parse(css[mediaStart:attrStart]), parse(css[attrStart:reduceStart])
}

func luminance(hex string) float64 {
	chan8 := func(s string) float64 {
		v, _ := strconv.ParseUint(s, 16, 8)
		c := float64(v) / 255
		if c <= 0.03928 {
			return c / 12.92
		}
		return math.Pow((c+0.055)/1.055, 2.4)
	}
	h := strings.TrimPrefix(hex, "#")
	return 0.2126*chan8(h[0:2]) + 0.7152*chan8(h[2:4]) + 0.0722*chan8(h[4:6])
}

func contrast(a, b string) float64 {
	la, lb := luminance(a), luminance(b)
	if la < lb {
		la, lb = lb, la
	}
	return (la + 0.05) / (lb + 0.05)
}

type pair struct {
	fg, bg string
	min    float64
}

func contrastPairs() []pair {
	// WCAG 2.2 AA: 4.5:1 for text, 3:1 for graphics and UI component boundaries.
	ps := []pair{
		{"text", "bg", 4.5}, {"text", "surface", 4.5}, {"text", "surface-2", 4.5},
		{"muted", "bg", 4.5}, {"muted", "surface", 4.5}, {"muted", "surface-2", 4.5},
		{"on-accent", "accent", 4.5}, {"link", "surface", 4.5}, {"link", "bg", 4.5}, {"accent", "surface", 4.5},
		{"focus", "bg", 3}, {"focus", "surface", 3},
		{"border-strong", "surface", 3}, {"border-strong", "bg", 3},
	}
	for _, k := range []string{"solar", "battery", "grid", "load"} {
		ps = append(ps,
			pair{k + "-ink", "surface", 4.5}, pair{k + "-ink", "bg", 4.5}, pair{k + "-ink", k + "-tint", 4.5},
			pair{k + "-fill", "surface", 3}, pair{k + "-fill", "bg", 3})
	}
	for _, k := range []string{"ok", "info", "warn", "danger"} {
		ps = append(ps,
			pair{k + "-ink", k + "-tint", 4.5}, pair{k + "-ink", "surface", 4.5}, pair{k + "-ink", "bg", 4.5})
	}
	return ps
}

func TestContrastMeetsWCAGAA(t *testing.T) {
	light, darkMedia, _ := themeBlocks(t)
	// darkMedia only repeats the dark variables; merge over light for lookups.
	dark := map[string]string{}
	for k, v := range light {
		dark[k] = v
	}
	for k, v := range darkMedia {
		dark[k] = v
	}
	for name, palette := range map[string]map[string]string{"light": light, "dark": dark} {
		for _, p := range contrastPairs() {
			fg, ok1 := palette[p.fg]
			bg, ok2 := palette[p.bg]
			if !ok1 || !ok2 {
				t.Errorf("%s: token --%s or --%s is not defined", name, p.fg, p.bg)
				continue
			}
			if got := contrast(fg, bg); got < p.min {
				t.Errorf("%s: --%s (%s) on --%s (%s) has contrast %.2f, needs %.1f", name, p.fg, fg, p.bg, bg, got, p.min)
			}
		}
	}
}

func TestContrastCheckerIsCorrect(t *testing.T) {
	// Known values: black on white is 21:1, and identical colors are 1:1.
	if got := contrast("#000000", "#ffffff"); math.Abs(got-21) > 0.01 {
		t.Errorf("black/white = %.2f, want 21", got)
	}
	if got := contrast("#777777", "#777777"); math.Abs(got-1) > 0.001 {
		t.Errorf("same color = %.2f, want 1", got)
	}
	if got := contrast("#767676", "#ffffff"); got < 4.5 || got > 4.6 {
		t.Errorf("#767676 on white = %.2f, want about 4.54", got)
	}
}

func TestBothDarkPaletteCopiesAreIdentical(t *testing.T) {
	_, darkMedia, darkAttr := themeBlocks(t)
	if len(darkMedia) == 0 || len(darkAttr) == 0 {
		t.Fatal("dark palette is empty")
	}
	for k, v := range darkAttr {
		if darkMedia[k] != v {
			t.Errorf("--%s differs between the system-dark and explicit-dark blocks: %q vs %q", k, darkMedia[k], v)
		}
	}
	for k := range darkMedia {
		if _, ok := darkAttr[k]; !ok {
			t.Errorf("--%s exists only in the system-dark block", k)
		}
	}
}

func TestDarkPaletteOverridesEveryColorToken(t *testing.T) {
	light, _, darkAttr := themeBlocks(t)
	for k := range light {
		if _, ok := darkAttr[k]; !ok {
			t.Errorf("--%s has a light value but no dark value", k)
		}
	}
}

var (
	literalColor = regexp.MustCompile(`#[0-9a-fA-F]{3,8}\b|\brgba?\(|\bhsla?\(`)
	cssComment   = regexp.MustCompile(`(?s)/\*.*?\*/`)
)

func TestComponentCSSHasNoLiteralColors(t *testing.T) {
	for _, name := range []string{"css/base.css", "css/components.css", "css/app.css", "css/chart.css"} {
		css := cssComment.ReplaceAllString(readAsset(t, name), "")
		if m := literalColor.FindString(css); m != "" {
			t.Errorf("%s contains the literal color %q; use a token from tokens.css", name, m)
		}
	}
}

func TestForbiddenVisualPatterns(t *testing.T) {
	banned := []string{"linear-gradient(", "radial-gradient(", "conic-gradient(", "backdrop-filter", "text-shadow"}
	for _, name := range []string{"css/tokens.css", "css/base.css", "css/components.css", "css/app.css", "css/chart.css"} {
		css := cssComment.ReplaceAllString(readAsset(t, name), "")
		for _, b := range banned {
			if strings.Contains(css, b) {
				t.Errorf("%s uses %q, which the design rules forbid", name, b)
			}
		}
	}
}

func TestMeasuredValuesUseTabularFigures(t *testing.T) {
	base := readAsset(t, "css/base.css")
	if !strings.Contains(base, "font-variant-numeric: tabular-nums") {
		t.Error("base.css must set tabular figures on the body")
	}
	if !regexp.MustCompile(`(?s)\.num\s*\{[^}]*tabular-nums`).MatchString(base) {
		t.Error(".num must use tabular figures")
	}
	comp := readAsset(t, "css/components.css")
	if !regexp.MustCompile(`(?s)\.stat__value\s*\{[^}]*tabular-nums`).MatchString(comp) {
		t.Error(".stat__value must use tabular figures")
	}
}

func TestMotionRespectsReducedMotionPreference(t *testing.T) {
	tokens := readAsset(t, "css/tokens.css")
	if !regexp.MustCompile(`(?s)prefers-reduced-motion:\s*reduce\)\s*\{[^}]*--dur-base:\s*0ms`).MatchString(tokens) {
		t.Error("tokens.css must zero the motion durations under prefers-reduced-motion")
	}
	comp := readAsset(t, "css/components.css")
	if strings.Count(comp, "animation:") > 0 && !regexp.MustCompile(`(?s)prefers-reduced-motion:\s*reduce\)\s*\{[^}]*animation:\s*none`).MatchString(comp) {
		t.Error("components.css has animations but no reduced-motion override")
	}
}

func TestNoFixedWidthsThatBreakPhones(t *testing.T) {
	// Outside media queries, no min-width may exceed a 360 px phone.
	re := regexp.MustCompile(`min-width:\s*(\d+)px`)
	for _, name := range []string{"css/base.css", "css/components.css", "css/app.css", "css/chart.css"} {
		css := cssComment.ReplaceAllString(readAsset(t, name), "")
		for _, m := range re.FindAllStringSubmatch(css, -1) {
			if n, _ := strconv.Atoi(m[1]); n > 340 {
				t.Errorf("%s has min-width: %dpx, wider than a phone", name, n)
			}
		}
	}
	if !strings.Contains(readAsset(t, "css/components.css"), ".table-wrap") {
		t.Error("tables must scroll inside a wrapper instead of widening the page")
	}
}

func cssRule(t *testing.T, css, selector string) string {
	t.Helper()
	re := regexp.MustCompile(`(?m)^` + regexp.QuoteMeta(selector) + `\s*\{([^}]*)\}`)
	m := re.FindStringSubmatch(css)
	if m == nil {
		t.Fatalf("CSS rule %q not found", selector)
	}
	return m[1]
}

func cssZIndex(t *testing.T, block, selector string) int {
	t.Helper()
	m := regexp.MustCompile(`z-index:\s*(\d+)`).FindStringSubmatch(block)
	if m == nil {
		t.Fatalf("%s has no z-index", selector)
	}
	n, err := strconv.Atoi(m[1])
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func TestChartDataTableStickyRules(t *testing.T) {
	tokens := readAsset(t, "css/tokens.css")
	if !regexp.MustCompile(`--table-max-h:\s*[0-9.]+rem\s*;`).MatchString(tokens) {
		t.Error("tokens.css must define --table-max-h in rem")
	}
	comp := cssComment.ReplaceAllString(readAsset(t, "css/components.css"), "")

	wrap := cssRule(t, comp, ".table-wrap--data")
	if !strings.Contains(wrap, "max-height: var(--table-max-h)") {
		t.Error(".table-wrap--data must cap its height with var(--table-max-h)")
	}
	if !strings.Contains(wrap, "overflow: auto") {
		t.Error(".table-wrap--data must scroll on both axes with overflow: auto")
	}
	if !regexp.MustCompile(`\.table-wrap--data:focus-visible\s*\{[^}]*outline:\s*3px solid var\(--focus\)`).MatchString(comp) {
		t.Error(".table-wrap--data needs a visible focus outline")
	}
	table := cssRule(t, comp, ".table-wrap--data .table")
	if !strings.Contains(table, "border-collapse: separate") || !strings.Contains(table, "border-spacing: 0") {
		t.Error("sticky data tables must use border-collapse: separate and border-spacing: 0")
	}

	head := cssRule(t, comp, ".table-wrap--data thead th")
	if !strings.Contains(head, "position: sticky") || !strings.Contains(head, "top: 0") {
		t.Error("thead th must stick to the top")
	}
	if !regexp.MustCompile(`background:\s*var\(--surface(-2)?\)`).MatchString(head) {
		t.Error("thead th must have an opaque surface token background")
	}
	row := cssRule(t, comp, `.table-wrap--data tbody th[scope="row"]`)
	if !strings.Contains(row, "position: sticky") || !strings.Contains(row, "left: 0") {
		t.Error("row header th[scope=row] must stick to the left")
	}
	if !regexp.MustCompile(`background:\s*var\(--surface(-2)?\)`).MatchString(row) {
		t.Error("row header th must have an opaque surface token background")
	}
	if !strings.Contains(row, "white-space: nowrap") || !regexp.MustCompile(`min-width:\s*[0-9.]+rem`).MatchString(row) {
		t.Error("row header th must stay on one line with a sensible minimum width")
	}
	if !strings.Contains(row, "box-shadow") || !strings.Contains(row, "inset") {
		t.Error("row header th must draw its right divider with an inset box-shadow")
	}
	corner := cssRule(t, comp, ".table-wrap--data thead th:first-child")
	if !strings.Contains(corner, "left: 0") {
		t.Error("the corner cell must stick to the left as well")
	}
	headZ := cssZIndex(t, head, "thead th")
	rowZ := cssZIndex(t, row, "row header th")
	cornerZ := cssZIndex(t, corner, "corner th")
	if rowZ <= 0 || cornerZ <= headZ || cornerZ <= rowZ {
		t.Errorf("corner z-index %d must be above header %d and row header %d", cornerZ, headZ, rowZ)
	}
}

func TestEverySwatchHasATokenAndAClass(t *testing.T) {
	light, _, _ := themeBlocks(t)
	app := readAsset(t, "css/app.css")
	sorted := append([]string(nil), styleguideTokens...)
	sort.Strings(sorted)
	for _, tok := range sorted {
		if _, ok := light[tok]; !ok {
			t.Errorf("styleguide shows --%s but tokens.css does not define it", tok)
		}
		if !strings.Contains(app, ".sg-chip--"+tok+" ") {
			t.Errorf("app.css has no swatch class for --%s", tok)
		}
	}
}
