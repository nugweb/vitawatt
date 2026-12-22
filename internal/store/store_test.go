package store

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func openTemp(t *testing.T) *DB {
	t.Helper()
	db, err := Open(filepath.Join(t.TempDir(), "data", "vitawatt.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func TestOpenSetsSafePragmas(t *testing.T) {
	db := openTemp(t)
	ctx := context.Background()
	var mode string
	if err := db.QueryRowContext(ctx, `PRAGMA journal_mode`).Scan(&mode); err != nil || mode != "wal" {
		t.Errorf("journal_mode = %q, %v; want wal", mode, err)
	}
	var fk int
	if err := db.QueryRowContext(ctx, `PRAGMA foreign_keys`).Scan(&fk); err != nil || fk != 1 {
		t.Errorf("foreign_keys = %d, %v; want 1", fk, err)
	}
	var busy int
	if err := db.QueryRowContext(ctx, `PRAGMA busy_timeout`).Scan(&busy); err != nil || busy != 5000 {
		t.Errorf("busy_timeout = %d, %v; want 5000", busy, err)
	}
	st, err := os.Stat(filepath.Dir(db.Path()))
	if err != nil || st.Mode().Perm() != 0o700 {
		t.Errorf("data dir mode = %v, %v; want 0700", st.Mode().Perm(), err)
	}
}

func TestMigrateFreshDatabase(t *testing.T) {
	db := openTemp(t)
	backups := filepath.Join(t.TempDir(), "backups")
	applied, err := db.Migrate(context.Background(), backups)
	if err != nil {
		t.Fatal(err)
	}
	if len(applied) != 8 || applied[0] != 1 || applied[1] != 2 || applied[2] != 3 || applied[3] != 4 || applied[4] != 5 || applied[5] != 6 || applied[6] != 7 || applied[7] != 8 {
		t.Fatalf("applied = %v, want [1 2 3 4 5 6 7 8]", applied)
	}
	if _, err := os.Stat(backups); err == nil {
		t.Error("a fresh database must not produce a backup")
	}
	if err := db.SetSetting(context.Background(), "language", "id"); err != nil {
		t.Fatal(err)
	}
	got, ok, err := db.GetSetting(context.Background(), "language")
	if err != nil || !ok || got != "id" {
		t.Errorf("GetSetting = %q, %v, %v", got, ok, err)
	}
	if _, ok, _ := db.GetSetting(context.Background(), "missing"); ok {
		t.Error("missing key should report not found")
	}
}

func TestMigrateIsIdempotent(t *testing.T) {
	db := openTemp(t)
	backups := filepath.Join(t.TempDir(), "backups")
	ctx := context.Background()
	if _, err := db.Migrate(ctx, backups); err != nil {
		t.Fatal(err)
	}
	applied, err := db.Migrate(ctx, backups)
	if err != nil {
		t.Fatal(err)
	}
	if len(applied) != 0 {
		t.Errorf("second run applied %v, want nothing", applied)
	}
	if _, err := os.Stat(backups); err == nil {
		t.Error("a no-op migration must not produce a backup")
	}
}

func TestMigrateBacksUpExistingDatabaseFirst(t *testing.T) {
	db := openTemp(t)
	ctx := context.Background()
	backups := filepath.Join(t.TempDir(), "backups")
	base, err := Migrations()
	if err != nil {
		t.Fatal(err)
	}
	clock := func() time.Time { return time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC) }
	if _, err := db.migrate(ctx, base, backups, clock); err != nil {
		t.Fatal(err)
	}
	if err := db.SetSetting(ctx, "keep", "me"); err != nil {
		t.Fatal(err)
	}

	nextVersion := base[len(base)-1].Version + 1
	next := append(append([]Migration{}, base...), Migration{
		Version: nextVersion, Name: "extra", SQL: `CREATE TABLE extra (id INTEGER PRIMARY KEY) STRICT;`,
	})
	applied, err := db.migrate(ctx, next, backups, clock)
	if err != nil {
		t.Fatal(err)
	}
	if len(applied) != 1 || applied[0] != nextVersion {
		t.Fatalf("applied = %v, want [%d]", applied, nextVersion)
	}

	files, err := os.ReadDir(backups)
	if err != nil || len(files) != 1 {
		t.Fatalf("backups = %v, %v; want exactly one", files, err)
	}
	if !strings.Contains(files[0].Name(), fmt.Sprintf("pre-migrate-%04d", nextVersion)) {
		t.Errorf("backup name %q should say which migration it precedes", files[0].Name())
	}

	// The backup is a valid database that still has the old data and not the new table.
	old, err := Open(filepath.Join(backups, files[0].Name()))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = old.Close() }()
	if v, ok, _ := old.GetSetting(ctx, "keep"); !ok || v != "me" {
		t.Errorf("backup lost data: %q, %v", v, ok)
	}
	var n int
	if err := old.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_master WHERE name = 'extra'`).Scan(&n); err != nil || n != 0 {
		t.Errorf("backup should predate the new table: %d, %v", n, err)
	}
}

func TestMigrateRefusesDatabaseFromNewerVersion(t *testing.T) {
	db := openTemp(t)
	ctx := context.Background()
	base, _ := Migrations()
	future := append(append([]Migration{}, base...), Migration{Version: base[len(base)-1].Version + 1, Name: "future", SQL: `SELECT 1;`})
	clock := time.Now
	if _, err := db.migrate(ctx, future, t.TempDir(), clock); err != nil {
		t.Fatal(err)
	}
	_, err := db.migrate(ctx, base, t.TempDir(), clock)
	if err == nil || !strings.Contains(err.Error(), "newer version") {
		t.Fatalf("want a clear newer-version error, got %v", err)
	}
}

func TestFailedMigrationRollsBack(t *testing.T) {
	db := openTemp(t)
	ctx := context.Background()
	base, _ := Migrations()
	nextVersion := base[len(base)-1].Version + 1
	bad := append(append([]Migration{}, base...), Migration{
		Version: nextVersion, Name: "broken", SQL: `CREATE TABLE half (id INTEGER) STRICT; THIS IS NOT SQL;`,
	})
	if _, err := db.migrate(ctx, bad, t.TempDir(), time.Now); err == nil {
		t.Fatal("want an error from the broken migration")
	}
	var n int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_master WHERE name = 'half'`).Scan(&n); err != nil || n != 0 {
		t.Errorf("table from a failed migration must not survive: %d, %v", n, err)
	}
	var v int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM schema_migrations WHERE version = ?`, nextVersion).Scan(&v); err != nil || v != 0 {
		t.Errorf("failed migration must not be recorded: %d, %v", v, err)
	}
}

func TestEmbeddedMigrationsAreOrderedAndNamed(t *testing.T) {
	migs, err := Migrations()
	if err != nil {
		t.Fatal(err)
	}
	if len(migs) == 0 || migs[0].Version != 1 {
		t.Fatalf("migrations = %+v", migs)
	}
	for i := 1; i < len(migs); i++ {
		if migs[i].Version != migs[i-1].Version+1 {
			t.Errorf("gap between %04d and %04d", migs[i-1].Version, migs[i].Version)
		}
	}
}
