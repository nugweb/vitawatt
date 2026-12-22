package auth_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nugweb/vitawatt/internal/auth"
	"github.com/nugweb/vitawatt/internal/store"
)

func newService(t *testing.T, sleep func(context.Context, time.Duration) bool) (*auth.Service, *store.DB) {
	t.Helper()
	dir := t.TempDir()
	db, err := store.Open(store.Path(dir, false))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if _, err := db.Migrate(context.Background(), filepath.Join(dir, "backups")); err != nil {
		t.Fatal(err)
	}
	opt := auth.Options{}
	if sleep != nil {
		opt.Sleep = sleep
	}
	return auth.NewService(db, opt), db
}

func setupAdmin(t *testing.T, svc *auth.Service, now time.Time) auth.User {
	t.Helper()
	token, err := svc.EnsureSetupToken(context.Background(), slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil)), "http://localhost", now)
	if err != nil {
		t.Fatal(err)
	}
	u, err := svc.CompleteSetup(context.Background(), token, auth.SetupInput{
		Username: "Admin", DisplayName: "Boss", Password: "correct horse battery",
		Language: "id", Timezone: "Asia/Jakarta",
	}, now, "127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	return u
}

func TestSetupTokenIsLoggedSingleUseAndExpires(t *testing.T) {
	ctx := context.Background()
	svc, _ := newService(t, nil)
	now := time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC)

	exists, err := svc.AdminExists(ctx)
	if err != nil || exists {
		t.Fatalf("fresh DB should have no admin: %v, %v", exists, err)
	}
	var logBuf bytes.Buffer
	log := slog.New(slog.NewTextHandler(&logBuf, nil))
	token, err := svc.EnsureSetupToken(ctx, log, "http://localhost:31100", now)
	if err != nil {
		t.Fatal(err)
	}
	if token == "" {
		t.Fatal("no setup token generated")
	}
	if !strings.Contains(logBuf.String(), token) || !strings.Contains(logBuf.String(), "/setup?token=") {
		t.Errorf("setup log does not contain the token and URL: %s", logBuf.String())
	}
	if err := svc.CheckSetupToken(ctx, token, now); err != nil {
		t.Fatalf("fresh token should be valid: %v", err)
	}
	if err := svc.CheckSetupToken(ctx, "wrong", now); !errors.Is(err, auth.ErrSetupTokenInvalid) {
		t.Errorf("wrong token error = %v", err)
	}
	if err := svc.CheckSetupToken(ctx, token, now.Add(25*time.Hour)); !errors.Is(err, auth.ErrSetupTokenExpired) {
		t.Errorf("expired token error = %v", err)
	}

	admin, err := svc.CompleteSetup(ctx, token, auth.SetupInput{
		Username: "admin", Password: "correct horse battery", Language: "id", Timezone: "Asia/Jakarta",
	}, now, "127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	if !admin.IsAdmin() || admin.Language != "id" || admin.Timezone != "Asia/Jakarta" {
		t.Errorf("admin = %+v", admin)
	}
	if err := svc.CheckSetupToken(ctx, token, now); !errors.Is(err, auth.ErrSetupTokenInvalid) && !errors.Is(err, auth.ErrSetupAlreadyDone) {
		t.Errorf("used token error = %v", err)
	}
	if _, err := svc.CompleteSetup(ctx, token, auth.SetupInput{Username: "again", Password: "correct horse battery"}, now, ""); err == nil {
		t.Error("setup must not run twice")
	}
	exists, _ = svc.AdminExists(ctx)
	if !exists {
		t.Error("admin should exist after setup")
	}
}

func TestPasswordPolicyAndArgon2Hash(t *testing.T) {
	if err := auth.ValidatePassword("short"); !errors.Is(err, auth.ErrPasswordTooShort) {
		t.Errorf("short password error = %v", err)
	}
	if err := auth.ValidatePassword("unbelievable"); !errors.Is(err, auth.ErrPasswordCommon) {
		t.Errorf("common password error = %v", err)
	}
	if err := auth.ValidatePassword("correct horse battery"); err != nil {
		t.Errorf("good passphrase rejected: %v", err)
	}
	hash, err := auth.HashPassword("correct horse battery")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(hash, "$argon2id$v=19$m=19456,t=2,p=1$") {
		t.Errorf("hash format = %q", hash)
	}
	if ok, err := auth.VerifyPassword(hash, "correct horse battery"); err != nil || !ok {
		t.Errorf("verify good password = %v, %v", ok, err)
	}
	if ok, _ := auth.VerifyPassword(hash, "wrong password!!"); ok {
		t.Error("wrong password verified")
	}
}

func TestLoginSessionRotationLogoutAndExpiry(t *testing.T) {
	ctx := context.Background()
	svc, db := newService(t, nil)
	now := time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC)
	admin := setupAdmin(t, svc, now)

	bad, err := svc.Login(ctx, auth.LoginInput{Username: "admin", Password: "wrong password!!", IP: "127.0.0.1", Now: now})
	if !errors.Is(err, auth.ErrInvalidCredentials) || bad.Token != "" {
		t.Fatalf("wrong password login = %+v, %v", bad, err)
	}
	first, err := svc.Login(ctx, auth.LoginInput{Username: "admin", Password: "correct horse battery", IP: "127.0.0.1", UserAgent: "test", Now: now})
	if err != nil {
		t.Fatal(err)
	}
	if first.User.ID != admin.ID || first.Token == "" {
		t.Fatalf("login result = %+v", first)
	}
	user, sess, err := svc.ValidateSession(ctx, first.Token, now.Add(time.Minute))
	if err != nil || user.Username != "admin" || sess.ID != first.Session.ID {
		t.Fatalf("validate session = %+v, %+v, %v", user, sess, err)
	}

	// Logging in again rotates the old token away.
	second, err := svc.Login(ctx, auth.LoginInput{
		Username: "admin", Password: "correct horse battery", IP: "127.0.0.1",
		ExistingToken: first.Token, Now: now.Add(2 * time.Minute),
	})
	if err != nil {
		t.Fatal(err)
	}
	if second.Token == first.Token {
		t.Error("login must create a new session token")
	}
	if _, _, err := svc.ValidateSession(ctx, first.Token, now.Add(3*time.Minute)); !errors.Is(err, auth.ErrInvalidSession) {
		t.Errorf("old session should be rotated away: %v", err)
	}

	sessions, err := svc.ListSessions(ctx, admin.ID, now.Add(3*time.Minute))
	if err != nil || len(sessions) != 1 || sessions[0].ID != second.Session.ID {
		t.Fatalf("active sessions = %+v, %v", sessions, err)
	}
	if err := svc.RevokeSessionByID(ctx, admin, second.Session.ID, now.Add(4*time.Minute), "127.0.0.1"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := svc.ValidateSession(ctx, second.Token, now.Add(5*time.Minute)); !errors.Is(err, auth.ErrInvalidSession) {
		t.Errorf("revoked session still valid: %v", err)
	}

	third, err := svc.Login(ctx, auth.LoginInput{Username: "admin", Password: "correct horse battery", IP: "127.0.0.1", Now: now.Add(6 * time.Minute)})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.RevokeSessionByToken(ctx, third.Token, now.Add(7*time.Minute), "127.0.0.1"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := svc.ValidateSession(ctx, third.Token, now.Add(8*time.Minute)); !errors.Is(err, auth.ErrInvalidSession) {
		t.Errorf("logged-out session still valid: %v", err)
	}

	// Idle timeout: 30 minutes of no use invalidates the session.
	fourth, err := svc.Login(ctx, auth.LoginInput{Username: "admin", Password: "correct horse battery", IP: "127.0.0.1", Now: now})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := svc.ValidateSession(ctx, fourth.Token, now.Add(31*time.Minute)); !errors.Is(err, auth.ErrInvalidSession) {
		t.Errorf("idle session should expire: %v", err)
	}
	// Absolute timeout even with regular activity every 20 minutes.
	fifth, err := svc.Login(ctx, auth.LoginInput{Username: "admin", Password: "correct horse battery", IP: "127.0.0.1", Now: now})
	if err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 37; i++ {
		_, _, err = svc.ValidateSession(ctx, fifth.Token, now.Add(time.Duration(i)*20*time.Minute))
		if i < 37 && err != nil {
			t.Fatalf("session expired early at step %d: %v", i, err)
		}
	}
	if !errors.Is(err, auth.ErrInvalidSession) {
		t.Errorf("absolute session should expire: %v", err)
	}

	// Cookies: HTTP plain name, HTTPS __Host- prefix with Secure.
	reqHTTP := httptest.NewRequestWithContext(ctx, http.MethodGet, "http://example.test/", nil)
	reqHTTPS := httptest.NewRequestWithContext(ctx, http.MethodGet, "https://example.test/", nil)
	if c := auth.NewSessionCookie("tok", false, now.Add(time.Hour), now); c.Name != "vw_session" || c.Secure || !c.HttpOnly || c.SameSite != http.SameSiteLaxMode {
		t.Errorf("http cookie = %+v", c)
	}
	if c := auth.NewSessionCookie("tok", true, now.Add(time.Hour), now); c.Name != "__Host-vw_session" || !c.Secure || !c.HttpOnly || c.Path != "/" {
		t.Errorf("https cookie = %+v", c)
	}
	if auth.RequestHTTPS(reqHTTP) {
		t.Error("plain request should not be HTTPS")
	}
	if !auth.RequestHTTPS(reqHTTPS) {
		t.Error("TLS request should be HTTPS")
	}
	rows, err := db.QueryContext(ctx, `SELECT event FROM audit_log`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	events := map[string]bool{}
	for rows.Next() {
		var e string
		if err := rows.Scan(&e); err == nil {
			events[e] = true
		}
	}
	for _, want := range []string{auth.EventLoginFailed, auth.EventLoginSuccess, auth.EventSessionCreated, auth.EventLogout, auth.EventSessionRevoked} {
		if !events[want] {
			t.Errorf("audit log is missing %s", want)
		}
	}
}

func TestRolesAdminActionsAndLastAdmin(t *testing.T) {
	ctx := context.Background()
	svc, _ := newService(t, nil)
	now := time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC)
	admin := setupAdmin(t, svc, now)

	viewer, err := svc.CreateUser(ctx, admin, auth.NewUserInput{
		Username: "viewer", Password: "viewer passphrase!!", Role: auth.RoleViewer, Language: "en", Timezone: "UTC",
	}, now, "127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	if viewer.Role != auth.RoleViewer {
		t.Errorf("viewer = %+v", viewer)
	}
	if _, err := svc.CreateUser(ctx, viewer, auth.NewUserInput{
		Username: "other", Password: "another passphrase!", Role: auth.RoleViewer,
	}, now, "127.0.0.1"); !errors.Is(err, auth.ErrForbidden) {
		t.Errorf("viewer CreateUser error = %v", err)
	}
	if err := svc.SetRequire2FA(ctx, viewer, true, now, "127.0.0.1"); !errors.Is(err, auth.ErrForbidden) {
		t.Errorf("viewer SetRequire2FA error = %v", err)
	}

	// Duplicate usernames are rejected case-insensitively.
	if _, err := svc.CreateUser(ctx, admin, auth.NewUserInput{
		Username: "VIEWER", Password: "another passphrase!", Role: auth.RoleViewer,
	}, now, "127.0.0.1"); !errors.Is(err, auth.ErrUsernameTaken) {
		t.Errorf("duplicate username error = %v", err)
	}
	// Password policy applies to admin-created accounts.
	if _, err := svc.CreateUser(ctx, admin, auth.NewUserInput{
		Username: "weak", Password: "short", Role: auth.RoleViewer,
	}, now, "127.0.0.1"); !errors.Is(err, auth.ErrPasswordTooShort) {
		t.Errorf("weak password error = %v", err)
	}

	// The last admin cannot be demoted, disabled, or deleted.
	if err := svc.UpdateRole(ctx, admin, admin.ID, auth.RoleViewer, now, "127.0.0.1"); !errors.Is(err, auth.ErrLastAdmin) {
		t.Errorf("demote last admin error = %v", err)
	}
	if err := svc.SetUserDisabled(ctx, admin, admin.ID, true, now, "127.0.0.1"); !errors.Is(err, auth.ErrLastAdmin) {
		t.Errorf("disable last admin error = %v", err)
	}
	if err := svc.DeleteUser(ctx, admin, admin.ID, now, "127.0.0.1"); !errors.Is(err, auth.ErrLastAdmin) {
		t.Errorf("delete last admin error = %v", err)
	}

	// Role change rotates the target's sessions.
	login, err := svc.Login(ctx, auth.LoginInput{Username: "viewer", Password: "viewer passphrase!!", IP: "10.0.0.2", Now: now})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.UpdateRole(ctx, admin, viewer.ID, auth.RoleAdmin, now.Add(time.Minute), "127.0.0.1"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := svc.ValidateSession(ctx, login.Token, now.Add(2*time.Minute)); !errors.Is(err, auth.ErrInvalidSession) {
		t.Errorf("role change must revoke sessions: %v", err)
	}

	// Disable/enable and delete.
	if err := svc.SetUserDisabled(ctx, admin, viewer.ID, true, now.Add(3*time.Minute), "127.0.0.1"); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Login(ctx, auth.LoginInput{Username: "viewer", Password: "viewer passphrase!!", IP: "10.0.0.2", Now: now.Add(4 * time.Minute)}); !errors.Is(err, auth.ErrInvalidCredentials) {
		t.Errorf("disabled account login error = %v", err)
	}
	if err := svc.SetUserDisabled(ctx, admin, viewer.ID, false, now.Add(4*time.Minute), "127.0.0.1"); err != nil {
		t.Fatal(err)
	}
	if err := svc.DeleteUser(ctx, admin, viewer.ID, now.Add(5*time.Minute), "127.0.0.1"); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.GetUser(ctx, viewer.ID); !errors.Is(err, auth.ErrUserNotFound) {
		t.Errorf("deleted user lookup error = %v", err)
	}

	// Admin reset password forces a change at next login.
	u2, err := svc.CreateUser(ctx, admin, auth.NewUserInput{
		Username: "bob", Password: "bob original passphrase", Role: auth.RoleViewer,
	}, now, "127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.ResetPasswordByAdmin(ctx, admin, u2.ID, "bob temporary passphrase", now, "127.0.0.1"); err != nil {
		t.Fatal(err)
	}
	res, err := svc.Login(ctx, auth.LoginInput{Username: "bob", Password: "bob temporary passphrase", IP: "10.0.0.3", Now: now})
	if err != nil {
		t.Fatal(err)
	}
	if !res.User.MustChangePassword {
		t.Error("admin reset must set must_change_password")
	}
	if err := svc.ChangePassword(ctx, res.User, "wrong current pass", "new passphrase for bob", now, "10.0.0.3"); !errors.Is(err, auth.ErrWrongPassword) {
		t.Errorf("wrong current password error = %v", err)
	}
	if err := svc.ChangePassword(ctx, res.User, "bob temporary passphrase", "new passphrase for bob", now, "10.0.0.3"); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Login(ctx, auth.LoginInput{Username: "bob", Password: "bob temporary passphrase", IP: "10.0.0.3", Now: now}); !errors.Is(err, auth.ErrInvalidCredentials) {
		t.Errorf("old password after change error = %v", err)
	}
	if _, err := svc.Login(ctx, auth.LoginInput{Username: "bob", Password: "new passphrase for bob", IP: "10.0.0.3", Now: now}); err != nil {
		t.Errorf("new password login failed: %v", err)
	}
}

func TestAuditRecordsAreNewestFirstByTime(t *testing.T) {
	ctx := context.Background()
	_, db := newService(t, nil)
	newer := time.Date(2026, 12, 22, 2, 0, 0, 0, time.UTC)
	older := newer.Add(-time.Hour)
	// Insert the newer entry first so insertion order differs from time order.
	if err := auth.Audit(ctx, db, auth.AuditEntry{At: newer, Event: auth.EventLoginSuccess, Username: "newer"}); err != nil {
		t.Fatal(err)
	}
	if err := auth.Audit(ctx, db, auth.AuditEntry{At: older, Event: auth.EventLoginFailed, Username: "older"}); err != nil {
		t.Fatal(err)
	}
	records, err := auth.AuditRecords(ctx, db, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(records) < 2 || records[0].Username != "newer" {
		t.Fatalf("audit records not newest first: %+v", records)
	}
}

func TestTOTPEnrollmentRecoveryCodesAndRequired2FA(t *testing.T) {
	ctx := context.Background()
	svc, _ := newService(t, nil)
	now := time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC)
	admin := setupAdmin(t, svc, now)

	if err := svc.SetRequire2FA(ctx, admin, true, now, "127.0.0.1"); err != nil {
		t.Fatal(err)
	}
	if required, err := svc.Require2FA(ctx); err != nil || !required {
		t.Errorf("Require2FA = %v, %v", required, err)
	}
	viewer, err := svc.CreateUser(ctx, admin, auth.NewUserInput{
		Username: "viewer", Password: "viewer passphrase!!", Role: auth.RoleViewer,
	}, now, "127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	// Login without TOTP is limited until enrollment.
	pending, err := svc.Login(ctx, auth.LoginInput{Username: "viewer", Password: "viewer passphrase!!", IP: "10.0.0.4", Now: now})
	if err != nil {
		t.Fatal(err)
	}
	if !pending.Pending2FA || !pending.Session.Limited {
		t.Errorf("required 2FA login should be limited: %+v", pending)
	}
	user, sess, err := svc.ValidateSession(ctx, pending.Token, now)
	if err != nil || !sess.Limited || user.ID != viewer.ID {
		t.Errorf("limited session = %+v, %+v, %v", user, sess, err)
	}

	secret, uri, err := svc.BeginTOTPSetup(ctx, viewer.ID, now)
	if err != nil {
		t.Fatal(err)
	}
	if secret == "" || !strings.HasPrefix(uri, "otpauth://totp/") || !strings.Contains(uri, secret) {
		t.Errorf("TOTP setup = %q, %q", secret, uri)
	}
	if _, err := svc.EnableTOTP(ctx, viewer.ID, "000000", now, "10.0.0.4"); !errors.Is(err, auth.ErrInvalidCode) {
		t.Errorf("wrong TOTP code error = %v", err)
	}
	code, err := auth.TOTPCode(secret, now)
	if err != nil {
		t.Fatal(err)
	}
	codes, err := svc.EnableTOTP(ctx, viewer.ID, code, now, "10.0.0.4")
	if err != nil {
		t.Fatal(err)
	}
	if len(codes) != 10 {
		t.Fatalf("recovery codes = %d, want 10", len(codes))
	}
	// Enrolling clears the limited flag on the existing session.
	if _, sess, err := svc.ValidateSession(ctx, pending.Token, now); err != nil || sess.Limited {
		t.Errorf("session after enrollment = %+v, %v", sess, err)
	}

	// Login now requires a valid TOTP code.
	if _, err := svc.Login(ctx, auth.LoginInput{Username: "viewer", Password: "viewer passphrase!!", IP: "10.0.0.5", Now: now}); !errors.Is(err, auth.ErrInvalidCredentials) {
		t.Errorf("login without TOTP error = %v", err)
	}
	code2, _ := auth.TOTPCode(secret, now.Add(30*time.Second))
	if _, err := svc.Login(ctx, auth.LoginInput{Username: "viewer", Password: "viewer passphrase!!", Code: code2, IP: "10.0.0.5", Now: now}); err != nil {
		t.Fatalf("login with TOTP failed: %v", err)
	}

	// A recovery code works once.
	if _, err := svc.Login(ctx, auth.LoginInput{Username: "viewer", Password: "viewer passphrase!!", Code: codes[0], IP: "10.0.0.6", Now: now}); err != nil {
		t.Fatalf("login with recovery code failed: %v", err)
	}
	if _, err := svc.Login(ctx, auth.LoginInput{Username: "viewer", Password: "viewer passphrase!!", Code: codes[0], IP: "10.0.0.7", Now: now}); !errors.Is(err, auth.ErrInvalidCredentials) {
		t.Errorf("reused recovery code error = %v", err)
	}
	remaining, err := svc.RecoveryCodesRemaining(ctx, viewer.ID)
	if err != nil || remaining != 9 {
		t.Errorf("remaining recovery codes = %d, %v", remaining, err)
	}

	// Disabling 2FA needs a current code.
	if err := svc.DisableTOTP(ctx, viewer.ID, "000000", now, "10.0.0.8"); !errors.Is(err, auth.ErrInvalidCode) {
		t.Errorf("disable with wrong code = %v", err)
	}
	if err := svc.DisableTOTP(ctx, viewer.ID, code2, now, "10.0.0.8"); err != nil {
		t.Fatal(err)
	}
}

func TestRateLimitThrottlesExistingAndUnknownAlike(t *testing.T) {
	ctx := context.Background()
	var sleeps []time.Duration
	svc, _ := newService(t, func(_ context.Context, d time.Duration) bool {
		sleeps = append(sleeps, d)
		return true
	})
	now := time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC)
	admin := setupAdmin(t, svc, now)
	_ = admin

	attempt := func(username, ip string, n int) (time.Duration, error) {
		sleeps = nil
		_, err := svc.Login(ctx, auth.LoginInput{
			Username: username, Password: "definitely wrong password",
			IP: ip, Now: now.Add(time.Duration(n) * time.Second),
		})
		var d time.Duration
		if len(sleeps) > 0 {
			d = sleeps[len(sleeps)-1]
		}
		return d, err
	}

	var existingDelays, unknownDelays []time.Duration
	for i := 0; i < 6; i++ {
		d, err := attempt("admin", "10.0.0.10", i)
		if !errors.Is(err, auth.ErrInvalidCredentials) {
			t.Fatalf("existing attempt %d error = %v", i, err)
		}
		existingDelays = append(existingDelays, d)
	}
	for i := 0; i < 6; i++ {
		d, err := attempt("nobody", "10.0.0.11", i)
		if !errors.Is(err, auth.ErrInvalidCredentials) {
			t.Fatalf("unknown attempt %d error = %v", i, err)
		}
		unknownDelays = append(unknownDelays, d)
	}
	if existingDelays[0] != 0 || existingDelays[4] != 0 {
		t.Errorf("first five attempts should not be delayed: %v", existingDelays)
	}
	if existingDelays[5] <= 0 {
		t.Errorf("sixth failed attempt should be delayed: %v", existingDelays)
	}
	if existingDelays[5] != unknownDelays[5] {
		t.Errorf("existing delay %v != unknown delay %v", existingDelays[5], unknownDelays[5])
	}
	if unknownDelays[5] != time.Second {
		t.Errorf("first delay = %v, want 1s", unknownDelays[5])
	}
}

func TestCLIResetTokenSetsPasswordOnce(t *testing.T) {
	ctx := context.Background()
	svc, _ := newService(t, nil)
	now := time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC)
	admin := setupAdmin(t, svc, now)

	token, target, err := svc.IssueResetToken(ctx, "", now)
	if err != nil {
		t.Fatal(err)
	}
	if token == "" || target.ID != admin.ID {
		t.Fatalf("reset token = %q, %+v", token, target)
	}
	if _, err := svc.ConsumeResetToken(ctx, token, "brand new admin passphrase", now.Add(25*time.Hour), "127.0.0.1"); !errors.Is(err, auth.ErrResetTokenExpired) {
		t.Errorf("expired reset token error = %v", err)
	}
	if _, err := svc.ConsumeResetToken(ctx, "wrong", "brand new admin passphrase", now, "127.0.0.1"); !errors.Is(err, auth.ErrResetTokenInvalid) {
		t.Errorf("wrong reset token error = %v", err)
	}
	u, err := svc.ConsumeResetToken(ctx, token, "brand new admin passphrase", now, "127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	if u.ID != admin.ID {
		t.Errorf("reset user = %+v", u)
	}
	if _, err := svc.Login(ctx, auth.LoginInput{Username: "admin", Password: "correct horse battery", IP: "127.0.0.1", Now: now}); !errors.Is(err, auth.ErrInvalidCredentials) {
		t.Errorf("old admin password after reset = %v", err)
	}
	if _, err := svc.Login(ctx, auth.LoginInput{Username: "admin", Password: "brand new admin passphrase", IP: "127.0.0.1", Now: now}); err != nil {
		t.Errorf("new admin password login: %v", err)
	}
	if _, err := svc.ConsumeResetToken(ctx, token, "another brand new pass", now, "127.0.0.1"); !errors.Is(err, auth.ErrResetTokenInvalid) {
		t.Errorf("reused reset token error = %v", err)
	}
}

func TestRememberedSessionOutlivesOrdinaryOne(t *testing.T) {
	ctx := context.Background()
	svc, _ := newService(t, nil)
	now := time.Date(2026, 12, 23, 9, 0, 0, 0, time.UTC)
	setupAdmin(t, svc, now)
	login := func(remember bool) auth.LoginResult {
		t.Helper()
		res, err := svc.Login(ctx, auth.LoginInput{Username: "admin", Password: "correct horse battery", IP: "127.0.0.1", Remember: remember, Now: now})
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	ordinary, remembered := login(false), login(true)
	if ordinary.Session.Remember || !remembered.Session.Remember {
		t.Fatalf("remember flags = %v/%v", ordinary.Session.Remember, remembered.Session.Remember)
	}

	// Two days idle: the ordinary session is gone, the remembered one lives on.
	later := now.Add(48 * time.Hour)
	if _, _, err := svc.ValidateSession(ctx, ordinary.Token, later); !errors.Is(err, auth.ErrInvalidSession) {
		t.Errorf("ordinary session after 2 days: %v", err)
	}
	_, sess, err := svc.ValidateSession(ctx, remembered.Token, later)
	if err != nil {
		t.Fatalf("remembered session after 2 days: %v", err)
	}
	if !sess.Remember {
		t.Error("remember flag lost on validation")
	}

	// Use keeps pushing the idle deadline out, but never past the absolute one.
	for day := 3; day <= 89; day += 20 {
		if _, _, err := svc.ValidateSession(ctx, remembered.Token, now.Add(time.Duration(day)*24*time.Hour)); err != nil {
			t.Fatalf("remembered session on day %d: %v", day, err)
		}
	}
	if _, _, err := svc.ValidateSession(ctx, remembered.Token, now.Add(91*24*time.Hour)); !errors.Is(err, auth.ErrInvalidSession) {
		t.Errorf("remembered session should expire after 90 days: %v", err)
	}

	// An unused remembered session still lapses after 30 idle days.
	idle := login(true)
	if _, _, err := svc.ValidateSession(ctx, idle.Token, now.Add(31*24*time.Hour)); !errors.Is(err, auth.ErrInvalidSession) {
		t.Errorf("idle remembered session: %v", err)
	}
}

func TestSessionCookiePersistsOnlyWhenRemembered(t *testing.T) {
	now := time.Date(2026, 12, 23, 9, 0, 0, 0, time.UTC)
	sess := auth.Session{ExpiresAt: now.Add(90 * 24 * time.Hour), Remember: true}
	if c := auth.SessionCookie("tok", false, sess, now); c.MaxAge <= 0 || c.Expires.IsZero() {
		t.Errorf("remembered cookie should persist: %+v", c)
	}
	sess.Remember = false
	if c := auth.SessionCookie("tok", false, sess, now); c.MaxAge != 0 || !c.Expires.IsZero() || !c.HttpOnly {
		t.Errorf("ordinary cookie should end with the browser session: %+v", c)
	}
}
