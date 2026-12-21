package web

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/nugweb/vitawatt/internal/auth"
	"github.com/nugweb/vitawatt/internal/device"
	"github.com/nugweb/vitawatt/internal/events"
	"github.com/nugweb/vitawatt/internal/history"
	"github.com/nugweb/vitawatt/internal/metric"
	"github.com/nugweb/vitawatt/internal/status"
	"github.com/nugweb/vitawatt/internal/store"
)

type fakeHomeSource struct {
	in status.Input
}

func (f fakeHomeSource) Snapshot(context.Context) (status.Input, error) { return f.in, nil }

func newTask11Harness(t *testing.T, demo bool, home status.Source, configure func(*Options)) *webHarness {
	t.Helper()
	dir := t.TempDir()
	db, err := store.Open(store.Path(dir, demo))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if _, err := db.Migrate(context.Background(), filepath.Join(dir, "backups")); err != nil {
		t.Fatal(err)
	}
	svc := auth.NewService(db, auth.Options{})
	opts := Options{
		Location: time.UTC,
		Log:      slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil)),
		Auth:     svc,
		Demo:     demo,
		Devices:  device.DefaultServices(demo),
		Home:     home,
	}
	if configure != nil {
		configure(&opts)
	}
	rt, err := NewRouter(opts)
	if err != nil {
		t.Fatal(err)
	}
	return &webHarness{t: t, h: rt, router: rt, svc: svc, db: db, dir: dir}
}

func demoHome() status.Source {
	return fakeHomeSource{in: status.Input{
		Now: time.Now().UTC(), Demo: true,
		Values: map[metric.ID]float64{
			metric.PVPower: 420, metric.OutputPower: 250, metric.GridPresent: 1,
			metric.BMSSOC: 62, metric.BMSVoltage: 26.2, metric.InvMode: metric.ModeGrid,
			metric.InvWarnings: 0, metric.InvBattSOC: 62,
		},
	}}
}

func TestWizardCompletesInDemoModeEnAndId(t *testing.T) {
	h := newTask11Harness(t, true, demoHome(), nil)
	admin := h.setupAdmin()
	cookie := h.loginCookie("admin", "correct horse battery")
	if filepath.Base(h.db.Path()) != "vitawatt-sim.db" {
		t.Fatalf("demo database = %s, want vitawatt-sim.db", h.db.Path())
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(h.db.Path()), "vitawatt.db")); err == nil {
		t.Error("demo mode must not create the real database")
	}

	rec := h.request(http.MethodGet, "http://example.test/wizard?step=1", nil, cookie)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Setup wizard") {
		t.Fatalf("wizard step 1 = %d body=%s", rec.Code, rec.Body.String())
	}
	// The same wizard renders in Indonesian when the account language is id.
	if _, err := h.svc.UpdatePreferences(context.Background(), admin, "id", "UTC", time.Now(), "127.0.0.1"); err != nil {
		t.Fatal(err)
	}
	recID := h.request(http.MethodGet, "http://example.test/wizard?step=1", nil, cookie)
	if recID.Code != http.StatusOK || !strings.Contains(recID.Body.String(), "Wizard pemasangan") {
		t.Errorf("wizard step 1 id = %d", recID.Code)
	}

	rec = h.request(http.MethodPost, "http://example.test/wizard/basics", url.Values{"language": {"en"}, "timezone": {"UTC"}}, cookie)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/wizard?step=2" {
		t.Fatalf("basics = %d loc=%s", rec.Code, rec.Header().Get("Location"))
	}

	rec = h.request(http.MethodGet, "http://example.test/wizard?step=2", nil, cookie)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Simulated BMS") || !strings.Contains(rec.Body.String(), "RSSI -48") {
		t.Fatalf("wizard step 2 = %d body=%s", rec.Code, rec.Body.String())
	}
	rec = h.request(http.MethodPost, "http://example.test/wizard/bms", url.Values{"action": {"save"}, "address": {"sim-bms"}, "name": {"Sim BMS"}}, cookie)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/wizard?step=3" {
		t.Fatalf("bms save = %d loc=%s body=%s", rec.Code, rec.Header().Get("Location"), rec.Body.String())
	}

	rec = h.request(http.MethodGet, "http://example.test/wizard?step=3", nil, cookie)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "/dev/ttySIM0") {
		t.Fatalf("wizard step 3 = %d body=%s", rec.Code, rec.Body.String())
	}
	rec = h.request(http.MethodPost, "http://example.test/wizard/inverter", url.Values{"action": {"probe"}, "port": {"/dev/ttySIM0"}, "driver": {"simulator"}}, cookie)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "PI30 inverter answered") {
		t.Fatalf("probe = %d body=%s", rec.Code, rec.Body.String())
	}
	rec = h.request(http.MethodPost, "http://example.test/wizard/inverter", url.Values{"action": {"test"}, "port": {"/dev/ttySIM0"}, "driver": {"simulator"}, "name": {"Sim Inverter"}}, cookie)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Read test succeeded") {
		t.Fatalf("inverter test = %d body=%s", rec.Code, rec.Body.String())
	}
	rec = h.request(http.MethodPost, "http://example.test/wizard/inverter", url.Values{"action": {"save"}, "port": {"/dev/ttySIM0"}, "driver": {"simulator"}, "name": {"Sim Inverter"}}, cookie)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/wizard?step=4" {
		t.Fatalf("inverter save = %d loc=%s", rec.Code, rec.Header().Get("Location"))
	}

	rec = h.request(http.MethodGet, "http://example.test/wizard?step=4", nil, cookie)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "25.6") {
		t.Fatalf("wizard step 4 = %d", rec.Code)
	}
	rec = h.request(http.MethodPost, "http://example.test/wizard/battery", url.Values{
		"chemistry": {"lifepo4"}, "nominal_voltage": {"25.6"}, "capacity_ah": {"200"},
	}, cookie)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/wizard?step=5" {
		t.Fatalf("battery save = %d", rec.Code)
	}

	thresholdForm := url.Values{
		"soc_low": {"20"}, "soc_recover": {"25"}, "cell_delta_mv": {"100"},
		"stabilize_seconds": {"30"}, "inverter_temp_c": {"65"}, "bms_temp_c": {"55"},
		"battery_critical_v": {"23.6"}, "battery_full_soc": {"98"}, "disconnected_seconds": {"120"},
	}
	rec = h.request(http.MethodPost, "http://example.test/wizard/thresholds", thresholdForm, cookie)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/wizard?step=6" {
		t.Fatalf("thresholds save = %d", rec.Code)
	}
	rec = h.request(http.MethodGet, "http://example.test/wizard?step=6", nil, cookie)
	if rec.Code != http.StatusOK {
		t.Fatalf("wizard step 6 = %d", rec.Code)
	}
	rec = h.request(http.MethodPost, "http://example.test/wizard/finish", nil, cookie)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/" {
		t.Fatalf("finish = %d loc=%s", rec.Code, rec.Header().Get("Location"))
	}

	rec = h.request(http.MethodGet, "http://example.test/", nil, cookie)
	if rec.Code != http.StatusOK {
		t.Fatalf("home after wizard = %d", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, "Demo mode") || strings.Contains(body, "No devices yet") {
		t.Errorf("home should be live in demo mode: %s", body)
	}
	devices, err := device.List(context.Background(), h.db)
	if err != nil || len(devices) != 2 {
		t.Fatalf("saved devices = %+v, %v", devices, err)
	}
}

type failingScanner struct{}

func (failingScanner) Scan(context.Context) ([]device.BLEDevice, error) {
	return nil, os.ErrPermission
}

func TestWizardEmptyAndErrorStates(t *testing.T) {
	h := newTask11Harness(t, false, nil, func(o *Options) {
		o.Devices = &device.Services{
			Scanner: device.EmptyScanner{},
			Serial:  device.EmptySerialLister{},
			Prober:  device.UnavailableProber{},
			Tester:  device.SimTester{},
		}
	})
	h.setupAdmin()
	cookie := h.loginCookie("admin", "correct horse battery")

	rec := h.request(http.MethodGet, "http://example.test/wizard?step=2", nil, cookie)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "No battery monitors found") || !strings.Contains(rec.Body.String(), "scan again") {
		t.Errorf("empty BMS state missing: %d", rec.Code)
	}
	rec = h.request(http.MethodGet, "http://example.test/wizard?step=3", nil, cookie)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "No serial ports found") || !strings.Contains(rec.Body.String(), "/dev/ttyUSB") {
		t.Errorf("empty serial state missing: %d", rec.Code)
	}
	rec = h.request(http.MethodPost, "http://example.test/wizard/inverter", url.Values{"action": {"probe"}, "port": {"/dev/ttyUSB0"}, "driver": {"pi30"}}, cookie)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "could not open") {
		t.Errorf("probe error state missing: %d", rec.Code)
	}
	rec = h.request(http.MethodPost, "http://example.test/wizard/inverter", url.Values{"action": {"test"}, "port": {"/dev/ttyUSB0"}, "driver": {"pi30"}, "name": {"Inverter"}}, cookie)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "driver is not available yet") {
		t.Errorf("test error state missing: %d", rec.Code)
	}

	h2 := newTask11Harness(t, false, nil, func(o *Options) {
		o.Devices = &device.Services{
			Scanner: failingScanner{},
			Serial:  device.EmptySerialLister{},
			Prober:  device.UnavailableProber{},
			Tester:  device.SimTester{},
		}
	})
	h2.setupAdmin()
	cookie2 := h2.loginCookie("admin", "correct horse battery")
	rec = h2.request(http.MethodGet, "http://example.test/wizard?step=2", nil, cookie2)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Scanning for Bluetooth devices failed") {
		t.Errorf("scan error state missing: %d", rec.Code)
	}

	h3 := newTask11Harness(t, false, nil, func(o *Options) {
		o.Devices = &device.Services{
			Scanner: device.UnavailableScanner{Err: os.ErrPermission},
			Serial:  device.EmptySerialLister{},
			Prober:  device.UnavailableProber{},
			Tester:  device.SimTester{},
		}
	})
	h3.setupAdmin()
	cookie3 := h3.loginCookie("admin", "correct horse battery")
	rec = h3.request(http.MethodGet, "http://example.test/wizard?step=2", nil, cookie3)
	body3 := rec.Body.String()
	if rec.Code != http.StatusOK || !strings.Contains(body3, "The Bluetooth scanner is not available") || !strings.Contains(body3, "AppArmor") || !strings.Contains(body3, "D-Bus") {
		t.Errorf("scanner unavailable state missing: %d body=%s", rec.Code, body3)
	}
	if strings.Contains(body3, "No battery monitors found") {
		t.Errorf("unavailable scanner must not look like an empty scan: %s", body3)
	}
}

func TestHomeWithoutDevicesAsksForWizard(t *testing.T) {
	h := newTask11Harness(t, false, nil, nil)
	h.setupAdmin()
	cookie := h.loginCookie("admin", "correct horse battery")
	rec := h.request(http.MethodGet, "http://example.test/", nil, cookie)
	if rec.Code != http.StatusOK {
		t.Fatalf("home = %d", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, "No devices yet") || !strings.Contains(body, "/wizard?step=1") {
		t.Errorf("home should show no-device state with wizard link: %s", body)
	}
}

func TestSettingsAndWizardAreAdminOnly(t *testing.T) {
	h := newTask11Harness(t, true, demoHome(), nil)
	admin := h.setupAdmin()
	ctx := context.Background()
	if _, err := h.svc.CreateUser(ctx, admin, auth.NewUserInput{
		Username: "viewer", DisplayName: "Viewer", Password: "viewer pass phrase 123", Role: auth.RoleViewer, Language: "en", Timezone: "UTC",
	}, time.Time{}, "127.0.0.1"); err != nil {
		t.Fatal(err)
	}
	viewerCookie := h.loginCookie("viewer", "viewer pass phrase 123")
	for _, target := range []string{"/settings", "/wizard?step=1"} {
		rec := h.request(http.MethodGet, "http://example.test"+target, nil, viewerCookie)
		if rec.Code != http.StatusForbidden {
			t.Errorf("viewer GET %s = %d, want 403", target, rec.Code)
		}
		anon := h.request(http.MethodGet, "http://example.test"+target, nil)
		if anon.Code != http.StatusFound || !strings.HasPrefix(anon.Header().Get("Location"), "/login") {
			t.Errorf("anonymous GET %s = %d, want redirect to login", target, anon.Code)
		}
	}
	rec := h.request(http.MethodPost, "http://example.test/settings/general", url.Values{
		"default_language": {"en"}, "retention_days": {"30"}, "backup_keep": {"7"},
	}, viewerCookie)
	if rec.Code != http.StatusForbidden {
		t.Errorf("viewer POST settings = %d, want 403", rec.Code)
	}
	adminCookie := h.loginCookie("admin", "correct horse battery")
	rec = h.request(http.MethodGet, "http://example.test/settings", nil, adminCookie)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Settings") {
		t.Errorf("admin GET settings = %d", rec.Code)
	}
}

func TestSettingsSavesThresholdsBackupAndHidesSecrets(t *testing.T) {
	h := newTask11Harness(t, true, demoHome(), func(o *Options) { o.TelegramConfigured = true })
	h.setupAdmin()
	cookie := h.loginCookie("admin", "correct horse battery")
	ctx := context.Background()

	dev, err := device.Save(ctx, h.db, device.Config{
		Name: "Saved BMS", Kind: device.KindBMS, Driver: "simulator-bms",
		Params: map[string]string{"address": "sim-bms", "api_token": "SECRET-TOKEN-123"},
	}, time.Now())
	if err != nil {
		t.Fatal(err)
	}

	rec := h.request(http.MethodPost, "http://example.test/settings/thresholds", url.Values{
		"soc_low": {"25"}, "soc_recover": {"30"}, "cell_delta_mv": {"120"},
		"stabilize_seconds": {"45"}, "inverter_temp_c": {"60"}, "bms_temp_c": {"50"},
		"battery_critical_v": {"23.2"}, "battery_full_soc": {"97"}, "disconnected_seconds": {"90"},
	}, cookie)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("threshold save = %d", rec.Code)
	}
	th := events.LoadThresholds(ctx, h.db)
	if th.SOCLow != 25 || th.SOCRecover != 30 || th.CellDeltaV != 0.120 || th.Stabilize != 45*time.Second {
		t.Errorf("thresholds = %+v", th)
	}

	rec = h.request(http.MethodPost, "http://example.test/settings/general", url.Values{
		"default_language": {"id"}, "retention_days": {"14"}, "backup_keep": {"4"}, "demo_mode": {"true"},
	}, cookie)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("general save = %d body=%s", rec.Code, rec.Body.String())
	}
	if days, err := history.RetentionDays(ctx, h.db); err != nil || days != 14 {
		t.Errorf("retention = %d, %v", days, err)
	}
	if keep, err := history.BackupKeep(ctx, h.db); err != nil || keep != 4 {
		t.Errorf("backup keep = %d, %v", keep, err)
	}

	rec = h.request(http.MethodGet, "http://example.test/settings", nil, cookie)
	body := rec.Body.String()
	if rec.Code != http.StatusOK || strings.Contains(body, "SECRET-TOKEN-123") {
		t.Errorf("settings page must hide secrets, code=%d", rec.Code)
	}
	if !strings.Contains(body, "Saved BMS") || !strings.Contains(body, "Token bot Telegram sudah dikonfigurasi di environment.") {
		t.Errorf("settings page missing device or telegram status")
	}

	rec = h.request(http.MethodPost, "http://example.test/settings/devices/test", url.Values{"id": {dev.ID}}, cookie)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Tes baca berhasil.") {
		t.Errorf("device test = %d body=%s", rec.Code, rec.Body.String())
	}

	rec = h.request(http.MethodPost, "http://example.test/settings/backup", nil, cookie)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "File backup") {
		t.Fatalf("backup = %d body=%s", rec.Code, rec.Body.String())
	}
	files, err := os.ReadDir(filepath.Join(filepath.Dir(h.db.Path()), "backups"))
	if err != nil || len(files) == 0 {
		t.Errorf("backup file missing: %v, %v", files, err)
	}

	rec = h.request(http.MethodPost, "http://example.test/settings/devices/delete", url.Values{"id": {dev.ID}}, cookie)
	if rec.Code != http.StatusSeeOther {
		t.Errorf("device delete = %d", rec.Code)
	}
	if _, err := device.Get(ctx, h.db, dev.ID); err == nil {
		t.Error("device should be deleted")
	}
}

func TestNavigationIsRoleAwareAndPhoneFriendly(t *testing.T) {
	h := newTask11Harness(t, true, demoHome(), nil)
	admin := h.setupAdmin()
	ctx := context.Background()
	if _, err := h.svc.CreateUser(ctx, admin, auth.NewUserInput{
		Username: "navviewer", DisplayName: "Nav Viewer", Password: "navviewer passphrase!", Role: auth.RoleViewer,
		Language: "en", Timezone: "UTC",
	}, time.Now(), "127.0.0.1"); err != nil {
		t.Fatal(err)
	}
	adminCookie := h.loginCookie("admin", "correct horse battery")
	viewerCookie := h.loginCookie("navviewer", "navviewer passphrase!")

	adminBody := h.request(http.MethodGet, "http://example.test/", nil, adminCookie).Body.String()
	if !strings.Contains(adminBody, `href="/settings"`) {
		t.Error("admin navigation must link to Settings")
	}
	viewerBody := h.request(http.MethodGet, "http://example.test/", nil, viewerCookie).Body.String()
	if strings.Contains(viewerBody, `href="/settings"`) {
		t.Error("viewer navigation must not link to Settings")
	}
	mobile := viewerBody
	if idx := strings.Index(viewerBody, "nav__list--desktop"); idx >= 0 {
		mobile = viewerBody[:idx]
	}
	if got := strings.Count(mobile, `class="nav__item`); got != 5 {
		t.Errorf("phone navigation has %d slots, want 5 (four primary links and More)", got)
	}
	for _, want := range []string{`href="/"`, `href="/history"`, `href="/battery"`, `href="/events"`, `class="nav-more"`} {
		if !strings.Contains(mobile, want) {
			t.Errorf("phone navigation missing %q", want)
		}
	}
	inverterLink := regexp.MustCompile(`<a class="nav__link" href="/inverter"[^>]*>(.*?)</a>`).FindStringSubmatch(viewerBody)
	if len(inverterLink) < 2 || !strings.Contains(inverterLink[1], "#gauge") || strings.Contains(inverterLink[1], "#settings") {
		t.Errorf("inverter navigation item should use the gauge icon, got %q", inverterLink)
	}
}

func TestAuthPagesUseCenteredBareLayoutAndConsistentSpacing(t *testing.T) {
	h := newAuthHarness(t, auth.Options{})
	check := func(target string) {
		t.Helper()
		body := h.request(http.MethodGet, "http://example.test"+target, nil).Body.String()
		if !strings.Contains(body, `class="app app--bare"`) {
			t.Errorf("%s should use the bare one-column layout", target)
		}
		if strings.Contains(body, `<nav class="nav"`) {
			t.Errorf("%s should not render the main navigation", target)
		}
	}
	check("/setup")
	check("/reset")
	h.setupAdmin()
	check("/login")
	check("/reset")
	appCSS := readAsset(t, "css/app.css")
	if !regexp.MustCompile(`(?s)\.app--bare\s+\.main\s*\{[^}]*max-width:\s*28rem`).MatchString(appCSS) {
		t.Error("bare layout must center a card column of about 28rem")
	}
	if !regexp.MustCompile(`(?s)@media \(min-width: 56rem\)\s*\{[\s\S]*?\.app--bare\s*\{[^}]*grid-template-columns:\s*minmax\(0, 1fr\)`).MatchString(appCSS) {
		t.Error("bare layout must stay one column on desktop")
	}
	if !regexp.MustCompile(`(?s)\.main\s*\{[^}]*gap:\s*var\(--space-4\)`).MatchString(appCSS) {
		t.Error("main content must use the stack spacing token")
	}
	if regexp.MustCompile(`(?s)\.section\s*\{[^}]*margin-top`).MatchString(appCSS) {
		t.Error("sections must not add an ad-hoc margin-top on top of stack spacing")
	}
}
