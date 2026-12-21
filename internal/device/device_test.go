package device

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nugweb/vitawatt/internal/metric"
	"github.com/nugweb/vitawatt/internal/store"
)

func openDB(t *testing.T) *store.DB {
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
	return db
}

func TestSaveListDeleteAndSecretStripping(t *testing.T) {
	db := openDB(t)
	ctx := context.Background()
	now := time.Date(2026, 6, 21, 10, 0, 0, 0, time.UTC)
	cfg, err := Save(ctx, db, Config{
		Name:   "House BMS",
		Kind:   KindBMS,
		Driver: "simulator-bms",
		Params: map[string]string{"address": "sim-bms", "api_token": "SECRET-VALUE", "password": "hunter2"},
	}, now)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.ID != "house-bms" {
		t.Errorf("id = %q, want house-bms", cfg.ID)
	}
	if _, ok := cfg.Params["api_token"]; ok {
		t.Error("secret param should be stripped")
	}
	var raw string
	if err := db.QueryRowContext(ctx, `SELECT params FROM devices WHERE id = ?`, cfg.ID).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(raw, "SECRET-VALUE") || strings.Contains(raw, "hunter2") {
		t.Errorf("database must not contain secrets: %s", raw)
	}

	second, err := Save(ctx, db, Config{Name: "House BMS", Kind: KindBMS, Driver: "simulator-bms"}, now)
	if err != nil {
		t.Fatal(err)
	}
	if second.ID != "house-bms-2" {
		t.Errorf("duplicate name id = %q, want house-bms-2", second.ID)
	}

	got, err := Get(ctx, db, cfg.ID)
	if err != nil || got.Name != "House BMS" || got.Params["address"] != "sim-bms" {
		t.Fatalf("Get = %+v, %v", got, err)
	}
	list, err := List(ctx, db)
	if err != nil || len(list) != 2 {
		t.Fatalf("List = %d, %v", len(list), err)
	}
	if err := Delete(ctx, db, cfg.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := Get(ctx, db, cfg.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("Get after delete = %v, want ErrNotFound", err)
	}
	if err := Delete(ctx, db, cfg.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("second delete = %v, want ErrNotFound", err)
	}
	if _, err := Save(ctx, db, Config{Name: "", Kind: KindBMS, Driver: "x"}, now); !errors.Is(err, ErrNameRequired) {
		t.Errorf("empty name = %v, want ErrNameRequired", err)
	}
	if _, err := Save(ctx, db, Config{Name: "x", Kind: "solar", Driver: "x"}, now); !errors.Is(err, ErrInvalidKind) {
		t.Errorf("bad kind = %v, want ErrInvalidKind", err)
	}
}

func TestSimulatorServices(t *testing.T) {
	ctx := context.Background()
	svc := DefaultServices(true)
	ble, err := svc.Scanner.Scan(ctx)
	if err != nil || len(ble) != 1 || ble[0].Name == "" || ble[0].RSSI >= 0 {
		t.Fatalf("scan = %+v, %v", ble, err)
	}
	ports, err := svc.Serial.List(ctx)
	if err != nil || len(ports) == 0 || ports[0].Path == "" {
		t.Fatalf("ports = %+v, %v", ports, err)
	}
	report, err := svc.Prober.Probe(ctx, ports[0].Path, "simulator")
	if err != nil || !report.Compatible || report.Protocol != "pi30" {
		t.Fatalf("probe = %+v, %v", report, err)
	}
	if _, err := svc.Prober.Probe(ctx, "/dev/ttyUSB9", "simulator"); !errors.Is(err, ErrNoPort) {
		t.Errorf("probe missing port = %v, want ErrNoPort", err)
	}
	vals, err := svc.Tester.TestRead(ctx, Config{Kind: KindBMS, Driver: "simulator-bms"})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := vals[metric.BMSSOC]; !ok {
		t.Error("BMS read should report SOC")
	}
	inv, err := svc.Tester.TestRead(ctx, Config{Kind: KindInverter, Driver: "simulator"})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := inv[metric.PVPower]; !ok {
		t.Error("inverter read should report PV power")
	}
	if _, err := svc.Tester.TestRead(ctx, Config{Kind: KindInverter, Driver: "pi30"}); !errors.Is(err, ErrUnsupportedDriver) {
		t.Errorf("unsupported driver = %v, want ErrUnsupportedDriver", err)
	}
	empty := DefaultServices(false)
	if list, err := empty.Scanner.Scan(ctx); err != nil || len(list) != 0 {
		t.Errorf("non-demo scanner = %+v, %v; want empty", list, err)
	}
	if _, err := (UnavailableScanner{Err: errors.New("no system D-Bus")}).Scan(ctx); !errors.Is(err, ErrScannerUnavailable) {
		t.Errorf("unavailable scanner = %v, want ErrScannerUnavailable", err)
	}
}
