package main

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
	"github.com/nugweb/vitawatt/internal/store"
)

func TestAdminResetTokenCommand(t *testing.T) {
	dataDir := filepath.Join(t.TempDir(), "data")
	db, err := store.Open(store.Path(dataDir, false))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if _, err := db.Migrate(ctx, filepath.Join(dataDir, "backups")); err != nil {
		t.Fatal(err)
	}
	svc := auth.NewService(db, auth.Options{Sleep: func(context.Context, time.Duration) bool { return true }})
	token, err := svc.EnsureSetupToken(ctx, slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil)), "http://localhost", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.CompleteSetup(ctx, token, auth.SetupInput{
		Username: "admin", Password: "correct horse battery", Language: "en", Timezone: "UTC",
	}, time.Now(), "127.0.0.1"); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	t.Setenv("VITAWATT_DATA_DIR", dataDir)
	var out, errb bytes.Buffer
	if code := run(ctx, []string{"admin", "reset-token"}, &out, &errb); code != 0 {
		t.Fatalf("admin reset-token exited %d: %s", code, errb.String())
	}
	output := out.String()
	if !strings.Contains(output, "/reset?token=") {
		t.Fatalf("output missing reset URL: %s", output)
	}
	firstLine := strings.Split(strings.TrimSpace(output), "\n")[0]
	idx := strings.LastIndex(firstLine, ": ")
	if idx < 0 {
		t.Fatalf("cannot parse token from %q", firstLine)
	}
	resetToken := strings.TrimSpace(firstLine[idx+2:])
	if resetToken == "" {
		t.Fatal("empty reset token")
	}

	db2, err := store.Open(store.Path(dataDir, false))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db2.Close() }()
	svc2 := auth.NewService(db2, auth.Options{Sleep: func(context.Context, time.Duration) bool { return true }})
	if _, err := svc2.ConsumeResetToken(ctx, resetToken, "new admin passphrase", time.Now(), "cli"); err != nil {
		t.Fatalf("consume reset token: %v", err)
	}
	if _, err := svc2.ConsumeResetToken(ctx, resetToken, "another admin passphrase", time.Now(), "cli"); !errors.Is(err, auth.ErrResetTokenInvalid) {
		t.Errorf("reset token reuse error = %v", err)
	}
	if _, err := svc2.Login(ctx, auth.LoginInput{Username: "admin", Password: "correct horse battery", IP: "127.0.0.1"}); !errors.Is(err, auth.ErrInvalidCredentials) {
		t.Errorf("old password login error = %v", err)
	}
	if _, err := svc2.Login(ctx, auth.LoginInput{Username: "admin", Password: "new admin passphrase", IP: "127.0.0.1"}); err != nil {
		t.Errorf("new password login failed: %v", err)
	}
}
