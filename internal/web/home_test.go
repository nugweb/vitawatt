package web

import (
	"bufio"
	"context"
	"encoding/json"
	"html"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nugweb/vitawatt/internal/auth"
	"github.com/nugweb/vitawatt/internal/clock"
	"github.com/nugweb/vitawatt/internal/driver"
	"github.com/nugweb/vitawatt/internal/driver/simulator"
	"github.com/nugweb/vitawatt/internal/i18n"
	"github.com/nugweb/vitawatt/internal/metric"
	"github.com/nugweb/vitawatt/internal/status"
)

type staticSource struct {
	in status.Input
}

func (s *staticSource) Snapshot(context.Context) (status.Input, error) { return s.in, nil }

type mutableSource struct {
	mu sync.Mutex
	in status.Input
}

func (s *mutableSource) Snapshot(context.Context) (status.Input, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.in, nil
}

func (s *mutableSource) Set(in status.Input) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.in = in
}

func simulatorInput(t *testing.T, at time.Time, scenario simulator.Scenario) status.Input {
	t.Helper()
	world := simulator.NewWorld(simulator.Options{
		Seed: 42, Clock: clock.NewFake(at), Location: time.UTC, InitialSOC: 0.6,
	})
	if scenario != "" {
		world.SetScenario(scenario, true)
	}
	sample := world.Sample(at)
	values := map[metric.ID]float64{}
	for id, v := range sample.Inverter {
		values[id] = v
	}
	for id, v := range sample.BMS {
		values[id] = v
	}
	return status.Input{
		Now: at, Values: values, Demo: true,
		Devices: []status.Device{
			{ID: "sim-inverter", Name: "Simulated inverter", Source: metric.Inverter, State: driver.StateConnected, LastSuccess: at},
			{ID: "sim-bms", Name: "Simulated BMS", Source: metric.BMS, State: driver.StateConnected, LastSuccess: at},
		},
		AvgLoadW: 420, AvgLoadKnown: true,
		Production:  status.EnergyValue{Available: true, Wh: 5000},
		Consumption: status.EnergyValue{Available: true, Wh: 10000},
	}
}

func TestHomeWithSimulatorShowsStatusFlowCardsAndDemo(t *testing.T) {
	at := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	input := simulatorInput(t, at, "")
	src := &staticSource{in: input}
	h := newAuthHarnessWithWeb(t, auth.Options{}, func(o *Options) { o.Home = src })
	admin := h.setupAdmin()
	cookie := h.loginCookie("admin", "correct horse battery")
	rec := h.request(http.MethodGet, "http://example.test/", nil, cookie)
	if rec.Code != http.StatusOK {
		t.Fatalf("home = %d body=%s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	for _, want := range []string{
		`lang="en"`, "Demo mode", "simulated data",
		`data-card="solar"`, `data-card="load"`, `data-card="battery"`, `data-card="grid"`,
		`data-status`, "flow-edge", `<svg class="flow flow--wide" viewBox="0 0 540 340" preserveAspectRatio="xMidYMid meet" role="img" aria-labelledby="flow-title flow-desc">`,
		`<svg class="flow flow--narrow" viewBox="0 0 280 450" preserveAspectRatio="xMidYMid meet" role="img" aria-labelledby="flow-title-narrow flow-desc-narrow">`,
		"<title id=\"flow-title\">Energy flow</title>", "<desc id=\"flow-desc\">Energy flow:",
		"Today: 5.00 kWh. Solar covered 50% of home use today.",
		"Charging.", "Inverter mode:", "Running on solar and battery",
		`class="help-btn"`, "css/flow.css", "js/home.js",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("home page missing %q", want)
		}
	}
	if regexp.MustCompile(`data-card="battery"[\s\S]*?left at the current load`).MatchString(body) {
		t.Error("charging battery card must not show usage time left")
	}
	if regexp.MustCompile(`data-card="solar"[\s\S]*?data-field="value">[^<]+<`).FindString(body) == "" {
		t.Error("solar card has no value")
	}
	if !regexp.MustCompile(`class="[^"]*flow-edge--active[^"]*" data-edge="solar"`).MatchString(body) {
		t.Error("solar flow should be active at noon")
	}
	if got := strings.Count(body, `class="help-btn"`); got != 4 {
		t.Errorf("help buttons = %d, want 4 (three stat cards and one flow diagram help)", got)
	}
	if strings.Count(body, `flow-help-watt`) != 2 || strings.Contains(body, `flow-help-energy`) {
		t.Error("the flow card should have exactly one contextual help button")
	}
	flowCSS := readAsset(t, "css/flow.css")
	if !strings.Contains(flowCSS, "max-width: 40rem") || !strings.Contains(flowCSS, "min-width: 56rem") || !strings.Contains(flowCSS, ".flow--narrow") {
		t.Error("flow diagram CSS must cap width and switch to the narrow layout on phones")
	}
	if !regexp.MustCompile(`data-edge="solar"[^>]*stroke-width="[1-9]`).MatchString(body) {
		t.Error("active solar flow should have a positive stroke width")
	}

	// The account language wins over cookies: an admin saved as Indonesian
	// gets Indonesian without any language cookie or Accept-Language header.
	if _, err := h.svc.UpdatePreferences(context.Background(), admin, "id", "UTC", time.Now(), "127.0.0.1"); err != nil {
		t.Fatal(err)
	}
	idRec := h.request(http.MethodGet, "http://example.test/", nil, cookie)
	idBody := idRec.Body.String()
	for _, want := range []string{`<html lang="id"`, "Panel surya", "5,00 kWh", "Semua normal", "Panel sedang mengisi baterai", "Memakai surya dan baterai", "Hari ini: 5,00 kWh. Surya memenuhi 50% kebutuhan rumah hari ini."} {
		if !strings.Contains(idBody, want) {
			t.Errorf("Indonesian home page missing %q", want)
		}
	}
	if regexp.MustCompile(`data-card="battery"[\s\S]*?Sekitar [^<]*pada beban saat ini`).MatchString(idBody) {
		t.Error("Indonesian charging battery card must not show usage time left")
	}
}

func TestHomePartialMetricsHideUnsupportedCards(t *testing.T) {
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	src := &staticSource{in: status.Input{
		Now:     now,
		Values:  map[metric.ID]float64{metric.PVPower: 650},
		Devices: []status.Device{{ID: "inv", Source: metric.Inverter, State: driver.StateConnected, LastSuccess: now}},
	}}
	h := newAuthHarnessWithWeb(t, auth.Options{}, func(o *Options) { o.Home = src })
	h.setupAdmin()
	cookie := h.loginCookie("admin", "correct horse battery")
	body := h.request(http.MethodGet, "http://example.test/", nil, cookie).Body.String()
	if !strings.Contains(body, `data-card="solar"`) {
		t.Error("solar card should be present when PV power is reported")
	}
	for _, absent := range []string{`data-card="load"`, `data-card="battery"`, `data-card="grid"`} {
		if strings.Contains(body, absent) {
			t.Errorf("unsupported metric card %s should be hidden", absent)
		}
	}
	if regexp.MustCompile(`data-card="(load|battery|grid)"`).MatchString(body) {
		t.Error("unsupported cards appeared in markup")
	}
	if strings.Contains(body, "Home 0 W") || strings.Contains(body, "Battery idle") || strings.Contains(body, "Grid 0 W") {
		t.Error("flow diagram invented numbers for unsupported metrics")
	}
}

func TestHomeStaleDataIsMarked(t *testing.T) {
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	input := simulatorInput(t, now, "")
	input.Now = now
	for i := range input.Devices {
		input.Devices[i].State = driver.StateStale
		input.Devices[i].LastSuccess = now.Add(-25 * time.Second)
	}
	src := &staticSource{in: input}
	h := newAuthHarnessWithWeb(t, auth.Options{}, func(o *Options) { o.Home = src })
	h.setupAdmin()
	cookie := h.loginCookie("admin", "correct horse battery")
	body := h.request(http.MethodGet, "http://example.test/", nil, cookie).Body.String()
	if !strings.Contains(body, "The data is less than a minute old") {
		t.Error("stale home page should show the stale message")
	}
	if !strings.Contains(body, `banner banner--warn`) {
		t.Error("stale home page should show a warning banner")
	}
}

func TestHomeShowsPerDeviceStatusWhenConfiguredDevicesHaveNoData(t *testing.T) {
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	src := &staticSource{in: status.Input{
		Now: now,
		Devices: []status.Device{
			{ID: "bms", Name: "Battery", Source: metric.BMS, State: driver.StateDisconnected, Err: "not connected yet"},
			{ID: "inv", Name: "Inverter", Source: metric.Inverter, State: driver.StateDisconnected, Err: "ant-ble: device is already connected to another client; disconnect the desktop or phone BMS app and try again"},
			{ID: "probe", Name: "Probe sensor", Source: metric.BMS, State: driver.StateStale, LastSuccess: now.Add(-30 * time.Second)},
		},
	}}
	h := newAuthHarnessWithWeb(t, auth.Options{}, func(o *Options) { o.Home = src })
	admin := h.setupAdmin()
	cookie := h.loginCookie("admin", "correct horse battery")

	body := h.request(http.MethodGet, "http://example.test/", nil, cookie).Body.String()
	if strings.Contains(body, "No devices yet") {
		t.Error("configured devices without readings must not show the no-device state")
	}
	for _, want := range []string{
		"Devices", "Battery", "Inverter", "Probe sensor",
		"Connecting", "Waiting for the first reading from this device.",
		"Disconnected", "The device is connected to another app.",
		"Stale",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("English home device status missing %q", want)
		}
	}
	if strings.ContainsRune(body, '—') {
		t.Error("English home device status contains an em dash")
	}

	if _, err := h.svc.UpdatePreferences(context.Background(), admin, "id", "UTC", time.Now(), "127.0.0.1"); err != nil {
		t.Fatal(err)
	}
	idBody := h.request(http.MethodGet, "http://example.test/", nil, cookie).Body.String()
	if strings.Contains(idBody, "Belum ada perangkat") {
		t.Error("configured devices without readings must not show the Indonesian no-device state")
	}
	for _, want := range []string{
		"Perangkat", "Baterai", "Menghubungkan", "Menunggu bacaan pertama dari perangkat ini.",
		"Terputus", "Perangkat tersambung ke aplikasi lain.", "Basi",
	} {
		if !strings.Contains(idBody, want) {
			t.Errorf("Indonesian home device status missing %q", want)
		}
	}
	if strings.ContainsRune(idBody, '—') {
		t.Error("Indonesian home device status contains an em dash")
	}
}

func TestHomeStreamRequiresLoginAndPushesUpdates(t *testing.T) {
	at := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	src := &mutableSource{in: simulatorInput(t, at, "")}
	h := newAuthHarnessWithWeb(t, auth.Options{}, func(o *Options) {
		o.Home = src
		o.HomeRefresh = 10 * time.Millisecond
	})
	h.setupAdmin()

	rec := h.rawRequest(http.MethodGet, "http://example.test/events/stream", nil)
	if rec.Code != http.StatusFound || !strings.HasPrefix(rec.Header().Get("Location"), "/login") {
		t.Fatalf("unauthenticated stream = %d %q", rec.Code, rec.Header().Get("Location"))
	}

	cookie := h.loginCookie("admin", "correct horse battery")
	srv := httptest.NewServer(h.h)
	defer srv.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/events/stream", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.AddCookie(cookie)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		t.Fatalf("stream status=%d content-type=%q", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	reader := bufio.NewReader(resp.Body)
	readUpdate := func() homeView {
		t.Helper()
		for {
			line, err := reader.ReadString('\n')
			if err != nil {
				t.Fatalf("read stream: %v", err)
			}
			if strings.HasPrefix(line, "data: ") {
				var view homeView
				if err := json.Unmarshal([]byte(strings.TrimSpace(strings.TrimPrefix(line, "data: "))), &view); err != nil {
					t.Fatalf("decode stream event: %v", err)
				}
				return view
			}
		}
	}
	first := readUpdate()
	if !strings.Contains(first.ConditionText, "Everything is normal") || len(first.Cards) != 4 || first.StatusLevel != "ok" {
		t.Fatalf("first stream event = %+v", first)
	}

	// Change the source to a fault; the next event must push the new status
	// without the client reloading.
	src.Set(simulatorInput(t, at, simulator.ScenarioInverterFault))
	deadline := time.Now().Add(2 * time.Second)
	for {
		view := readUpdate()
		if view.StatusLevel == "danger" && strings.Contains(view.ConditionText, "fault") {
			if view.StatusIcon != "octagon-alert" {
				t.Errorf("fault icon = %q", view.StatusIcon)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("stream did not push fault update, last=%+v", view)
		}
	}
	_, _ = io.ReadAll(io.LimitReader(resp.Body, 0))
}

func TestLearnPageListsAllTermsInBothLanguages(t *testing.T) {
	h := newAuthHarness(t, auth.Options{})
	admin := h.setupAdmin()
	cookie := h.loginCookie("admin", "correct horse battery")
	bundle := i18n.MustDefault()
	for _, lang := range []string{"en", "id"} {
		if _, err := h.svc.UpdatePreferences(context.Background(), admin, lang, "UTC", time.Now(), "127.0.0.1"); err != nil {
			t.Fatal(err)
		}
		rec := h.request(http.MethodGet, "http://example.test/learn", nil, cookie)
		if rec.Code != http.StatusOK {
			t.Fatalf("learn %s = %d body=%s", lang, rec.Code, rec.Body.String())
		}
		body := rec.Body.String()
		unescaped := html.UnescapeString(body)
		if strings.Count(body, `<article class="card stack">`) != len(i18n.GlossaryTerms) {
			t.Errorf("%s learn page term count = %d", lang, strings.Count(body, `<article class="card stack">`))
		}
		for _, term := range i18n.GlossaryTerms {
			if name := bundle.T(lang, "glossary.term."+term+".name"); !strings.Contains(unescaped, name) {
				t.Errorf("%s learn page missing term %q", lang, name)
			}
			if meaning := bundle.T(lang, "glossary.term."+term+".meaning"); !strings.Contains(unescaped, meaning) {
				t.Errorf("%s learn page missing meaning for %q", lang, term)
			}
		}
	}
}

func TestHomeMarkupAndMotionAccessibility(t *testing.T) {
	at := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	src := &staticSource{in: simulatorInput(t, at, "")}
	h := newAuthHarnessWithWeb(t, auth.Options{}, func(o *Options) { o.Home = src })
	h.setupAdmin()
	cookie := h.loginCookie("admin", "correct horse battery")
	body := h.request(http.MethodGet, "http://example.test/", nil, cookie).Body.String()
	if n := strings.Count(body, "<h1"); n != 1 {
		t.Errorf("home page has %d h1, want 1", n)
	}
	if strings.Index(body, "<h1") > strings.Index(body, "<h2") {
		t.Error("heading order must start with h1")
	}
	if !strings.Contains(body, `<main id="main"`) || !strings.Contains(body, `<nav class="nav"`) {
		t.Error("home page landmarks missing")
	}
	if !strings.Contains(body, `aria-labelledby="flow-title flow-desc"`) {
		t.Error("diagram needs accessible title and description")
	}
	if !strings.Contains(body, `data-status-label`) {
		t.Error("status needs a text label in addition to color and icon")
	}
	flowCSS := readAsset(t, "css/flow.css")
	if !strings.Contains(flowCSS, "prefers-reduced-motion: reduce") || !strings.Contains(flowCSS, "animation: none") {
		t.Error("flow animation must stop under prefers-reduced-motion")
	}
	homeJS := readAsset(t, "js/home.js")
	if !strings.Contains(homeJS, "EventSource") || !strings.Contains(homeJS, "onerror") {
		t.Error("home.js must reconnect and report connection loss")
	}
	for _, name := range []string{"css/base.css", "css/components.css", "css/app.css", "css/flow.css"} {
		css := cssComment.ReplaceAllString(readAsset(t, name), "")
		if literalColor.MatchString(css) {
			t.Errorf("%s contains a literal color outside tokens.css", name)
		}
	}
}
