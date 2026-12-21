package settings

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nugweb/vitawatt/internal/auth"
	"github.com/nugweb/vitawatt/internal/clock"
	"github.com/nugweb/vitawatt/internal/device"
	"github.com/nugweb/vitawatt/internal/driver"
	"github.com/nugweb/vitawatt/internal/events"
	"github.com/nugweb/vitawatt/internal/store"
)

type writeRecord struct{ key, value string }

type fakeWriter struct {
	info        driver.Info
	settings    []driver.Setting
	values      map[string]string
	writes      []writeRecord
	readErr     error
	writeErr    error
	ignoreWrite bool
	closes      int
}

func (f *fakeWriter) Info() driver.Info { return f.info }
func (f *fakeWriter) WritableSettings() []driver.Setting {
	return append([]driver.Setting(nil), f.settings...)
}
func (f *fakeWriter) ReadSetting(_ context.Context, key string) (string, error) {
	if f.readErr != nil {
		return "", f.readErr
	}
	return f.values[key], nil
}
func (f *fakeWriter) WriteSetting(_ context.Context, key, value string) error {
	f.writes = append(f.writes, writeRecord{key: key, value: value})
	if f.writeErr != nil {
		return f.writeErr
	}
	if !f.ignoreWrite {
		f.values[key] = value
	}
	return nil
}

func testSettings() []driver.Setting {
	return []driver.Setting{
		{
			Key: "output_source_priority", LabelKey: "inverter.setting.output_source_priority.label",
			ImpactKey: "inverter.setting.output_source_priority.impact", Kind: driver.SettingEnum,
			Options: []driver.SettingOption{
				{Value: "0", LabelKey: "inverter.setting.output_source_priority.option.0"},
				{Value: "1", LabelKey: "inverter.setting.output_source_priority.option.1"},
				{Value: "2", LabelKey: "inverter.setting.output_source_priority.option.2"},
			},
			SupportByModel: map[string]driver.Support{},
		},
		{
			Key: "utility_charge_current", LabelKey: "inverter.setting.utility_charge_current.label",
			ImpactKey: "inverter.setting.utility_charge_current.impact", Kind: driver.SettingNumber,
			Min: 0, Max: 120, Step: 1, Unit: "A",
			SupportByModel: map[string]driver.Support{},
		},
	}
}

type fixture struct {
	t      *testing.T
	db     *store.DB
	auth   *auth.Service
	svc    *Service
	clk    *clock.Fake
	writer *fakeWriter
	admin  auth.User
	ctx    context.Context
}

func newFixture(t *testing.T, verification func(string, driver.Setting) driver.Support, settings []driver.Setting) *fixture {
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
	now := time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC)
	clk := clock.NewFake(now)
	authSvc := auth.NewService(db, auth.Options{
		Clock: clk, Sleep: func(context.Context, time.Duration) bool { return true },
	})
	token, err := authSvc.EnsureSetupToken(ctx, slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil)), "http://localhost", now)
	if err != nil {
		t.Fatal(err)
	}
	admin, err := authSvc.CompleteSetup(ctx, token, auth.SetupInput{
		Username: "admin", Password: "correct horse battery", Language: "en", Timezone: "UTC",
	}, now, "127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := device.Save(ctx, db, device.Config{
		ID: "inv-1", Name: "Test inverter", Kind: device.KindInverter, Driver: "pi30",
		Params: map[string]string{"port": "/dev/ttyTEST"},
	}, now); err != nil {
		t.Fatal(err)
	}
	if settings == nil {
		settings = testSettings()
	}
	writer := &fakeWriter{
		info:     driver.Info{Driver: "pi30", Model: "PI30 inverter", Support: driver.Experimental},
		settings: settings,
		values:   map[string]string{"output_source_priority": "0", "utility_charge_current": "30"},
	}
	svc := NewService(Options{
		DB: db, Auth: authSvc, Log: slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil)),
		Now: clk.Now, Verification: verification,
		Open: func(context.Context, device.Config) (driver.Writer, func() error, error) {
			return writer, func() error { writer.closes++; return nil }, nil
		},
	})
	return &fixture{t: t, db: db, auth: authSvc, svc: svc, clk: clk, writer: writer, admin: admin, ctx: ctx}
}

func (f *fixture) enable() {
	f.t.Helper()
	if err := f.svc.SetEnabled(f.ctx, f.admin, true, f.clk.Now(), "127.0.0.1"); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) change(value, password string) (ChangeResult, error) {
	f.t.Helper()
	return f.svc.Change(f.ctx, ChangeRequest{
		Actor: f.admin, Device: "inv-1", Setting: "output_source_priority", Value: value,
		Password: password, IP: "203.0.113.7",
	})
}

func alwaysVerified(string, driver.Setting) driver.Support { return driver.Verified }

func TestEachGateRejectsChangeWithoutWriting(t *testing.T) {
	t.Run("capability", func(t *testing.T) {
		f := newFixture(t, alwaysVerified, []driver.Setting{testSettings()[1]})
		f.enable()
		_, err := f.change("2", "correct horse battery")
		if !errors.Is(err, ErrUnknownSetting) {
			t.Fatalf("error = %v, want ErrUnknownSetting", err)
		}
		if len(f.writer.writes) != 0 {
			t.Errorf("closed capability gate wrote: %+v", f.writer.writes)
		}
	})
	t.Run("verification", func(t *testing.T) {
		f := newFixture(t, func(string, driver.Setting) driver.Support { return driver.Experimental }, nil)
		f.enable()
		_, err := f.change("2", "correct horse battery")
		if !errors.Is(err, ErrUnverified) {
			t.Fatalf("error = %v, want ErrUnverified", err)
		}
		if len(f.writer.writes) != 0 {
			t.Errorf("unverified gate wrote: %+v", f.writer.writes)
		}
	})
	t.Run("admin switch", func(t *testing.T) {
		f := newFixture(t, alwaysVerified, nil)
		_, err := f.change("2", "correct horse battery")
		if !errors.Is(err, ErrDisabled) {
			t.Fatalf("error = %v, want ErrDisabled", err)
		}
		if len(f.writer.writes) != 0 {
			t.Errorf("closed admin switch wrote: %+v", f.writer.writes)
		}
	})
}

func TestChangeRequiresCorrectPasswordOrTOTP(t *testing.T) {
	f := newFixture(t, alwaysVerified, nil)
	f.enable()
	if _, err := f.change("2", "wrong password"); !errors.Is(err, ErrReauthFailed) {
		t.Fatalf("wrong password error = %v, want ErrReauthFailed", err)
	}
	if len(f.writer.writes) != 0 {
		t.Fatalf("failed reauth wrote: %+v", f.writer.writes)
	}
	if _, err := f.svc.Change(f.ctx, ChangeRequest{
		Actor: f.admin, Device: "inv-1", Setting: "output_source_priority", Value: "2",
	}); !errors.Is(err, ErrReauthFailed) {
		t.Fatalf("missing reauth error = %v, want ErrReauthFailed", err)
	}

	secret, _, err := f.auth.BeginTOTPSetup(f.ctx, f.admin.ID, f.clk.Now())
	if err != nil {
		t.Fatal(err)
	}
	code, err := auth.TOTPCode(secret, f.clk.Now())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.auth.EnableTOTP(f.ctx, f.admin.ID, code, f.clk.Now(), "127.0.0.1"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.Change(f.ctx, ChangeRequest{
		Actor: f.admin, Device: "inv-1", Setting: "output_source_priority", Value: "1",
		TOTPCode: "000000",
	}); !errors.Is(err, ErrReauthFailed) {
		t.Fatalf("wrong TOTP error = %v, want ErrReauthFailed", err)
	}
	validCode, err := auth.TOTPCode(secret, f.clk.Now())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.Change(f.ctx, ChangeRequest{
		Actor: f.admin, Device: "inv-1", Setting: "output_source_priority", Value: "1",
		TOTPCode: validCode,
	}); err != nil {
		t.Fatalf("valid TOTP change failed: %v", err)
	}
}

func TestSuccessfulChangeAuditsRecordsEventAndRateLimits(t *testing.T) {
	f := newFixture(t, alwaysVerified, nil)
	f.enable()
	res, err := f.change("2", "correct horse battery")
	if err != nil {
		t.Fatalf("change failed: %v", err)
	}
	if res.Result != "success" || res.Old != "0" || res.New != "2" || res.Readback != "2" {
		t.Errorf("result = %+v", res)
	}
	if len(f.writer.writes) != 1 || f.writer.writes[0].value != "2" {
		t.Fatalf("writes = %+v", f.writer.writes)
	}
	if f.writer.closes != 1 {
		t.Errorf("writer closes = %d, want 1", f.writer.closes)
	}
	audits, err := auth.AuditRecords(f.ctx, f.db, 10)
	if err != nil {
		t.Fatal(err)
	}
	var settingAudits []auth.AuditRecord
	for _, a := range audits {
		if a.Event == auth.EventInverterSetting {
			settingAudits = append(settingAudits, a)
		}
	}
	if len(settingAudits) != 1 {
		t.Fatalf("setting audit rows = %d, want 1", len(settingAudits))
	}
	a := settingAudits[0]
	if a.Username != "admin" || a.IP != "203.0.113.7" {
		t.Errorf("audit identity = %+v", a)
	}
	for _, want := range []string{`"setting":"output_source_priority"`, `"old":"0"`, `"new":"2"`, `"readback":"2"`, `"result":"success"`} {
		if !strings.Contains(a.Detail, want) {
			t.Errorf("audit detail %q missing %q", a.Detail, want)
		}
	}
	evs, err := events.List(f.ctx, f.db, events.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	if len(evs) != 1 || evs[0].Code != events.CodeSettingChanged {
		t.Fatalf("events = %+v, want one setting_changed", evs)
	}
	if evs[0].Params["old"] != "0" || evs[0].Params["new"] != "2" || evs[0].Params["user"] != "admin" {
		t.Errorf("event params = %+v", evs[0].Params)
	}

	if _, err := f.change("1", "correct horse battery"); !errors.Is(err, ErrRateLimited) {
		t.Fatalf("second change error = %v, want ErrRateLimited", err)
	}
	if len(f.writer.writes) != 1 {
		t.Errorf("rate-limited request wrote: %+v", f.writer.writes)
	}
	f.clk.Advance(11 * time.Second)
	if _, err := f.change("1", "correct horse battery"); err != nil {
		t.Fatalf("change after cooldown failed: %v", err)
	}
}

func TestReadbackMismatchFailsAndAuditsWithoutChangedEvent(t *testing.T) {
	f := newFixture(t, alwaysVerified, nil)
	f.enable()
	f.writer.ignoreWrite = true
	res, err := f.change("2", "correct horse battery")
	if !errors.Is(err, ErrReadbackMismatch) {
		t.Fatalf("error = %v, want ErrReadbackMismatch", err)
	}
	if res.Result != "readback_mismatch" || res.Readback != "0" {
		t.Errorf("result = %+v", res)
	}
	audits, err := auth.AuditRecords(f.ctx, f.db, 10)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, a := range audits {
		if a.Event == auth.EventInverterSetting && strings.Contains(a.Detail, `"result":"readback_mismatch"`) {
			found = true
		}
	}
	if !found {
		t.Error("read-back mismatch was not recorded in audit detail")
	}
	evs, err := events.List(f.ctx, f.db, events.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	if len(evs) != 0 {
		t.Errorf("mismatch recorded a setting_changed event: %+v", evs)
	}
}

func TestSnapshotDefaultIsUnverifiedAndDisabled(t *testing.T) {
	f := newFixture(t, nil, nil)
	snaps, err := f.svc.Snapshot(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(snaps) != 1 || len(snaps[0].Settings) != 2 {
		t.Fatalf("snapshots = %+v", snaps)
	}
	for _, ss := range snaps[0].Settings {
		if ss.CanChange {
			t.Errorf("default setting %s is changeable", ss.Setting.Key)
		}
		if ss.Verified || ss.Support != driver.Experimental {
			t.Errorf("default support for %s = %+v", ss.Setting.Key, ss.Support)
		}
		if len(ss.ReasonKeys) != 2 || ss.ReasonKeys[0] != ReasonUnverified || ss.ReasonKeys[1] != ReasonDisabled {
			t.Errorf("reasons for %s = %v", ss.Setting.Key, ss.ReasonKeys)
		}
	}
}
