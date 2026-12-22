package web

import (
	"context"
	"encoding/json"
	"net/http"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/nugweb/vitawatt/internal/auth"
	"github.com/nugweb/vitawatt/internal/driver"
	"github.com/nugweb/vitawatt/internal/i18n"
	"github.com/nugweb/vitawatt/internal/metric"
	"github.com/nugweb/vitawatt/internal/status"
)

func review13BatteryOnlySource(now time.Time) status.Source {
	return fakeHomeSource{in: status.Input{
		Now: now,
		Values: map[metric.ID]float64{
			metric.BMSSOC: 53, metric.BMSVoltage: 26.87, metric.BMSCurrent: 8.1,
			metric.BMSPower: 217, metric.BMSTempMOSFET: 30, metric.BMSTempPack1: 31.4,
			metric.BMSTempPack2: 29.8, metric.BMSCellDelta: 0.014,
			metric.BMSRemainingAh: 53.2, metric.BMSCapacityAh: 100, metric.BMSSOH: 100,
		},
		Devices: []status.Device{{
			ID: "bms", Name: "Battery", Source: metric.BMS,
			State: driver.StateConnected, LastSuccess: now,
		}},
	}}
}

func TestReview13SidebarStickyThemeAndUserTriggerCSS(t *testing.T) {
	appCSS := readAsset(t, "css/app.css")
	componentsCSS := readAsset(t, "css/components.css")

	desktopNav := regexp.MustCompile(`(?s)@media \(min-width: 56rem\)\s*\{.*?\.nav\s*\{([^}]*)\}`).FindStringSubmatch(appCSS)
	if desktopNav == nil {
		t.Fatal("desktop .nav rule is missing")
	}
	navRule := desktopNav[1]
	if !strings.Contains(navRule, "position: sticky") || !strings.Contains(navRule, "top: var(--topbar-h)") {
		t.Errorf("desktop sidebar must stick below the top bar: %s", navRule)
	}
	if regexp.MustCompile(`inset:\s*auto`).MatchString(navRule) {
		t.Errorf("desktop sidebar must not reset top with inset: auto: %s", navRule)
	}
	sidebarSegmented := regexp.MustCompile(`(?s)\.nav__theme\s+\.segmented\s*\{([^}]*)\}`).FindStringSubmatch(appCSS)
	if sidebarSegmented == nil || !strings.Contains(sidebarSegmented[1], "width: 100%") ||
		!strings.Contains(sidebarSegmented[1], "display: flex") {
		t.Error("sidebar theme segmented control must span the full sidebar width")
	}
	sidebarButton := regexp.MustCompile(`(?s)\.nav__theme\s+\.segmented\s+\.btn\s*\{([^}]*)\}`).FindStringSubmatch(appCSS)
	if sidebarButton == nil || !strings.Contains(sidebarButton[1], "flex: 1") {
		t.Error("sidebar theme segments must share the width equally")
	}
	segBase := regexp.MustCompile(`(?s)\.segmented\s*\{([^}]*)\}`).FindStringSubmatch(componentsCSS)
	if segBase == nil || !strings.Contains(segBase[1], "overflow: hidden") || !strings.Contains(segBase[1], "var(--radius-md)") {
		t.Error("segmented control must clip to a token radius")
	}
	segButton := regexp.MustCompile(`(?s)\.segmented\s+\.btn\s*\{([^}]*)\}`).FindStringSubmatch(componentsCSS)
	if segButton == nil || !strings.Contains(segButton[1], "min-height: var(--hit)") {
		t.Error("segmented theme buttons must be at least 44 px tall")
	}
	segActive := regexp.MustCompile(`(?s)\.segmented\s+\.btn\[aria-pressed="true"\]\s*\{([^}]*)\}`).FindStringSubmatch(componentsCSS)
	if segActive == nil || !strings.Contains(segActive[1], "background: var(--surface-2)") || !strings.Contains(segActive[1], "color: var(--accent)") {
		t.Error("active theme segment needs a clear surface and accent color")
	}
	segFocus := regexp.MustCompile(`(?s)\.segmented\s+\.btn:focus-visible\s*\{([^}]*)\}`).FindStringSubmatch(componentsCSS)
	if segFocus == nil || !strings.Contains(segFocus[1], "outline: 3px solid var(--focus)") {
		t.Error("segmented theme buttons need a visible focus outline")
	}
	for _, block := range []*regexp.Regexp{
		regexp.MustCompile(`(?s)\.nav__theme-label\s*\{([^}]*)\}`),
		regexp.MustCompile(`(?s)\.nav-more__theme-label\s*\{([^}]*)\}`),
	} {
		m := block.FindStringSubmatch(appCSS)
		if m == nil || !strings.Contains(m[1], "font-size: var(--text-sm)") || !strings.Contains(m[1], "color: var(--muted)") {
			t.Error("the Color theme label must use text-sm and muted")
		}
	}

	trigger := regexp.MustCompile(`(?s)\.user-menu\s*>\s*\.user-menu__trigger\s*\{([^}]*)\}`).FindStringSubmatch(appCSS)
	if trigger == nil {
		t.Fatal("user menu trigger rule is missing")
	}
	for _, want := range []string{
		"border: 0", "background: transparent", "width: var(--hit)", "height: var(--hit)",
	} {
		if !strings.Contains(trigger[1], want) {
			t.Errorf("user menu trigger is missing %q", want)
		}
	}
	if !regexp.MustCompile(`(?s)\.user-menu\s*>\s*\.user-menu__trigger:hover\s*\{[^}]*background:\s*var\(--surface-2\)`).MatchString(appCSS) {
		t.Error("user menu trigger hover must use --surface-2")
	}
	if !regexp.MustCompile(`(?s)\.user-menu\[open\]\s*>\s*\.user-menu__trigger\s*\{[^}]*background:\s*var\(--surface-2\)[^}]*color:\s*var\(--accent\)`).MatchString(appCSS) {
		t.Error("open user menu trigger must use --surface-2 and the accent")
	}
	if !regexp.MustCompile(`(?s)\.user-menu\s*>\s*\.user-menu__trigger:focus-visible\s*\{[^}]*outline:\s*3px solid var\(--focus\)`).MatchString(appCSS) {
		t.Error("user menu trigger focus must use the 3 px focus token")
	}
	if !regexp.MustCompile(`(?s)\.btn\s*\{[^}]*border:\s*1px solid var\(--border-strong\)`).MatchString(componentsCSS) {
		t.Error("the shared .btn border must not be removed")
	}
}

func TestReview13HomeBatteryOnlyCardsFlowLinksAndUnconnected(t *testing.T) {
	now := time.Now().UTC()
	h := newTask11Harness(t, false, review13BatteryOnlySource(now), nil)
	admin := h.setupAdmin()
	adminCookie := h.loginCookie("admin", "correct horse battery")

	body := h.request(http.MethodGet, "http://example.test/", nil, adminCookie).Body.String()
	for _, want := range []string{
		`data-card="battery"`, `class="home-card__link" href="/battery"`,
		`data-field="voltage">26.87 V`, `data-field="power">Charging 217 W`,
		`data-field="temp">31.4 °C`, `data-field="cell_delta">0.014 V`,
		"53", "Charging.",
		`data-not-connected="solar"`, `data-not-connected="inverter"`, `data-not-connected="grid"`,
		"Not connected", `href="/settings#settings-devices-heading"`,
		`aria-label="Open battery page"`,
		`flow-node--solar flow-node--unknown`, `flow-node--neutral flow-node--unknown`,
		`flow-node--grid flow-node--unknown`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("battery-only home is missing %q", want)
		}
	}
	if got := strings.Count(body, `class="flow-node__link" href="/battery"`); got != 2 {
		t.Errorf("battery flow node links = %d, want 2 (wide and narrow)", got)
	}
	for _, absent := range []string{
		`data-card="solar"`, `data-card="load"`, `data-card="grid"`,
		`data-edge="solar"`, `data-edge="home"`, `data-edge="grid"`,
		"Solar 0 W", "Grid 0 W", "Home 0 W",
	} {
		if strings.Contains(body, absent) {
			t.Errorf("battery-only home must not contain %q", absent)
		}
	}
	// Inline <a> wrapping the battery flow node, not a wrapper around cards.
	if !regexp.MustCompile(`(?s)<a class="flow-node__link" href="/battery"[^>]*>\s*<g class="flow-node flow-node--battery`).MatchString(body) {
		t.Error("flow battery node must be an anchor to /battery")
	}

	// Viewers get the same data and battery link but no setup link.
	_, err := h.svc.CreateUser(context.Background(), admin, auth.NewUserInput{
		Username: "review13viewer", DisplayName: "Review Viewer", Password: "review13 viewer passphrase",
		Role: auth.RoleViewer, Language: "en", Timezone: "UTC",
	}, now, "127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	viewerCookie := h.loginCookie("review13viewer", "review13 viewer passphrase")
	viewerBody := h.request(http.MethodGet, "http://example.test/", nil, viewerCookie).Body.String()
	if !strings.Contains(viewerBody, `data-card="battery"`) || !strings.Contains(viewerBody, `href="/battery"`) {
		t.Error("viewer home must show the battery card and /battery link")
	}
	if strings.Contains(viewerBody, `/settings#settings-devices-heading`) || strings.Contains(viewerBody, `/wizard?step=1`) {
		t.Error("viewer home must not link to admin device setup")
	}
}

func TestReview13HomeBatteryWithoutSOCUsesVoltageAsPrimaryValue(t *testing.T) {
	now := time.Now().UTC()
	src := fakeHomeSource{in: status.Input{
		Now:    now,
		Values: map[metric.ID]float64{metric.BMSVoltage: 26.5},
		Devices: []status.Device{{
			ID: "bms", Source: metric.BMS, State: driver.StateConnected, LastSuccess: now,
		}},
	}}
	h := newAuthHarnessWithWeb(t, auth.Options{}, func(o *Options) { o.Home = src })
	h.setupAdmin()
	cookie := h.loginCookie("admin", "correct horse battery")
	body := h.request(http.MethodGet, "http://example.test/", nil, cookie).Body.String()
	if !strings.Contains(body, `data-card="battery"`) {
		t.Fatal("battery card must appear when voltage exists even without SOC")
	}
	if !strings.Contains(body, `data-field="value">26.50<`) || !strings.Contains(body, `data-field="unit">V<`) {
		t.Error("battery card must show voltage as the primary value when SOC is unknown")
	}
}

func TestReview13HomeStreamJSONIncludesBatteryFields(t *testing.T) {
	now := time.Now().UTC()
	report := status.Analyze(status.Input{
		Now: now,
		Values: map[metric.ID]float64{
			metric.BMSSOC: 53, metric.BMSVoltage: 26.87, metric.BMSPower: 217,
			metric.BMSTempPack1: 31.4, metric.BMSCellDelta: 0.014,
		},
		Devices: []status.Device{{ID: "bms", Source: metric.BMS, State: driver.StateConnected, LastSuccess: now}},
	})
	l := i18n.MustDefault().For("en", time.UTC)
	raw, err := json.Marshal(buildHomeView(l, report, true))
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	for _, want := range []string{
		`"fields"`, `"key":"voltage"`, `"key":"power"`, `"key":"temp"`, `"key":"cell_delta"`,
		`"inverter_known":false`, `"battery_known":true`, `"kind":"solar"`,
	} {
		if !strings.Contains(text, want) {
			t.Errorf("home SSE JSON is missing %s: %s", want, text)
		}
	}
	homeJS := readAsset(t, "js/home.js")
	if !strings.Contains(homeJS, "card.fields") || !strings.Contains(homeJS, `[data-field="`) {
		t.Error("home.js must update the new data-field values from SSE")
	}
}

func TestReview13BatteryPageCurrentConditionFirstAndLanguages(t *testing.T) {
	h := newSimHarness(t)
	admin := h.setupAdmin()
	cookie := h.loginCookie("admin", "correct horse battery")
	now := time.Now().UTC().Truncate(time.Second)
	insertSample(t, h.db, now, metric.BMS, map[metric.ID]float64{
		metric.BMSSOC: 62, metric.BMSVoltage: 25.8, metric.BMSPower: -130,
		metric.BMSCurrent: -5.0, metric.BMSRemainingAh: 124, metric.BMSCapacityAh: 200,
		metric.BMSTempMOSFET: 30, metric.BMSCellDelta: 0.02,
		metric.CellVoltage(1): 3.22, metric.CellVoltage(2): 3.24,
	})

	en := h.request(http.MethodGet, "http://example.test/battery", nil, cookie).Body.String()
	for _, want := range []string{
		`id="battery-now-heading"`, "Current condition", "Running on battery.",
		"Pack voltage", "25.80 V", "Power", "Using 130 W",
		"Remaining capacity", "124.0 Ah of 200 Ah",
	} {
		if !strings.Contains(en, want) {
			t.Errorf("English battery page is missing %q", want)
		}
	}
	if strings.Index(en, "Current condition") > strings.Index(en, "Battery cells") {
		t.Error("Current condition must come before Battery cells")
	}

	if _, err := h.svc.UpdatePreferences(context.Background(), admin, "id", "UTC", now, "127.0.0.1"); err != nil {
		t.Fatal(err)
	}
	id := h.request(http.MethodGet, "http://example.test/battery", nil, cookie).Body.String()
	for _, want := range []string{
		"Kondisi terkini", "Berjalan dengan baterai.", "Tegangan paket", "25,80 V",
		"Daya", "Memakai 130 W", "Kapasitas tersisa", "124,0 Ah dari 200 Ah",
	} {
		if !strings.Contains(id, want) {
			t.Errorf("Indonesian battery page is missing %q", want)
		}
	}
	if strings.Index(id, "Kondisi terkini") > strings.Index(id, "Sel baterai") {
		t.Error("Kondisi terkini must come before Sel baterai")
	}
}

func TestReview13NewTranslationsAndNoExternalRequests(t *testing.T) {
	b := i18n.MustDefault()
	keys := []string{
		"home.card.voltage", "home.card.power", "home.card.current", "home.card.temp_max",
		"home.card.cell_delta", "home.card.power_charging", "home.card.power_discharging",
		"home.card.battery_open", "home.not_connected.title", "home.not_connected.action",
		"battery.now.heading", "battery.now.soc", "battery.now.status_charging",
		"battery.now.status_discharging", "battery.now.status_idle", "battery.now.voltage",
		"battery.now.power", "battery.now.current", "battery.now.charging_power",
		"battery.now.discharging_power", "battery.now.remaining", "battery.now.remaining_of",
	}
	for _, key := range keys {
		for _, lang := range []string{"en", "id"} {
			text := b.T(lang, key)
			if text == "" || strings.Contains(text, "[[") || strings.ContainsRune(text, '—') {
				t.Errorf("%s/%s is missing, broken or has an em dash: %q", lang, key, text)
			}
		}
	}
	if got := b.T("id", "home.card.voltage"); got != "Tegangan" {
		t.Errorf("id home.card.voltage = %q, want Tegangan", got)
	}
	if got := b.T("id", "battery.now.voltage"); got != "Tegangan paket" {
		t.Errorf("id battery.now.voltage = %q, want Tegangan paket", got)
	}

	now := time.Now().UTC()
	h := newTask11Harness(t, false, review13BatteryOnlySource(now), nil)
	h.setupAdmin()
	cookie := h.loginCookie("admin", "correct horse battery")
	body := h.request(http.MethodGet, "http://example.test/", nil, cookie).Body.String()
	external := regexp.MustCompile(`(?i)(?:href|src|action|poster|srcset)\s*=\s*["']?\s*(?:https?:)?//`)
	if m := external.FindString(body); m != "" {
		t.Errorf("home page references an external host: %q", m)
	}
	if strings.Contains(body, "<style") || regexp.MustCompile(`\sstyle=`).MatchString(body) {
		t.Error("home page contains inline style")
	}
	for _, m := range regexp.MustCompile(`<script\b([^>]*)>(.*?)</script>`).FindAllStringSubmatch(body, -1) {
		if !strings.Contains(m[1], "src=") || strings.TrimSpace(m[2]) != "" {
			t.Errorf("home page contains an inline script: <script%s>%s</script>", m[1], m[2])
		}
	}
}

func TestBatteryFlowTextIdleBand(t *testing.T) {
	l := i18n.MustDefault().For("id", time.UTC)
	cases := []struct {
		name  string
		value float64
		unit  string
		idle  bool
	}{
		{"one watt step", 2, "W", true},
		{"idle edge watts", metric.BatteryIdleWatts, "W", true},
		{"charging watts", 5, "W", false},
		{"discharging watts", -5, "W", false},
		{"one current step", 0.1, "A", true},
		{"two current steps", 0.2, "A", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			decimals := 0
			if tc.unit == "A" {
				decimals = 1
			}
			got := batteryFlowText(l, tc.value, decimals, tc.unit, "home")
			plain := l.Quantity(tc.value, decimals, tc.unit)
			if tc.idle && got != plain {
				t.Errorf("idle reading %v %s rendered as %q, want plain %q", tc.value, tc.unit, got, plain)
			}
			if !tc.idle && got == plain {
				t.Errorf("flowing reading %v %s rendered without a direction: %q", tc.value, tc.unit, got)
			}
		})
	}
}
