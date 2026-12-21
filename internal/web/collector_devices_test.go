package web

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nugweb/vitawatt/internal/auth"
	"github.com/nugweb/vitawatt/internal/collector"
	"github.com/nugweb/vitawatt/internal/device"
	"github.com/nugweb/vitawatt/internal/driver"
	"github.com/nugweb/vitawatt/internal/driver/simulator"
	"github.com/nugweb/vitawatt/internal/events"
	"github.com/nugweb/vitawatt/internal/history"
	"github.com/nugweb/vitawatt/internal/metric"
	"github.com/nugweb/vitawatt/internal/store"
)

func TestSavingRenamingAndDeletingDeviceUpdatesRunningCollector(t *testing.T) {
	dir := t.TempDir()
	db, err := store.Open(store.Path(dir, false))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if _, err := db.Migrate(context.Background(), filepath.Join(dir, "backups")); err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	world := simulator.NewWorld(simulator.Options{Seed: 1, Location: time.UTC, InitialSOC: 0.6})
	reg := driver.NewRegistry()
	simulator.Register(reg, world)
	col, err := collector.New(collector.Options{
		DB: db, Registry: reg, Origin: driver.OriginReal, Log: log, Location: time.UTC,
		Interval: 20 * time.Millisecond,
		Supervisor: driver.Options{
			Log: log, Interval: 20 * time.Millisecond,
			BackoffBase: 10 * time.Millisecond, BackoffMax: 20 * time.Millisecond,
		},
		Writer: history.WriterOptions{Origin: driver.OriginReal, Interval: 20 * time.Millisecond, FlushInterval: 50 * time.Millisecond},
		Events: events.Options{Log: log},
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := col.Start(ctx, nil); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = col.Close() })

	svc := auth.NewService(db, auth.Options{Sleep: func(context.Context, time.Duration) bool { return true }})
	rt, err := NewRouter(Options{
		Location: time.UTC, Log: log, Auth: svc, Home: col.Source(), DeviceApplier: col,
		Devices: device.DefaultServices(true),
	})
	if err != nil {
		t.Fatal(err)
	}
	h := &webHarness{t: t, h: rt, router: rt, svc: svc, db: db, dir: dir}
	h.setupAdmin()
	cookie := h.loginCookie("admin", "correct horse battery")

	body := h.request(http.MethodGet, "http://example.test/", nil, cookie).Body.String()
	if !strings.Contains(body, "No devices yet") {
		t.Fatalf("home with no configured devices should show the empty state: %s", body)
	}

	rec := h.request(http.MethodPost, "http://example.test/settings/devices", url.Values{
		"name": {""}, "kind": {"bms"}, "driver": {"simulator-bms"}, "address": {"sim-bms"},
	}, cookie)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("save device = %d body=%s", rec.Code, rec.Body.String())
	}
	list, err := device.List(context.Background(), db)
	if err != nil || len(list) != 1 {
		t.Fatalf("saved devices = %+v, %v", list, err)
	}
	if list[0].Name != "Battery" {
		t.Errorf("empty name default = %q, want friendlier Battery (not the MAC)", list[0].Name)
	}
	snap := col.Supervisor().Snapshot()
	if len(snap) != 1 || snap[0].Config.ID != list[0].ID || snap[0].Config.Name != "Battery" {
		t.Fatalf("supervisor snapshot after save = %+v", snap)
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		snap = col.Supervisor().Snapshot()
		if len(snap) == 1 && snap[0].Latest != nil && snap[0].Latest.Values[metric.BMSSOC] > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("new device did not produce a reading: %+v", snap)
		}
		time.Sleep(20 * time.Millisecond)
	}

	// Renaming an existing device applies immediately too.
	rec = h.request(http.MethodPost, "http://example.test/settings/devices", url.Values{
		"id": {list[0].ID}, "name": {"Main battery"}, "kind": {"bms"}, "driver": {"simulator-bms"}, "address": {"sim-bms"},
	}, cookie)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("rename device = %d body=%s", rec.Code, rec.Body.String())
	}
	snap = col.Supervisor().Snapshot()
	if len(snap) != 1 || snap[0].Config.Name != "Main battery" {
		t.Fatalf("supervisor snapshot after rename = %+v", snap)
	}

	// Removing the device from settings removes it from the running supervisor.
	rec = h.request(http.MethodPost, "http://example.test/settings/devices/delete", url.Values{"id": {list[0].ID}}, cookie)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("delete device = %d body=%s", rec.Code, rec.Body.String())
	}
	if snap := col.Supervisor().Snapshot(); len(snap) != 0 {
		t.Fatalf("supervisor snapshot after delete = %+v", snap)
	}
	body = h.request(http.MethodGet, "http://example.test/", nil, cookie).Body.String()
	if !strings.Contains(body, "No devices yet") {
		t.Fatal("home must show the empty state again after the last device is removed")
	}
}

func TestWizardDefaultsFriendlyNamesInsteadOfMACOrPort(t *testing.T) {
	h := newTask11Harness(t, false, nil, nil)
	admin := h.setupAdmin()
	cookie := h.loginCookie("admin", "correct horse battery")
	ctx := context.Background()

	rec := h.request(http.MethodPost, "http://example.test/wizard/bms", url.Values{
		"action": {"save"}, "address": {"00:00:5E:00:53:01"}, "driver": {"ant-ble"}, "name": {""},
	}, cookie)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("wizard bms save = %d body=%s", rec.Code, rec.Body.String())
	}
	rec = h.request(http.MethodPost, "http://example.test/wizard/inverter", url.Values{
		"action": {"save"}, "port": {"/dev/ttyUSB0"}, "driver": {"pi30"}, "name": {""},
	}, cookie)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("wizard inverter save = %d body=%s", rec.Code, rec.Body.String())
	}
	list, err := device.List(ctx, h.db)
	if err != nil || len(list) != 2 {
		t.Fatalf("devices = %+v, %v", list, err)
	}
	names := map[device.Kind]string{}
	for _, d := range list {
		names[d.Kind] = d.Name
	}
	if names[device.KindBMS] != "Battery" || names[device.KindInverter] != "Inverter" {
		t.Errorf("wizard default names = %+v, want Battery and Inverter", names)
	}

	if _, err := h.svc.UpdatePreferences(ctx, admin, "id", "UTC", time.Now(), "127.0.0.1"); err != nil {
		t.Fatal(err)
	}
	rec = h.request(http.MethodPost, "http://example.test/settings/devices", url.Values{
		"name": {""}, "kind": {"bms"}, "driver": {"simulator-bms"}, "address": {"sim-bms"},
	}, cookie)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("settings save in id = %d body=%s", rec.Code, rec.Body.String())
	}
	list, err = device.List(ctx, h.db)
	if err != nil {
		t.Fatal(err)
	}
	var defaultBMS string
	for _, d := range list {
		if d.Driver == "simulator-bms" {
			defaultBMS = d.Name
		}
	}
	if defaultBMS != "Baterai" {
		t.Errorf("Indonesian friendly default = %q, want Baterai", defaultBMS)
	}
}
