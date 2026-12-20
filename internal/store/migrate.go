package store

import (
	"context"
	"embed"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"time"
)

//go:embed migrations/*.sql
var migrationFS embed.FS

// Migration is one forward-only schema change.
type Migration struct {
	Version int
	Name    string
	SQL     string
}

var migrationName = regexp.MustCompile(`^(\d{4})_([a-z0-9_]+)\.sql$`)

// Migrations returns the migrations embedded in the binary, ordered by version.
func Migrations() ([]Migration, error) {
	entries, err := migrationFS.ReadDir("migrations")
	if err != nil {
		return nil, fmt.Errorf("read embedded migrations: %w", err)
	}
	var out []Migration
	for _, e := range entries {
		m := migrationName.FindStringSubmatch(e.Name())
		if m == nil {
			return nil, fmt.Errorf("migration %q does not match NNNN_name.sql", e.Name())
		}
		v, _ := strconv.Atoi(m[1])
		body, err := migrationFS.ReadFile("migrations/" + e.Name())
		if err != nil {
			return nil, fmt.Errorf("read migration %s: %w", e.Name(), err)
		}
		out = append(out, Migration{Version: v, Name: m[2], SQL: string(body)})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Version < out[j].Version })
	for i := 1; i < len(out); i++ {
		if out[i].Version == out[i-1].Version {
			return nil, fmt.Errorf("duplicate migration version %04d", out[i].Version)
		}
	}
	return out, nil
}

// Migrate applies the embedded migrations that have not run yet. Before it
// changes an existing database it writes a consistent snapshot into backupDir.
// It returns the versions it applied.
func (d *DB) Migrate(ctx context.Context, backupDir string) ([]int, error) {
	migs, err := Migrations()
	if err != nil {
		return nil, err
	}
	return d.migrate(ctx, migs, backupDir, time.Now)
}

func (d *DB) migrate(ctx context.Context, migs []Migration, backupDir string, now func() time.Time) ([]int, error) {
	if _, err := d.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (
		version    INTEGER PRIMARY KEY,
		name       TEXT NOT NULL,
		applied_at TEXT NOT NULL
	)`); err != nil {
		return nil, fmt.Errorf("create schema_migrations: %w", err)
	}

	applied, err := d.appliedVersions(ctx)
	if err != nil {
		return nil, err
	}
	known := make(map[int]bool, len(migs))
	for _, m := range migs {
		known[m.Version] = true
	}
	for v := range applied {
		if !known[v] {
			return nil, fmt.Errorf("database has migration %04d which this version of VitaWatt does not know; it was written by a newer version, so upgrade VitaWatt instead of downgrading", v)
		}
	}

	var pending []Migration
	for _, m := range migs {
		if !applied[m.Version] {
			pending = append(pending, m)
		}
	}
	if len(pending) == 0 {
		return nil, nil
	}

	if len(applied) > 0 {
		if err := d.snapshot(ctx, backupDir, pending[0].Version, now()); err != nil {
			return nil, fmt.Errorf("back up before migrating: %w", err)
		}
	}

	var done []int
	for _, m := range pending {
		if err := d.apply(ctx, m, now()); err != nil {
			return done, fmt.Errorf("apply migration %04d_%s: %w", m.Version, m.Name, err)
		}
		done = append(done, m.Version)
	}
	return done, nil
}

func (d *DB) appliedVersions(ctx context.Context) (map[int]bool, error) {
	rows, err := d.QueryContext(ctx, `SELECT version FROM schema_migrations`)
	if err != nil {
		return nil, fmt.Errorf("read schema_migrations: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := map[int]bool{}
	for rows.Next() {
		var v int
		if err := rows.Scan(&v); err != nil {
			return nil, err
		}
		out[v] = true
	}
	return out, rows.Err()
}

func (d *DB) apply(ctx context.Context, m Migration, at time.Time) error {
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, m.SQL); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO schema_migrations (version, name, applied_at) VALUES (?, ?, ?)`,
		m.Version, m.Name, at.UTC().Format(time.RFC3339)); err != nil {
		return err
	}
	return tx.Commit()
}

// snapshot writes a consistent copy of the database with VACUUM INTO.
func (d *DB) snapshot(ctx context.Context, dir string, beforeVersion int, at time.Time) error {
	_, err := d.Backup(ctx, dir, fmt.Sprintf("pre-migrate-%04d", beforeVersion), at)
	return err
}

// Backup writes a consistent snapshot of the database into dir and returns its
// path. label becomes part of the file name.
func (d *DB) Backup(ctx context.Context, dir, label string, at time.Time) (string, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("create backup directory: %w", err)
	}
	name := fmt.Sprintf("%s-%s-%s.db", trimExt(filepath.Base(d.path)), label, at.UTC().Format("20060102T150405Z"))
	dest := filepath.Join(dir, name)
	if _, err := os.Stat(dest); err == nil {
		return "", fmt.Errorf("backup %s already exists", dest)
	}
	if _, err := d.ExecContext(ctx, `VACUUM INTO ?`, dest); err != nil {
		return "", fmt.Errorf("write backup: %w", err)
	}
	return dest, nil
}

func trimExt(name string) string {
	return name[:len(name)-len(filepath.Ext(name))]
}
