package history

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/nugweb/vitawatt/internal/store"
)

const (
	// DefaultBackupKeep is how many backups rotation keeps by default.
	DefaultBackupKeep = 7
	settingBackupKeep = "backup_keep"
)

// BackupOptions tunes a backup run. Zero values use defaults.
type BackupOptions struct {
	Dir   string    // default <data dir>/backups
	Keep  int       // 0 means read the backup_keep setting (default 7)
	Label string    // default "backup"
	Now   time.Time // default time.Now()
}

// BackupKeep reads how many backups rotation should keep.
func BackupKeep(ctx context.Context, db *store.DB) (int, error) {
	var tables int
	if err := db.QueryRowContext(ctx,
		`SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name = 'settings'`).Scan(&tables); err != nil {
		return 0, fmt.Errorf("history: check settings table: %w", err)
	}
	if tables == 0 {
		return DefaultBackupKeep, nil
	}
	raw, ok, err := db.GetSetting(ctx, settingBackupKeep)
	if err != nil {
		return 0, fmt.Errorf("history: read backup setting: %w", err)
	}
	if !ok || raw == "" {
		return DefaultBackupKeep, nil
	}
	keep, err := strconv.Atoi(raw)
	if err != nil || keep < 1 {
		return 0, fmt.Errorf("history: backup_keep setting %q is not a positive whole number", raw)
	}
	return keep, nil
}

// SetBackupKeep stores how many backups rotation keeps.
func SetBackupKeep(ctx context.Context, db *store.DB, keep int) error {
	if keep < 1 {
		return fmt.Errorf("history: backup keep must be at least 1, got %d", keep)
	}
	if err := db.SetSetting(ctx, settingBackupKeep, strconv.Itoa(keep)); err != nil {
		return fmt.Errorf("history: write backup setting: %w", err)
	}
	return nil
}

// Backup writes a consistent VACUUM INTO snapshot into the backup directory
// and rotates older backups of this database beyond Keep.
func Backup(ctx context.Context, db *store.DB, opt BackupOptions) (string, error) {
	dir := opt.Dir
	if dir == "" {
		dir = filepath.Join(filepath.Dir(db.Path()), "backups")
	}
	keep := opt.Keep
	if keep <= 0 {
		var err error
		keep, err = BackupKeep(ctx, db)
		if err != nil {
			return "", err
		}
	}
	label := opt.Label
	if label == "" {
		label = "backup"
	}
	now := opt.Now
	if now.IsZero() {
		now = time.Now()
	}
	path, err := db.Backup(ctx, dir, label, now)
	if err != nil {
		return "", err
	}
	if err := rotateBackups(dir, db.Path(), keep); err != nil {
		return path, err
	}
	return path, nil
}

// rotateBackups keeps the newest keep backups written for dbPath. Unrelated
// files in the backup directory are never touched.
func rotateBackups(dir, dbPath string, keep int) error {
	prefix := strings.TrimSuffix(filepath.Base(dbPath), filepath.Ext(dbPath)) + "-"
	entries, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("history: list backups: %w", err)
	}
	type backupFile struct {
		name string
		at   time.Time
	}
	var files []backupFile
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if !strings.HasPrefix(name, prefix) || !strings.HasSuffix(name, ".db") {
			continue
		}
		at := backupTime(name)
		if at.IsZero() {
			if info, err := e.Info(); err == nil {
				at = info.ModTime()
			}
		}
		files = append(files, backupFile{name: name, at: at})
	}
	sort.Slice(files, func(i, j int) bool {
		if files[i].at.Equal(files[j].at) {
			return files[i].name < files[j].name
		}
		return files[i].at.After(files[j].at) // newest first
	})
	for i := keep; i < len(files); i++ {
		if err := os.Remove(filepath.Join(dir, files[i].name)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("history: remove old backup %s: %w", files[i].name, err)
		}
	}
	return nil
}

const backupStampLayout = "20060102T150405Z"

// backupTime parses the timestamp suffix that store.DB.Backup puts in a name.
func backupTime(name string) time.Time {
	base := strings.TrimSuffix(name, ".db")
	if len(base) < len(backupStampLayout)+1 {
		return time.Time{}
	}
	stamp := base[len(base)-len(backupStampLayout):]
	if base[len(base)-len(backupStampLayout)-1] != '-' {
		return time.Time{}
	}
	t, err := time.Parse(backupStampLayout, stamp)
	if err != nil {
		return time.Time{}
	}
	return t
}
