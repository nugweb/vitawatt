package main

import (
	"context"
	"fmt"
	"io"
	"net/url"
	"path/filepath"
	"time"

	"github.com/nugweb/vitawatt/internal/auth"
	"github.com/nugweb/vitawatt/internal/config"
	"github.com/nugweb/vitawatt/internal/store"
)

func init() {
	register("admin", command{
		summary: "Admin maintenance commands: reset-token [username]",
		run:     runAdmin,
	})
}

func runAdmin(ctx context.Context, args []string, stdout, _ io.Writer) error {
	if len(args) == 0 || args[0] != "reset-token" {
		return fmt.Errorf("usage: vitawatt admin reset-token [username]")
	}
	if len(args) > 2 {
		return fmt.Errorf("usage: vitawatt admin reset-token [username]")
	}
	username := ""
	if len(args) == 2 {
		username = args[1]
	}
	cfg, err := config.FromEnv()
	if err != nil {
		return fmt.Errorf("invalid configuration:\n%w", err)
	}
	db, err := store.Open(store.Path(cfg.DataDir, cfg.Demo))
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()
	if _, err := db.Migrate(ctx, filepath.Join(cfg.DataDir, "backups")); err != nil {
		return err
	}
	svc := auth.NewService(db, auth.Options{})
	token, user, err := svc.IssueResetToken(ctx, username, time.Now())
	if err != nil {
		return err
	}
	if _, err := fmt.Fprintf(stdout, "reset token for %s: %s\n", user.Username, token); err != nil {
		return err
	}
	_, err = fmt.Fprintf(stdout, "open /reset?token=%s\n", url.QueryEscape(token))
	return err
}
