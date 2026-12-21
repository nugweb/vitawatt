package web

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nugweb/vitawatt/internal/auth"
	"github.com/nugweb/vitawatt/internal/clock"
	"github.com/nugweb/vitawatt/internal/device"
	"github.com/nugweb/vitawatt/internal/driver"
	"github.com/nugweb/vitawatt/internal/driver/simulator"
	"github.com/nugweb/vitawatt/internal/driver/simulator/pi30serial"
	"github.com/nugweb/vitawatt/internal/events"
	"github.com/nugweb/vitawatt/internal/settings"
	"github.com/nugweb/vitawatt/internal/store"
)

type pi30SimState struct {
	mu             sync.Mutex
	world          *simulator.World
	priority       string
	utilityCurrent string
	ignoreWrites   bool
	records        []string
}

func newPI30SimState(t *testing.T) (*pi30SimState, *pi30serial.Server) {
	t.Helper()
	now := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	world := simulator.NewWorld(simulator.Options{Seed: 1, Clock: clock.NewFake(now), Location: time.UTC, InitialSOC: 0.6})
	state := &pi30SimState{world: world, priority: "0", utilityCurrent: "30"}
	server, err := pi30serial.Start(pi30serial.Options{World: world, Responder: state.respond})
	if err != nil {
		t.Skipf("pty not available: %v", err)
	}
	t.Cleanup(func() { _ = server.Close() })
	return state, server
}

func (s *pi30SimState) respond(cmd string) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case cmd == "QPIRI":
		base, ok := s.world.PI30Response(cmd)
		if !ok {
			return "NAK", false
		}
		fields := strings.Fields(base)
		fields[13] = s.utilityCurrent
		fields[16] = s.priority
		return strings.Join(fields, " "), true
	case len(cmd) == 5 && strings.HasPrefix(cmd, "POP0") && cmd[4] >= '0' && cmd[4] <= '2':
		s.records = append(s.records, cmd)
		if !s.ignoreWrites {
			s.priority = cmd[4:5]
		}
		return "ACK", true
	case strings.HasPrefix(cmd, "MUCHGC") && len(cmd) == 9:
		n, err := strconv.Atoi(cmd[6:])
		if err != nil || n < 0 || n > 120 {
			return "NAK", false
		}
		s.records = append(s.records, cmd)
		if !s.ignoreWrites {
			s.utilityCurrent = strconv.Itoa(n)
		}
		return "ACK", true
	default:
		return s.world.PI30Response(cmd)
	}
}

func (s *pi30SimState) sent() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.records...)
}

func newDeviceSettingsHarness(t *testing.T, verification func(string, driver.Setting) driver.Support) (*webHarness, *settings.Service, *clock.Fake) {
	t.Helper()
	ctx := context.Background()
	dir := t.TempDir()
	db, err := store.Open(store.Path(dir, false))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if _, err := db.Migrate(ctx, filepath.Join(dir, "backups")); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	clk := clock.NewFake(now)
	authSvc := auth.NewService(db, auth.Options{
		Clock: clk, Sleep: func(context.Context, time.Duration) bool { return true },
	})
	log := slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil))
	inverterSvc := settings.NewService(settings.Options{
		DB: db, Auth: authSvc, Log: log, Now: clk.Now, Verification: verification,
	})
	rt, err := NewRouter(Options{
		Location: time.UTC, Log: log, Auth: authSvc,
		InverterSettings: inverterSvc, Devices: device.DefaultServices(false),
	})
	if err != nil {
		t.Fatal(err)
	}
	return &webHarness{t: t, h: rt, router: rt, svc: authSvc, db: db, dir: dir, clk: clk}, inverterSvc, clk
}

func saveTestInverter(t *testing.T, h *webHarness, port string) {
	t.Helper()
	if _, err := device.Save(context.Background(), h.db, device.Config{
		ID: "inv-1", Name: "Test inverter", Kind: device.KindInverter, Driver: "pi30",
		Params: map[string]string{"port": port},
	}, h.clk.Now()); err != nil {
		t.Fatal(err)
	}
}

func TestInverterSettingsDefaultDisabledAndViewerReadOnly(t *testing.T) {
	sim, server := newPI30SimState(t)
	h, _, _ := newDeviceSettingsHarness(t, nil) // default: unverified, switch off
	admin := h.setupAdmin()
	saveTestInverter(t, h, server.Path())
	adminCookie := h.loginCookie("admin", "correct horse battery")

	rec := h.request(http.MethodGet, "http://example.test/inverter", nil, adminCookie)
	if rec.Code != http.StatusOK {
		t.Fatalf("inverter page = %d body=%s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, "PLN first (utility priority)") || !strings.Contains(body, "30 A") {
		t.Errorf("current values missing: %s", body)
	}
	if !strings.Contains(body, "disabled") || !strings.Contains(body, "not verified for this device model") || !strings.Contains(body, "turned off in Settings") {
		t.Errorf("disabled controls/reasons missing: %s", body)
	}
	if strings.Contains(body, `action="/inverter/confirm"`) {
		t.Error("unverified default still rendered a change form")
	}

	// Server rejects a direct change while the gates are closed.
	rec = h.request(http.MethodPost, "http://example.test/inverter/change", url.Values{
		"device": {"inv-1"}, "setting": {"output_source_priority"}, "value": {"2"},
		"password": {"correct horse battery"},
	}, adminCookie)
	if rec.Code == http.StatusOK || rec.Code == http.StatusSeeOther {
		t.Fatalf("closed-gate change = %d body=%s", rec.Code, rec.Body.String())
	}
	if sent := sim.sent(); len(sent) != 0 {
		t.Fatalf("closed-gate change reached device: %v", sent)
	}

	// A viewer can read the page but sees no change controls and cannot POST.
	ctx := context.Background()
	if _, err := h.svc.CreateUser(ctx, admin, auth.NewUserInput{
		Username: "viewer", DisplayName: "Viewer", Password: "viewer pass phrase 123",
		Role: auth.RoleViewer, Language: "en", Timezone: "UTC",
	}, h.clk.Now(), "127.0.0.1"); err != nil {
		t.Fatal(err)
	}
	viewerCookie := h.loginCookie("viewer", "viewer pass phrase 123")
	rec = h.request(http.MethodGet, "http://example.test/inverter", nil, viewerCookie)
	if rec.Code != http.StatusOK {
		t.Fatalf("viewer inverter page = %d", rec.Code)
	}
	body = rec.Body.String()
	if !strings.Contains(body, "PLN first (utility priority)") {
		t.Error("viewer cannot see current value")
	}
	if strings.Contains(body, `action="/inverter/confirm"`) || strings.Contains(body, `name="value"`) {
		t.Error("viewer page exposed change controls")
	}
	rec = h.request(http.MethodPost, "http://example.test/inverter/change", url.Values{
		"device": {"inv-1"}, "setting": {"output_source_priority"}, "value": {"2"},
		"password": {"correct horse battery"},
	}, viewerCookie)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("viewer change = %d, want 403", rec.Code)
	}
	if sent := sim.sent(); len(sent) != 0 {
		t.Fatalf("viewer change reached device: %v", sent)
	}
}

func TestInverterSettingsChangeFlowAgainstPI30SerialSimulator(t *testing.T) {
	sim, server := newPI30SimState(t)
	verified := func(string, driver.Setting) driver.Support { return driver.Verified }
	h, _, clk := newDeviceSettingsHarness(t, verified)
	h.setupAdmin()
	saveTestInverter(t, h, server.Path())
	cookie := h.loginCookie("admin", "correct horse battery")
	ctx := context.Background()

	// Enable the admin switch in Settings.
	rec := h.request(http.MethodPost, "http://example.test/settings/inverter-enabled", url.Values{
		"inverter_changes_enabled": {"true"},
	}, cookie)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/settings?notice=inverter_changes_saved" {
		t.Fatalf("enable switch = %d loc=%s body=%s", rec.Code, rec.Header().Get("Location"), rec.Body.String())
	}
	rec = h.request(http.MethodGet, "http://example.test/settings", nil, cookie)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `name="inverter_changes_enabled" type="checkbox" value="true" checked`) {
		t.Fatalf("settings page switch not checked: %d", rec.Code)
	}

	rec = h.request(http.MethodGet, "http://example.test/inverter", nil, cookie)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `action="/inverter/confirm"`) {
		t.Fatalf("inverter page lacks change form: %d body=%s", rec.Code, rec.Body.String())
	}

	// Step 1: choose value and open the plain-language confirmation dialog.
	rec = h.request(http.MethodGet, "http://example.test/inverter/confirm?device=inv-1&key=output_source_priority&value=2", nil, cookie)
	if rec.Code != http.StatusOK {
		t.Fatalf("confirm page = %d body=%s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	for _, want := range []string{"Confirm inverter setting change", "PLN first (utility priority)", "Battery-solar priority (SBU)", "Decides whether the house uses grid power", `name="password"`, `name="totp_code"`} {
		if !strings.Contains(body, want) {
			t.Errorf("confirm page missing %q: %s", want, body)
		}
	}
	if sent := sim.sent(); len(sent) != 0 {
		t.Fatalf("confirmation step touched device: %v", sent)
	}

	// Wrong re-confirmation is rejected before any write.
	rec = h.request(http.MethodPost, "http://example.test/inverter/change", url.Values{
		"device": {"inv-1"}, "setting": {"output_source_priority"}, "value": {"2"},
		"password": {"wrong password"},
	}, cookie)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "Password or TOTP confirmation failed") {
		t.Fatalf("wrong reauth = %d body=%s", rec.Code, rec.Body.String())
	}
	if sent := sim.sent(); len(sent) != 0 {
		t.Fatalf("wrong reauth touched device: %v", sent)
	}

	// Correct re-confirmation writes POP02, rereads, and reports success.
	rec = h.request(http.MethodPost, "http://example.test/inverter/change", url.Values{
		"device": {"inv-1"}, "setting": {"output_source_priority"}, "value": {"2"},
		"password": {"correct horse battery"},
	}, cookie)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/inverter?notice=changed" {
		t.Fatalf("A0 change = %d loc=%s body=%s", rec.Code, rec.Header().Get("Location"), rec.Body.String())
	}
	if sent := sim.sent(); len(sent) != 1 || sent[0] != "POP02" {
		t.Fatalf("A0 sent commands = %v, want [POP02]", sent)
	}
	rec = h.request(http.MethodGet, "http://example.test/inverter?notice=changed", nil, cookie)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Setting changed and confirmed by reading it back") || !strings.Contains(rec.Body.String(), "Battery-solar priority (SBU)") {
		t.Fatalf("after A0 page = %d body=%s", rec.Code, rec.Body.String())
	}

	// Second change within 10 seconds is rejected.
	rec = h.request(http.MethodPost, "http://example.test/inverter/change", url.Values{
		"device": {"inv-1"}, "setting": {"output_source_priority"}, "value": {"1"},
		"password": {"correct horse battery"},
	}, cookie)
	if rec.Code != http.StatusTooManyRequests || !strings.Contains(rec.Body.String(), "less than 10 seconds ago") {
		t.Fatalf("rate limit = %d body=%s", rec.Code, rec.Body.String())
	}
	if sent := sim.sent(); len(sent) != 1 {
		t.Fatalf("rate-limited change wrote: %v", sent)
	}

	// After the cooldown, A1 changes utility charge current with MUCHGC045.
	clk.Advance(11 * time.Second)
	rec = h.request(http.MethodGet, "http://example.test/inverter/confirm?device=inv-1&key=utility_charge_current&value=45", nil, cookie)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "30 A") || !strings.Contains(rec.Body.String(), "45 A") {
		t.Fatalf("A1 confirm = %d body=%s", rec.Code, rec.Body.String())
	}
	rec = h.request(http.MethodPost, "http://example.test/inverter/change", url.Values{
		"device": {"inv-1"}, "setting": {"utility_charge_current"}, "value": {"45"},
		"password": {"correct horse battery"},
	}, cookie)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("A1 change = %d body=%s", rec.Code, rec.Body.String())
	}
	if sent := sim.sent(); len(sent) != 2 || sent[1] != "MUCHGC045" {
		t.Fatalf("A1 sent commands = %v, want MUCHGC045", sent)
	}
	rec = h.request(http.MethodGet, "http://example.test/inverter", nil, cookie)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "45 A") {
		t.Fatalf("A1 page did not show 45 A: %d", rec.Code)
	}

	audits, err := auth.AuditRecords(ctx, h.db, 20)
	if err != nil {
		t.Fatal(err)
	}
	settingAudits := 0
	for _, a := range audits {
		if a.Event == auth.EventInverterSetting {
			settingAudits++
		}
	}
	if settingAudits != 2 {
		t.Fatalf("setting audit rows = %d, want 2", settingAudits)
	}
	evs, err := events.List(ctx, h.db, events.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	if len(evs) != 2 {
		t.Fatalf("setting_changed events = %d, want 2", len(evs))
	}

	// A name outside the whitelist is rejected even through a direct HTTP POST.
	clk.Advance(11 * time.Second)
	rec = h.request(http.MethodPost, "http://example.test/inverter/change", url.Values{
		"device": {"inv-1"}, "setting": {"battery_voltage_limit"}, "value": {"28"},
		"password": {"correct horse battery"},
	}, cookie)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "not part of the inverter whitelist") {
		t.Fatalf("non-whitelisted setting = %d body=%s", rec.Code, rec.Body.String())
	}
	if sent := sim.sent(); len(sent) != 2 {
		t.Fatalf("non-whitelisted setting wrote: %v", sent)
	}

	// A read-back mismatch reports failure and records the attempt.
	sim.mu.Lock()
	sim.ignoreWrites = true
	sim.mu.Unlock()
	clk.Advance(11 * time.Second)
	rec = h.request(http.MethodPost, "http://example.test/inverter/change", url.Values{
		"device": {"inv-1"}, "setting": {"output_source_priority"}, "value": {"1"},
		"password": {"correct horse battery"},
	}, cookie)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "reading the setting back failed or returned a different value") {
		t.Fatalf("readback mismatch = %d body=%s", rec.Code, rec.Body.String())
	}
	if sent := sim.sent(); len(sent) != 3 || sent[2] != "POP01" {
		t.Fatalf("mismatch sent commands = %v", sent)
	}
	evs, err = events.List(ctx, h.db, events.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	if len(evs) != 2 {
		t.Fatalf("mismatch added a setting_changed event: %+v", evs)
	}
}
