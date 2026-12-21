package main

import (
	"context"
	"fmt"
	"io"

	"github.com/nugweb/vitawatt/internal/config"
	"github.com/nugweb/vitawatt/internal/history"
	"github.com/nugweb/vitawatt/internal/store"
)

func init() {
	register("backup", command{
		summary: "Write a consistent database backup into data/backups and rotate old ones",
		run:     runBackup,
	})
}

func runBackup(ctx context.Context, _ []string, stdout, _ io.Writer) error {
	cfg, err := config.FromEnv()
	if err != nil {
		return fmt.Errorf("invalid configuration:\n%w", err)
	}
	db, err := store.Open(store.Path(cfg.DataDir, cfg.Demo))
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()
	path, err := history.Backup(ctx, db, history.BackupOptions{})
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(stdout, path)
	return err
}
