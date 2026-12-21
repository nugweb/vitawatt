package web

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/nugweb/vitawatt/internal/auth"
	"github.com/nugweb/vitawatt/internal/events"
	"github.com/nugweb/vitawatt/internal/i18n"
	"github.com/nugweb/vitawatt/internal/metric"
	"github.com/nugweb/vitawatt/internal/store"
)

func mustZone(t *testing.T, name string) *time.Location {
	t.Helper()
	loc, err := time.LoadLocation(name)
	if err != nil {
		t.Fatal(err)
	}
	return loc
}

func newReviewHarness(t *testing.T, loc *time.Location) *webHarness {
	t.Helper()
	dir := t.TempDir()
	db, err := store.Open(store.Path(dir, true))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if _, err := db.Migrate(context.Background(), filepath.Join(dir, "backups")); err != nil {
		t.Fatal(err)
	}
	svc := auth.NewService(db, auth.Options{})
	rt, err := NewRouter(Options{
		Location: loc,
		Log:      slog.New(slog.NewTextHandler(io.Discard, nil)),
		Auth:     svc,
	})
	if err != nil {
		t.Fatal(err)
	}
	return &webHarness{t: t, h: rt, router: rt, svc: svc, db: db, dir: dir}
}

func setInstanceZone(t *testing.T, h *webHarness, zone string) {
	t.Helper()
	if err := h.db.SetSetting(context.Background(), "instance_timezone", zone); err != nil {
		t.Fatal(err)
	}
}

func clearInstanceZone(t *testing.T, h *webHarness) {
	t.Helper()
	if _, err := h.db.ExecContext(context.Background(), `DELETE FROM settings WHERE key = 'instance_timezone'`); err != nil {
		t.Fatal(err)
	}
}

func timezoneInput(t *testing.T, body string) string {
	t.Helper()
	m := regexp.MustCompile(`<input[^>]*\bid="[^"]*timezone"[^>]*>`).FindString(body)
	if m == "" {
		t.Fatal("timezone input not found")
	}
	return m
}

func TestReview9SetupAndWizardDefaultToInstanceZone(t *testing.T) {
	ctx := context.Background()
	jkt := mustZone(t, "Asia/Jakarta")
	h := newAuthHarnessWithWeb(t, auth.Options{}, func(o *Options) { o.Location = jkt })
	token, err := h.svc.EnsureSetupToken(ctx, slog.New(slog.NewTextHandler(io.Discard, nil)), "http://localhost", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	rec := h.request(http.MethodGet, "http://example.test/setup?token="+url.QueryEscape(token), nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("setup page = %d body=%s", rec.Code, rec.Body.String())
	}
	if input := timezoneInput(t, rec.Body.String()); !strings.Contains(input, `value="Asia/Jakarta"`) {
		t.Errorf("setup timezone input = %q, want Asia/Jakarta default", input)
	}

	rec = h.request(http.MethodPost, "http://example.test/setup", url.Values{
		"token": {token}, "username": {"admin"}, "display_name": {"Boss"},
		"password": {"correct horse battery"}, "language": {"en"}, "timezone": {"Asia/Jakarta"},
	})
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("setup POST = %d body=%s", rec.Code, rec.Body.String())
	}
	cookie := findCookie(rec, "vw_session")
	if cookie == nil {
		t.Fatal("setup did not set a session cookie")
	}
	admin, err := h.svc.GetUser(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	// Even when the account itself has another saved zone, the wizard starts
	// from the instance zone.
	if _, err := h.svc.UpdatePreferences(ctx, admin, "en", "UTC", time.Now(), "127.0.0.1"); err != nil {
		t.Fatal(err)
	}
	rec = h.request(http.MethodGet, "http://example.test/wizard?step=1", nil, cookie)
	if rec.Code != http.StatusOK {
		t.Fatalf("wizard = %d body=%s", rec.Code, rec.Body.String())
	}
	if input := timezoneInput(t, rec.Body.String()); !strings.Contains(input, `value="Asia/Jakarta"`) {
		t.Errorf("wizard timezone input = %q, want Asia/Jakarta default", input)
	}

	// UTC is used only when it really is the configured zone.
	hUTC := newAuthHarnessWithWeb(t, auth.Options{}, func(o *Options) { o.Location = time.UTC })
	tokenUTC, err := hUTC.svc.EnsureSetupToken(ctx, slog.New(slog.NewTextHandler(io.Discard, nil)), "http://localhost", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	rec = hUTC.request(http.MethodGet, "http://example.test/setup?token="+url.QueryEscape(tokenUTC), nil)
	if input := timezoneInput(t, rec.Body.String()); !strings.Contains(input, `value="UTC"`) {
		t.Errorf("UTC setup timezone input = %q, want UTC", input)
	}
}

func TestReview9EmptyAccountUsesInstanceAndFallsBackToConfiguredZone(t *testing.T) {
	ctx := context.Background()
	at := time.Date(2026, 12, 21, 19, 14, 0, 0, time.UTC)

	t.Run("instance setting", func(t *testing.T) {
		h := newSimHarness(t)
		admin := h.setupAdmin()
		setInstanceZone(t, h, "Asia/Jakarta")
		if _, err := h.svc.CreateUser(ctx, admin, auth.NewUserInput{
			Username: "follower", Password: "follower pass phrase!", Role: auth.RoleViewer,
			Language: "id", Timezone: "",
		}, time.Now(), "127.0.0.1"); err != nil {
			t.Fatal(err)
		}
		cookie := h.loginCookie("follower", "follower pass phrase!")
		insertSample(t, h.db, at, metric.BMS, map[metric.ID]float64{metric.BMSSOC: 60, metric.BMSVoltage: 25.6})
		body := h.request(http.MethodGet, "http://example.test/battery", nil, cookie).Body.String()
		if !strings.Contains(body, "Data terakhir masuk: 22 Des 2026, 02.14 (WIB / Asia/Jakarta)") {
			t.Errorf("empty account time zone did not use instance zone; body snippet missing:\n%s", excerpt(body, "Data terakhir"))
		}
		// The account time zone wins once explicitly set.
		rec := h.request(http.MethodPost, "http://example.test/account/preferences", url.Values{
			"language": {"id"}, "timezone": {"UTC"},
		}, cookie)
		if rec.Code != http.StatusSeeOther {
			t.Fatalf("set account zone = %d body=%s", rec.Code, rec.Body.String())
		}
		body = h.request(http.MethodGet, "http://example.test/battery", nil, cookie).Body.String()
		if !strings.Contains(body, "Data terakhir masuk: 21 Des 2026, 19.14 (UTC)") {
			t.Errorf("explicit account time zone did not win:\n%s", excerpt(body, "Data terakhir"))
		}
		if strings.Contains(body, "WIB / Asia/Jakarta") {
			t.Error("explicit UTC account still showed the instance zone label")
		}
	})

	t.Run("VITAWATT_TZ fallback", func(t *testing.T) {
		h := newReviewHarness(t, mustZone(t, "Asia/Jakarta"))
		admin := h.setupAdmin()
		clearInstanceZone(t, h)
		if _, err := h.svc.CreateUser(ctx, admin, auth.NewUserInput{
			Username: "fallback", Password: "fallback pass phrase!", Role: auth.RoleViewer,
			Language: "id", Timezone: "",
		}, time.Now(), "127.0.0.1"); err != nil {
			t.Fatal(err)
		}
		cookie := h.loginCookie("fallback", "fallback pass phrase!")
		insertSample(t, h.db, at, metric.BMS, map[metric.ID]float64{metric.BMSSOC: 60, metric.BMSVoltage: 25.6})
		body := h.request(http.MethodGet, "http://example.test/battery", nil, cookie).Body.String()
		if !strings.Contains(body, "Data terakhir masuk: 22 Des 2026, 02.14 (WIB / Asia/Jakarta)") {
			t.Errorf("empty account did not fall back to configured zone:\n%s", excerpt(body, "Data terakhir"))
		}
	})
}

func TestReview9AccountFormNoteValidationAndAudit(t *testing.T) {
	ctx := context.Background()
	h := newSimHarness(t)
	admin := h.setupAdmin()
	setInstanceZone(t, h, "Asia/Jakarta")
	cookie := h.loginCookie("admin", "correct horse battery")

	rec := h.request(http.MethodGet, "http://example.test/account", nil, cookie)
	if rec.Code != http.StatusOK {
		t.Fatalf("account = %d body=%s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	for _, want := range []string{
		`action="/account/preferences"`,
		`name="language"`,
		`id="timezone"`,
		`name="follow_instance"`,
		`value="UTC"`,
		"This account uses time zone UTC, while the instance uses Asia/Jakarta.",
		"Leave empty to follow the instance time zone (Asia/Jakarta).",
		"Follow the instance time zone (Asia/Jakarta)",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("account page missing %q", want)
		}
	}

	rec = h.request(http.MethodPost, "http://example.test/account/preferences", url.Values{
		"language": {"id"}, "timezone": {"Mars/Olympus"},
	}, cookie)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "Unknown time zone") {
		t.Fatalf("invalid timezone = %d body=%s", rec.Code, rec.Body.String())
	}
	got, err := h.svc.GetUser(ctx, admin.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Timezone != "UTC" || got.Language != "en" {
		t.Errorf("invalid timezone changed user: %+v", got)
	}

	rec = h.request(http.MethodPost, "http://example.test/account/preferences", url.Values{
		"language": {"id"}, "timezone": {""},
	}, cookie)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/account?preferences=1" {
		t.Fatalf("save preferences = %d loc=%s body=%s", rec.Code, rec.Header().Get("Location"), rec.Body.String())
	}
	got, err = h.svc.GetUser(ctx, admin.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Timezone != "" || got.Language != "id" {
		t.Errorf("saved preferences = %+v", got)
	}
	// The explicit follow-instance choice ignores any leftover text in the field.
	if _, err := h.svc.UpdatePreferences(ctx, got, "id", "UTC", time.Now(), "127.0.0.1"); err != nil {
		t.Fatal(err)
	}
	rec = h.request(http.MethodPost, "http://example.test/account/preferences", url.Values{
		"language": {"id"}, "timezone": {"UTC"}, "follow_instance": {"true"},
	}, cookie)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("follow instance save = %d body=%s", rec.Code, rec.Body.String())
	}
	got, err = h.svc.GetUser(ctx, admin.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Timezone != "" {
		t.Errorf("follow_instance choice did not clear timezone: %+v", got)
	}
	audits, err := auth.AuditRecords(ctx, h.db, 20)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, a := range audits {
		if a.Event == auth.EventPreferencesChanged && strings.Contains(a.Detail, "id") {
			found = true
		}
	}
	if !found {
		t.Error("preferences change was not audited")
	}
	rec = h.request(http.MethodGet, "http://example.test/account?preferences=1", nil, cookie)
	body = rec.Body.String()
	if !strings.Contains(body, "Bahasa dan zona waktu sudah disimpan.") ||
		!strings.Contains(body, "Mengikuti zona waktu instance (Asia/Jakarta)") {
		t.Errorf("account page after save missing confirmation or following-instance label")
	}
	if strings.Contains(body, "Akun ini memakai zona UTC") {
		t.Error("account page still shows the mismatch note after following the instance")
	}
	if got := findCookie(rec, "vw_lang"); got != nil {
		t.Errorf("unexpected cookie on GET: %+v", got)
	}
}

func TestReview9AdminCreateUserDefaultsToFollowInstance(t *testing.T) {
	ctx := context.Background()
	h := newSimHarness(t)
	h.setupAdmin()
	setInstanceZone(t, h, "Asia/Jakarta")
	cookie := h.loginCookie("admin", "correct horse battery")

	rec := h.request(http.MethodGet, "http://example.test/admin/users", nil, cookie)
	if rec.Code != http.StatusOK {
		t.Fatalf("admin users = %d body=%s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if input := timezoneInput(t, body); strings.Contains(input, "value=\"UTC\"") || strings.Contains(input, `value="Asia/Jakarta"`) {
		t.Errorf("admin user timezone input = %q, want empty follow-instance default", input)
	}
	if !strings.Contains(body, "Leave empty to follow the instance time zone (Asia/Jakarta).") {
		t.Error("admin users page missing follow-instance hint")
	}

	rec = h.request(http.MethodPost, "http://example.test/admin/users", url.Values{
		"username": {"newuser"}, "display_name": {"New User"}, "role": {"viewer"},
		"password": {"newuser pass phrase!"}, "language": {"id"},
	}, cookie)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("create user = %d body=%s", rec.Code, rec.Body.String())
	}
	users, err := h.svc.ListUsers(ctx)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, u := range users {
		if u.Username == "newuser" {
			found = true
			if u.Timezone != "" || u.Language != "id" {
				t.Errorf("new user defaults = %+v", u)
			}
		}
	}
	if !found {
		t.Fatal("newuser was not created")
	}
}

func TestReview9ExplicitLastDataAndZoneFooters(t *testing.T) {
	ctx := context.Background()
	h := newReviewHarness(t, mustZone(t, "Asia/Jakarta"))
	admin := h.setupAdmin()
	setInstanceZone(t, h, "Asia/Jakarta")
	if _, err := h.svc.UpdatePreferences(ctx, admin, "id", "", time.Now(), "127.0.0.1"); err != nil {
		t.Fatal(err)
	}
	cookie := h.loginCookie("admin", "correct horse battery")
	at := time.Date(2026, 12, 21, 19, 14, 0, 0, time.UTC)
	insertSample(t, h.db, at, metric.BMS, map[metric.ID]float64{metric.BMSSOC: 60, metric.BMSVoltage: 25.6})
	insertSample(t, h.db, at, metric.Inverter, map[metric.ID]float64{metric.PVPower: 300, metric.OutputPower: 120, metric.GridPresent: 1})

	battery := h.request(http.MethodGet, "http://example.test/battery", nil, cookie).Body.String()
	for _, want := range []string{
		"Data terakhir masuk: 22 Des 2026, 02.14 (WIB / Asia/Jakarta)",
		"Waktu dalam Asia/Jakarta.",
		`data-last-data`,
		`chart-card__zone`,
	} {
		if !strings.Contains(battery, want) {
			t.Errorf("battery page missing %q", want)
		}
	}
	history := h.request(http.MethodGet, "http://example.test/history?range=24h", nil, cookie).Body.String()
	for _, want := range []string{
		"Data terakhir masuk: 22 Des 2026, 02.14 (WIB / Asia/Jakarta)",
		"Waktu dalam Asia/Jakarta.",
	} {
		if !strings.Contains(history, want) {
			t.Errorf("history page missing %q", want)
		}
	}
	if _, err := h.svc.UpdatePreferences(ctx, admin, "en", "", time.Now(), "127.0.0.1"); err != nil {
		t.Fatal(err)
	}
	batteryEN := h.request(http.MethodGet, "http://example.test/battery", nil, cookie).Body.String()
	if !strings.Contains(batteryEN, "Last data received: Dec 22, 2026, 2:14 AM (WIB / Asia/Jakarta)") ||
		!strings.Contains(batteryEN, "Time in Asia/Jakarta.") {
		t.Errorf("English battery page missing explicit last-data row or zone footer")
	}
}

func between(s, start, end string) string {
	i := strings.Index(s, start)
	if i < 0 {
		return ""
	}
	rest := s[i+len(start):]
	if j := strings.Index(rest, end); j >= 0 {
		return rest[:j]
	}
	return rest
}

func excerpt(s, near string) string {
	i := strings.Index(s, near)
	if i < 0 {
		return "(not found)"
	}
	end := i + 300
	if end > len(s) {
		end = len(s)
	}
	return s[i:end]
}

func TestReview9NewestFirstOnBatteryPage(t *testing.T) {
	h := newSimHarness(t)
	h.setupAdmin()
	cookie := h.loginCookie("admin", "correct horse battery")
	now := time.Now().UTC().Truncate(time.Second)
	older, newer := now.Add(-3*time.Hour), now.Add(-time.Hour)
	insertSample(t, h.db, older, metric.BMS, map[metric.ID]float64{metric.BMSSOC: 50, metric.BMSVoltage: 25.4})
	insertSample(t, h.db, newer, metric.BMS, map[metric.ID]float64{metric.BMSSOC: 70, metric.BMSVoltage: 26.0})
	insertTrendEvent(t, h, events.CodeBatteryLow, now.Add(-2*time.Hour), 0, map[string]any{"soc": 19.0})
	insertTrendEvent(t, h, events.CodeGridOutage, now.Add(-30*time.Minute), 0, nil)

	body := h.request(http.MethodGet, "http://example.test/battery?range=6h", nil, cookie).Body.String()
	l := i18n.MustDefault().For("en", time.UTC)
	card := between(body, `id="battery-trend-soc-heading"`, "</section>")
	tbody := between(card, "<tbody>", "</tbody>")
	iNew := strings.Index(tbody, l.DateTime(newer))
	iOld := strings.Index(tbody, l.DateTime(older))
	if iNew < 0 || iOld < 0 || iNew >= iOld {
		t.Errorf("battery SOC table is not newest first: newer=%d older=%d tbody=%s", iNew, iOld, tbody)
	}
	eventsPart := between(body, `id="battery-trend-events-heading"`, "</section>")
	iNewEvent := strings.Index(eventsPart, "The grid went out")
	iOldEvent := strings.Index(eventsPart, "Battery is at 19%")
	if iNewEvent < 0 || iOldEvent < 0 || iNewEvent >= iOldEvent {
		t.Errorf("battery event list is not newest first: newer=%d older=%d events=%s", iNewEvent, iOldEvent, eventsPart)
	}
}

func TestReview9NewestFirstOnHistoryPage(t *testing.T) {
	h := newSimHarness(t)
	h.setupAdmin()
	cookie := h.loginCookie("admin", "correct horse battery")
	now := time.Now().UTC().Truncate(time.Second)
	older, newer := now.Add(-40*time.Minute), now.Add(-10*time.Minute)
	for _, at := range []time.Time{older, newer} {
		insertSample(t, h.db, at, metric.Inverter, map[metric.ID]float64{
			metric.PVPower: 300, metric.OutputPower: 120, metric.GridPresent: 1, metric.InvBattSOC: 60,
		})
	}
	body := h.request(http.MethodGet, "http://example.test/history?range=1h", nil, cookie).Body.String()
	l := i18n.MustDefault().For("en", time.UTC)
	card := between(body, `id="chart-solar-heading"`, "</section>")
	tbody := between(card, "<tbody>", "</tbody>")
	iNew := strings.Index(tbody, l.DateTime(newer))
	iOld := strings.Index(tbody, l.DateTime(older))
	if iNew < 0 || iOld < 0 || iNew >= iOld {
		t.Errorf("history table is not newest first: newer=%d older=%d tbody=%s", iNew, iOld, tbody)
	}
}

func TestReview9NewestFirstOnEventsPage(t *testing.T) {
	h := newEventsHarness(t)
	h.setupAdmin()
	cookie := h.loginCookie("admin", "correct horse battery")
	now := time.Now().UTC().Truncate(time.Second)
	if _, err := events.Record(context.Background(), h.db, events.RecordInput{
		Code: events.CodeBatteryLow, Level: events.LevelWarning, At: now.Add(-time.Hour),
		Params: map[string]any{"soc": 19.0},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := events.Record(context.Background(), h.db, events.RecordInput{
		Code: events.CodeGridOutage, Level: events.LevelWarning, At: now.Add(-time.Minute),
	}); err != nil {
		t.Fatal(err)
	}
	today := now.Format(exportDateLayout)
	body := h.request(http.MethodGet, "http://example.test/events?from="+today+"&to="+today, nil, cookie).Body.String()
	iNew := strings.Index(body, "The grid went out")
	iOld := strings.Index(body, "Battery is at 19%")
	if iNew < 0 || iOld < 0 || iNew >= iOld {
		t.Errorf("events page is not newest first: newer=%d older=%d", iNew, iOld)
	}
}

func TestReview9NewestFirstOnAccountSessions(t *testing.T) {
	h := newSimHarness(t)
	admin := h.setupAdmin()
	cookie := h.loginCookie("admin", "correct horse battery")
	if _, _, err := h.svc.NewSession(context.Background(), admin, "10.9.9.9", "test", time.Now().Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	body := h.request(http.MethodGet, "http://example.test/account", nil, cookie).Body.String()
	iNew := strings.Index(body, "10.9.9.9")
	iOld := strings.Index(body, "192.0.2.1")
	if iNew < 0 || iOld < 0 || iNew >= iOld {
		t.Errorf("active sessions are not newest first: new=%d old=%d", iNew, iOld)
	}
}
