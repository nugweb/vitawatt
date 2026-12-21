package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nugweb/vitawatt/internal/store"
)

func TestBackupCommandWritesRestorableSnapshot(t *testing.T) {
	dataDir := filepath.Join(t.TempDir(), "data")
	db, err := store.Open(store.Path(dataDir, false))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if _, err := db.Migrate(ctx, filepath.Join(dataDir, "backups")); err != nil {
		t.Fatal(err)
	}
	if err := db.SetSetting(ctx, "language", "id"); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	t.Setenv("VITAWATT_DATA_DIR", dataDir)
	var out, errb bytes.Buffer
	if code := run(ctx, []string{"backup"}, &out, &errb); code != 0 {
		t.Fatalf("backup command exited %d: %s", code, errb.String())
	}
	path := strings.TrimSpace(out.String())
	if path == "" {
		t.Fatal("backup command printed no path")
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("backup file missing: %v", err)
	}
	restored, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = restored.Close() }()
	got, ok, err := restored.GetSetting(ctx, "language")
	if err != nil || !ok || got != "id" {
		t.Errorf("restored setting = %q, %v, %v", got, ok, err)
	}
}
