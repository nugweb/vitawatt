package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/nugweb/vitawatt/internal/clock"
	"github.com/nugweb/vitawatt/internal/store"
)

// Roles.
const (
	RoleAdmin  = "admin"
	RoleViewer = "viewer"
)

// Settings keys written by this package.
const (
	settingSetupTokenHash    = "setup_token_hash"
	settingSetupTokenExpires = "setup_token_expires_at" //nolint:gosec // setting key name, not a credential
	settingResetTokenHash    = "admin_reset_token_hash"
	settingResetTokenUserID  = "admin_reset_token_user_id"
	settingResetTokenExpires = "admin_reset_token_expires_at"
	settingRequire2FA        = "require_2fa"
	settingInstanceTimezone  = "instance_timezone"
	sessionCookieHTTPS       = "__Host-vw_session"
	sessionCookieHTTP        = "vw_session"
	defaultIdleTimeout       = 30 * time.Minute
	defaultAbsoluteTimeout   = 12 * time.Hour
	defaultRememberIdle      = 30 * 24 * time.Hour
	defaultRememberAbsolute  = 90 * 24 * time.Hour
	defaultSetupTTL          = 24 * time.Hour
	defaultResetTTL          = 24 * time.Hour
)

// Typed errors callers map to translated messages.
var (
	ErrInvalidCredentials    = errors.New("auth: invalid credentials")
	ErrInvalidSession        = errors.New("auth: invalid session")
	ErrForbidden             = errors.New("auth: forbidden")
	ErrUsernameTaken         = errors.New("auth: username already exists")
	ErrInvalidUsername       = errors.New("auth: invalid username")
	ErrInvalidRole           = errors.New("auth: invalid role")
	ErrInvalidLanguage       = errors.New("auth: invalid language")
	ErrInvalidTimezone       = errors.New("auth: invalid timezone")
	ErrUserNotFound          = errors.New("auth: user not found")
	ErrLastAdmin             = errors.New("auth: at least one active admin must remain")
	ErrSetupAlreadyDone      = errors.New("auth: setup has already been completed")
	ErrSetupTokenInvalid     = errors.New("auth: setup token is invalid")
	ErrSetupTokenExpired     = errors.New("auth: setup token has expired")
	ErrResetTokenInvalid     = errors.New("auth: reset token is invalid")
	ErrResetTokenExpired     = errors.New("auth: reset token has expired")
	ErrWrongPassword         = errors.New("auth: current password is incorrect")
	ErrInvalidCode           = errors.New("auth: invalid verification code")
	ErrReauthFailed          = errors.New("auth: re-authentication failed")
	ErrNoAdmin               = errors.New("auth: no admin account exists")
	ErrAdminUsernameRequired = errors.New("auth: more than one admin exists; specify a username")
	ErrSessionNotFound       = errors.New("auth: session not found")
	ErrTOTPAlreadyEnabled    = errors.New("auth: two-factor authentication is already enabled")
	ErrTOTPNotStarted        = errors.New("auth: two-factor setup has not been started")
)

// Options tunes the auth service. Zero values take safe defaults.
type Options struct {
	Clock           clock.Clock
	Sleep           func(context.Context, time.Duration) bool
	IdleTimeout     time.Duration
	AbsoluteTimeout time.Duration
	// RememberIdleTimeout and RememberAbsoluteTimeout apply to sessions
	// created with "stay signed in".
	RememberIdleTimeout     time.Duration
	RememberAbsoluteTimeout time.Duration
	SetupTTL                time.Duration
	ResetTTL                time.Duration
	RateLimit               RateLimitOptions
}

// Service is the authentication and user-management API.
type Service struct {
	db        *store.DB
	opt       Options
	dummyHash string
}

// NewService creates the service and prepares a dummy hash for constant-time
// handling of unknown usernames.
func NewService(db *store.DB, opt Options) *Service {
	if opt.Clock == nil {
		opt.Clock = clock.Real{}
	}
	if opt.Sleep == nil {
		opt.Sleep = opt.Clock.Sleep
	}
	if opt.IdleTimeout <= 0 {
		opt.IdleTimeout = defaultIdleTimeout
	}
	if opt.AbsoluteTimeout <= 0 {
		opt.AbsoluteTimeout = defaultAbsoluteTimeout
	}
	if opt.RememberIdleTimeout <= 0 {
		opt.RememberIdleTimeout = defaultRememberIdle
	}
	if opt.RememberAbsoluteTimeout <= 0 {
		opt.RememberAbsoluteTimeout = defaultRememberAbsolute
	}
	if opt.SetupTTL <= 0 {
		opt.SetupTTL = defaultSetupTTL
	}
	if opt.ResetTTL <= 0 {
		opt.ResetTTL = defaultResetTTL
	}
	opt.RateLimit.fill()
	dummy, err := HashPassword("dummy password for unknown account timing")
	if err != nil {
		dummy = ""
	}
	return &Service{db: db, opt: opt, dummyHash: dummy}
}

// DB returns the database the service writes to.
func (s *Service) DB() *store.DB { return s.db }

// Now returns the service clock's current time.
func (s *Service) Now() time.Time { return s.opt.Clock.Now() }

func (s *Service) nowOr(t time.Time) time.Time {
	if t.IsZero() {
		return s.opt.Clock.Now()
	}
	return t
}

// User is the public view of an account; secrets never leave the package here.
type User struct {
	ID                 int64
	Username           string
	DisplayName        string
	Role               string
	Language           string
	Timezone           string
	TOTPEnabled        bool
	MustChangePassword bool
	Disabled           bool
	CreatedAt          time.Time
	LastLoginAt        *time.Time
}

// IsAdmin reports whether u has the admin role.
func (u User) IsAdmin() bool { return u.Role == RoleAdmin }

type userRecord struct {
	User
	passwordHash string
	totpSecret   string
}

const userColumns = `id, username, display_name, password_hash, role, language, timezone,
	totp_secret, totp_enabled, must_change_password, disabled_at, last_login_at, created_at`

type rowScanner interface {
	Scan(dest ...any) error
}

func scanUser(sc rowScanner) (userRecord, error) {
	var (
		r         userRecord
		totpOn    int
		mustCh    int
		disabled  sql.NullString
		lastLogin sql.NullString
		created   string
	)
	if err := sc.Scan(&r.ID, &r.Username, &r.DisplayName, &r.passwordHash, &r.Role,
		&r.Language, &r.Timezone, &r.totpSecret, &totpOn, &mustCh, &disabled, &lastLogin, &created); err != nil {
		return userRecord{}, err
	}
	r.TOTPEnabled = totpOn != 0
	r.MustChangePassword = mustCh != 0
	r.Disabled = disabled.Valid && disabled.String != ""
	if lastLogin.Valid && lastLogin.String != "" {
		if t, err := parseTime(lastLogin.String); err == nil {
			r.LastLoginAt = &t
		}
	}
	if t, err := parseTime(created); err == nil {
		r.CreatedAt = t
	}
	return r, nil
}

func formatTime(t time.Time) string { return t.UTC().Format(time.RFC3339Nano) }

func parseTime(s string) (time.Time, error) { return time.Parse(time.RFC3339Nano, s) }

func (s *Service) userByID(ctx context.Context, id int64) (userRecord, error) {
	row := s.db.QueryRowContext(ctx, `SELECT `+userColumns+` FROM users WHERE id = ?`, id)
	r, err := scanUser(row)
	if errors.Is(err, sql.ErrNoRows) {
		return userRecord{}, ErrUserNotFound
	}
	if err != nil {
		return userRecord{}, fmt.Errorf("auth: read user: %w", err)
	}
	return r, nil
}

func (s *Service) userByUsername(ctx context.Context, username string) (userRecord, error) {
	row := s.db.QueryRowContext(ctx, `SELECT `+userColumns+` FROM users WHERE username = ?`, normalizeUsername(username))
	r, err := scanUser(row)
	if errors.Is(err, sql.ErrNoRows) {
		return userRecord{}, ErrUserNotFound
	}
	if err != nil {
		return userRecord{}, fmt.Errorf("auth: read user: %w", err)
	}
	return r, nil
}

var usernamePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{2,63}$`)

func normalizeUsername(s string) string { return strings.ToLower(strings.TrimSpace(s)) }

func validateUsername(username string) (string, error) {
	u := normalizeUsername(username)
	if !usernamePattern.MatchString(u) {
		return "", ErrInvalidUsername
	}
	return u, nil
}

func validateRole(role string) error {
	if role != RoleAdmin && role != RoleViewer {
		return ErrInvalidRole
	}
	return nil
}

func validateLanguage(lang string) (string, error) {
	switch lang {
	case "", "en":
		return "en", nil
	case "id":
		return "id", nil
	default:
		return "", ErrInvalidLanguage
	}
}

func validateTimezone(tz string) (string, error) {
	tz = strings.TrimSpace(tz)
	// An empty account time zone follows the instance time zone.
	if tz == "" {
		return "", nil
	}
	// "Local" is a Go alias, not an IANA time zone name.
	if tz == "Local" {
		return "", ErrInvalidTimezone
	}
	if _, err := time.LoadLocation(tz); err != nil {
		return "", ErrInvalidTimezone
	}
	return tz, nil
}

func randomToken() (string, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", fmt.Errorf("auth: generate token: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(raw), nil
}

func hashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

func tokensEqualHash(token, storedHash string) bool {
	if storedHash == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(hashToken(token)), []byte(storedHash)) == 1
}

func (s *Service) setting(ctx context.Context, key string) (string, bool, error) {
	return s.db.GetSetting(ctx, key)
}

func (s *Service) clearSettings(ctx context.Context, keys ...string) error {
	for _, k := range keys {
		if _, err := s.db.ExecContext(ctx, `DELETE FROM settings WHERE key = ?`, k); err != nil {
			return fmt.Errorf("auth: clear setting %s: %w", k, err)
		}
	}
	return nil
}

// AdminExists reports whether any admin account exists.
func (s *Service) AdminExists(ctx context.Context) (bool, error) {
	var n int
	if err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM users WHERE role = 'admin'`).Scan(&n); err != nil {
		return false, fmt.Errorf("auth: count admins: %w", err)
	}
	return n > 0, nil
}

// EnsureSetupToken creates and logs a one-time setup token when no admin
// exists. When an admin already exists it does nothing and returns "".
func (s *Service) EnsureSetupToken(ctx context.Context, log *slog.Logger, baseURL string, now time.Time) (string, error) {
	now = s.nowOr(now)
	exists, err := s.AdminExists(ctx)
	if err != nil || exists {
		return "", err
	}
	if log == nil {
		log = slog.Default()
	}
	token, err := randomToken()
	if err != nil {
		return "", err
	}
	expires := now.Add(s.opt.SetupTTL)
	if err := s.db.SetSetting(ctx, settingSetupTokenHash, hashToken(token)); err != nil {
		return "", fmt.Errorf("auth: store setup token: %w", err)
	}
	if err := s.db.SetSetting(ctx, settingSetupTokenExpires, formatTime(expires)); err != nil {
		return "", fmt.Errorf("auth: store setup token expiry: %w", err)
	}
	link := "/setup?token=" + url.QueryEscape(token)
	if strings.TrimSpace(baseURL) != "" {
		link = strings.TrimRight(baseURL, "/") + link
	}
	log.Info("first-run setup token", "token", token, "url", link, "expires_at", formatTime(expires))
	return token, nil
}

// CheckSetupToken validates the setup token and the first-run state.
func (s *Service) CheckSetupToken(ctx context.Context, token string, now time.Time) error {
	now = s.nowOr(now)
	exists, err := s.AdminExists(ctx)
	if err != nil {
		return err
	}
	if exists {
		return ErrSetupAlreadyDone
	}
	stored, ok, err := s.setting(ctx, settingSetupTokenHash)
	if err != nil {
		return err
	}
	if !ok || !tokensEqualHash(token, stored) {
		return ErrSetupTokenInvalid
	}
	expRaw, ok, err := s.setting(ctx, settingSetupTokenExpires)
	if err != nil {
		return err
	}
	if !ok {
		return ErrSetupTokenInvalid
	}
	expires, err := parseTime(expRaw)
	if err != nil {
		return ErrSetupTokenInvalid
	}
	if now.After(expires) {
		return ErrSetupTokenExpired
	}
	return nil
}

// SetupInput is the first-admin form. Role is always admin regardless of input.
type SetupInput struct {
	Username    string
	DisplayName string
	Password    string
	Language    string
	Timezone    string
}

// CompleteSetup consumes the setup token and creates the first admin.
func (s *Service) CompleteSetup(ctx context.Context, token string, in SetupInput, now time.Time, ip string) (User, error) {
	now = s.nowOr(now)
	if err := s.CheckSetupToken(ctx, token, now); err != nil {
		return User{}, err
	}
	username, err := validateUsername(in.Username)
	if err != nil {
		return User{}, err
	}
	if err := ValidatePassword(in.Password); err != nil {
		return User{}, err
	}
	lang, err := validateLanguage(in.Language)
	if err != nil {
		return User{}, err
	}
	tz, err := validateTimezone(in.Timezone)
	if err != nil {
		return User{}, err
	}
	hash, err := HashPassword(in.Password)
	if err != nil {
		return User{}, err
	}
	display := strings.TrimSpace(in.DisplayName)
	if display == "" {
		display = username
	}
	ts := formatTime(now)
	res, err := s.db.ExecContext(ctx, `
		INSERT INTO users (username, display_name, password_hash, role, language, timezone, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		username, display, hash, RoleAdmin, lang, tz, ts, ts)
	if err != nil {
		if isUniqueErr(err) {
			return User{}, ErrUsernameTaken
		}
		return User{}, fmt.Errorf("auth: create admin: %w", err)
	}
	id, _ := res.LastInsertId()
	if err := s.clearSettings(ctx, settingSetupTokenHash, settingSetupTokenExpires); err != nil {
		return User{}, err
	}
	if tz != "" {
		if err := s.db.SetSetting(ctx, settingInstanceTimezone, tz); err != nil {
			return User{}, fmt.Errorf("auth: store instance timezone: %w", err)
		}
	}
	rec, err := s.userByID(ctx, id)
	if err != nil {
		return User{}, err
	}
	if err := Audit(ctx, s.db, AuditEntry{At: now, Event: EventSetupCompleted, UserID: id, Username: username, IP: ip}); err != nil {
		return User{}, err
	}
	return rec.User, nil
}

// NewUserInput describes a user an admin creates.
type NewUserInput struct {
	Username    string
	DisplayName string
	Password    string
	Role        string
	Language    string
	Timezone    string
}

func (s *Service) requireAdmin(actor User) error {
	if actor.Role != RoleAdmin {
		return ErrForbidden
	}
	return nil
}

func isUniqueErr(err error) bool {
	return err != nil && strings.Contains(strings.ToLower(err.Error()), "unique constraint")
}

// CreateUser adds an account on behalf of an admin.
func (s *Service) CreateUser(ctx context.Context, actor User, in NewUserInput, now time.Time, ip string) (User, error) {
	if err := s.requireAdmin(actor); err != nil {
		return User{}, err
	}
	now = s.nowOr(now)
	username, err := validateUsername(in.Username)
	if err != nil {
		return User{}, err
	}
	if err := validateRole(in.Role); err != nil {
		return User{}, err
	}
	if err := ValidatePassword(in.Password); err != nil {
		return User{}, err
	}
	lang, err := validateLanguage(in.Language)
	if err != nil {
		return User{}, err
	}
	tz, err := validateTimezone(in.Timezone)
	if err != nil {
		return User{}, err
	}
	hash, err := HashPassword(in.Password)
	if err != nil {
		return User{}, err
	}
	display := strings.TrimSpace(in.DisplayName)
	if display == "" {
		display = username
	}
	ts := formatTime(now)
	res, err := s.db.ExecContext(ctx, `
		INSERT INTO users (username, display_name, password_hash, role, language, timezone, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		username, display, hash, in.Role, lang, tz, ts, ts)
	if err != nil {
		if isUniqueErr(err) {
			return User{}, ErrUsernameTaken
		}
		return User{}, fmt.Errorf("auth: create user: %w", err)
	}
	id, _ := res.LastInsertId()
	if err := Audit(ctx, s.db, AuditEntry{At: now, Event: EventUserCreated, UserID: actor.ID, Username: actor.Username, IP: ip, Detail: fmt.Sprintf("created %s (%s)", username, in.Role)}); err != nil {
		return User{}, err
	}
	rec, err := s.userByID(ctx, id)
	if err != nil {
		return User{}, err
	}
	return rec.User, nil
}

// ListUsers returns every account ordered by username.
func (s *Service) ListUsers(ctx context.Context) ([]User, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+userColumns+` FROM users ORDER BY username`)
	if err != nil {
		return nil, fmt.Errorf("auth: list users: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []User
	for rows.Next() {
		rec, err := scanUser(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, rec.User)
	}
	return out, rows.Err()
}

// GetUser returns one account by ID.
func (s *Service) GetUser(ctx context.Context, id int64) (User, error) {
	rec, err := s.userByID(ctx, id)
	if err != nil {
		return User{}, err
	}
	return rec.User, nil
}

func (s *Service) activeAdminCount(ctx context.Context, excludeID int64) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx,
		`SELECT count(*) FROM users WHERE role = 'admin' AND disabled_at IS NULL AND id <> ?`, excludeID).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("auth: count active admins: %w", err)
	}
	return n, nil
}

// UpdateRole changes a user's role and revokes their sessions so the new
// rights take effect only after a fresh login.
func (s *Service) UpdateRole(ctx context.Context, actor User, userID int64, role string, now time.Time, ip string) error {
	if err := s.requireAdmin(actor); err != nil {
		return err
	}
	if err := validateRole(role); err != nil {
		return err
	}
	now = s.nowOr(now)
	target, err := s.userByID(ctx, userID)
	if err != nil {
		return err
	}
	if target.Role == RoleAdmin && role != RoleAdmin {
		n, err := s.activeAdminCount(ctx, target.ID)
		if err != nil {
			return err
		}
		if n == 0 {
			return ErrLastAdmin
		}
	}
	if _, err := s.db.ExecContext(ctx,
		`UPDATE users SET role = ?, updated_at = ? WHERE id = ?`, role, formatTime(now), userID); err != nil {
		return fmt.Errorf("auth: update role: %w", err)
	}
	if err := s.revokeUserSessions(ctx, userID, target.Username, now, ip, "role_changed"); err != nil {
		return err
	}
	return Audit(ctx, s.db, AuditEntry{At: now, Event: EventUserRoleChanged, UserID: actor.ID, Username: actor.Username, IP: ip,
		Detail: fmt.Sprintf("%s: %s -> %s", target.Username, target.Role, role)})
}

// SetUserDisabled enables or disables an account. Disabling revokes sessions.
func (s *Service) SetUserDisabled(ctx context.Context, actor User, userID int64, disabled bool, now time.Time, ip string) error {
	if err := s.requireAdmin(actor); err != nil {
		return err
	}
	now = s.nowOr(now)
	target, err := s.userByID(ctx, userID)
	if err != nil {
		return err
	}
	if disabled && target.Role == RoleAdmin && !target.Disabled {
		n, err := s.activeAdminCount(ctx, target.ID)
		if err != nil {
			return err
		}
		if n == 0 {
			return ErrLastAdmin
		}
	}
	var disabledAt any
	event := EventUserEnabled
	if disabled {
		disabledAt = formatTime(now)
		event = EventUserDisabled
	}
	if _, err := s.db.ExecContext(ctx,
		`UPDATE users SET disabled_at = ?, updated_at = ? WHERE id = ?`, disabledAt, formatTime(now), userID); err != nil {
		return fmt.Errorf("auth: update user status: %w", err)
	}
	if disabled {
		if err := s.revokeUserSessions(ctx, userID, target.Username, now, ip, "user_disabled"); err != nil {
			return err
		}
	}
	return Audit(ctx, s.db, AuditEntry{At: now, Event: event, UserID: actor.ID, Username: actor.Username, IP: ip,
		Detail: target.Username})
}

// DeleteUser removes an account while protecting the last active admin.
func (s *Service) DeleteUser(ctx context.Context, actor User, userID int64, now time.Time, ip string) error {
	if err := s.requireAdmin(actor); err != nil {
		return err
	}
	now = s.nowOr(now)
	target, err := s.userByID(ctx, userID)
	if err != nil {
		return err
	}
	if target.Role == RoleAdmin && !target.Disabled {
		n, err := s.activeAdminCount(ctx, target.ID)
		if err != nil {
			return err
		}
		if n == 0 {
			return ErrLastAdmin
		}
	}
	if _, err := s.db.ExecContext(ctx, `DELETE FROM users WHERE id = ?`, userID); err != nil {
		return fmt.Errorf("auth: delete user: %w", err)
	}
	return Audit(ctx, s.db, AuditEntry{At: now, Event: EventUserDeleted, UserID: actor.ID, Username: actor.Username, IP: ip,
		Detail: target.Username})
}

// ResetPasswordByAdmin sets a temporary password the user must change at the
// next login, and revokes their sessions.
func (s *Service) ResetPasswordByAdmin(ctx context.Context, actor User, userID int64, newPassword string, now time.Time, ip string) error {
	if err := s.requireAdmin(actor); err != nil {
		return err
	}
	now = s.nowOr(now)
	if err := ValidatePassword(newPassword); err != nil {
		return err
	}
	target, err := s.userByID(ctx, userID)
	if err != nil {
		return err
	}
	hash, err := HashPassword(newPassword)
	if err != nil {
		return err
	}
	if _, err := s.db.ExecContext(ctx,
		`UPDATE users SET password_hash = ?, must_change_password = 1, updated_at = ? WHERE id = ?`,
		hash, formatTime(now), userID); err != nil {
		return fmt.Errorf("auth: reset password: %w", err)
	}
	if err := s.revokeUserSessions(ctx, userID, target.Username, now, ip, "password_reset"); err != nil {
		return err
	}
	return Audit(ctx, s.db, AuditEntry{At: now, Event: EventUserPasswordReset, UserID: actor.ID, Username: actor.Username, IP: ip,
		Detail: target.Username})
}

// ChangePassword verifies the current password and sets a new one.
func (s *Service) ChangePassword(ctx context.Context, user User, currentPassword, newPassword string, now time.Time, ip string) error {
	now = s.nowOr(now)
	rec, err := s.userByID(ctx, user.ID)
	if err != nil {
		return err
	}
	ok, err := VerifyPassword(rec.passwordHash, currentPassword)
	if err != nil || !ok {
		return ErrWrongPassword
	}
	if err := ValidatePassword(newPassword); err != nil {
		return err
	}
	hash, err := HashPassword(newPassword)
	if err != nil {
		return err
	}
	if _, err := s.db.ExecContext(ctx,
		`UPDATE users SET password_hash = ?, must_change_password = 0, updated_at = ? WHERE id = ?`,
		hash, formatTime(now), user.ID); err != nil {
		return fmt.Errorf("auth: change password: %w", err)
	}
	if err := s.revokeUserSessions(ctx, user.ID, user.Username, now, ip, "password_changed"); err != nil {
		return err
	}
	return Audit(ctx, s.db, AuditEntry{At: now, Event: EventPasswordChanged, UserID: user.ID, Username: user.Username, IP: ip})
}

// UpdatePreferences changes a user's language and time zone.
func (s *Service) UpdatePreferences(ctx context.Context, user User, language, timezone string, now time.Time, ip string) (User, error) {
	now = s.nowOr(now)
	lang, err := validateLanguage(language)
	if err != nil {
		return User{}, err
	}
	tz, err := validateTimezone(timezone)
	if err != nil {
		return User{}, err
	}
	if _, err := s.db.ExecContext(ctx,
		`UPDATE users SET language = ?, timezone = ?, updated_at = ? WHERE id = ?`,
		lang, tz, formatTime(now), user.ID); err != nil {
		return User{}, fmt.Errorf("auth: update preferences: %w", err)
	}
	if err := Audit(ctx, s.db, AuditEntry{At: now, Event: EventPreferencesChanged, UserID: user.ID, Username: user.Username, IP: ip, Detail: lang + " " + tz}); err != nil {
		return User{}, err
	}
	return s.GetUser(ctx, user.ID)
}

// Require2FA reports whether every account must use TOTP.
func (s *Service) Require2FA(ctx context.Context) (bool, error) {
	raw, ok, err := s.setting(ctx, settingRequire2FA)
	if err != nil {
		return false, err
	}
	return ok && raw == "true", nil
}

// SetRequire2FA toggles the instance-wide 2FA requirement.
func (s *Service) SetRequire2FA(ctx context.Context, actor User, required bool, now time.Time, ip string) error {
	if err := s.requireAdmin(actor); err != nil {
		return err
	}
	now = s.nowOr(now)
	val := "false"
	if required {
		val = "true"
	}
	if err := s.db.SetSetting(ctx, settingRequire2FA, val); err != nil {
		return fmt.Errorf("auth: write 2FA requirement: %w", err)
	}
	return Audit(ctx, s.db, AuditEntry{At: now, Event: Event2FARequired, UserID: actor.ID, Username: actor.Username, IP: ip, Detail: val})
}

// IssueResetToken creates a one-time CLI reset token for an admin account.
func (s *Service) IssueResetToken(ctx context.Context, username string, now time.Time) (string, User, error) {
	now = s.nowOr(now)
	var rec userRecord
	var err error
	if strings.TrimSpace(username) != "" {
		rec, err = s.userByUsername(ctx, username)
		if err != nil {
			return "", User{}, err
		}
		if rec.Role != RoleAdmin {
			return "", User{}, ErrUserNotFound
		}
	} else {
		rows, err := s.db.QueryContext(ctx, `SELECT `+userColumns+` FROM users WHERE role = 'admin' ORDER BY id`)
		if err != nil {
			return "", User{}, fmt.Errorf("auth: list admins: %w", err)
		}
		var admins []userRecord
		for rows.Next() {
			r, err := scanUser(rows)
			if err != nil {
				_ = rows.Close()
				return "", User{}, err
			}
			admins = append(admins, r)
		}
		if err := rows.Close(); err != nil {
			return "", User{}, err
		}
		switch len(admins) {
		case 0:
			return "", User{}, ErrNoAdmin
		case 1:
			rec = admins[0]
		default:
			return "", User{}, ErrAdminUsernameRequired
		}
	}
	token, err := randomToken()
	if err != nil {
		return "", User{}, err
	}
	expires := now.Add(s.opt.ResetTTL)
	if err := s.db.SetSetting(ctx, settingResetTokenHash, hashToken(token)); err != nil {
		return "", User{}, err
	}
	if err := s.db.SetSetting(ctx, settingResetTokenUserID, fmt.Sprintf("%d", rec.ID)); err != nil {
		return "", User{}, err
	}
	if err := s.db.SetSetting(ctx, settingResetTokenExpires, formatTime(expires)); err != nil {
		return "", User{}, err
	}
	if err := Audit(ctx, s.db, AuditEntry{At: now, Event: EventResetTokenIssued, UserID: rec.ID, Username: rec.Username, IP: "cli", Detail: "one-time admin reset token issued"}); err != nil {
		return "", User{}, err
	}
	return token, rec.User, nil
}

// ConsumeResetToken validates and spends a CLI reset token, sets the new
// password, and revokes existing sessions of that admin.
func (s *Service) ConsumeResetToken(ctx context.Context, token, newPassword string, now time.Time, ip string) (User, error) {
	now = s.nowOr(now)
	stored, ok, err := s.setting(ctx, settingResetTokenHash)
	if err != nil {
		return User{}, err
	}
	if !ok || !tokensEqualHash(token, stored) {
		return User{}, ErrResetTokenInvalid
	}
	expRaw, ok, err := s.setting(ctx, settingResetTokenExpires)
	if err != nil {
		return User{}, err
	}
	expires, err := parseTime(expRaw)
	if !ok || err != nil {
		return User{}, ErrResetTokenInvalid
	}
	if now.After(expires) {
		return User{}, ErrResetTokenExpired
	}
	idRaw, ok, err := s.setting(ctx, settingResetTokenUserID)
	if err != nil || !ok {
		return User{}, ErrResetTokenInvalid
	}
	var userID int64
	if _, err := fmt.Sscanf(idRaw, "%d", &userID); err != nil || userID <= 0 {
		return User{}, ErrResetTokenInvalid
	}
	if err := ValidatePassword(newPassword); err != nil {
		return User{}, err
	}
	target, err := s.userByID(ctx, userID)
	if err != nil {
		return User{}, err
	}
	hash, err := HashPassword(newPassword)
	if err != nil {
		return User{}, err
	}
	if _, err := s.db.ExecContext(ctx,
		`UPDATE users SET password_hash = ?, must_change_password = 0, updated_at = ? WHERE id = ?`,
		hash, formatTime(now), userID); err != nil {
		return User{}, fmt.Errorf("auth: reset password: %w", err)
	}
	if err := s.clearSettings(ctx, settingResetTokenHash, settingResetTokenUserID, settingResetTokenExpires); err != nil {
		return User{}, err
	}
	if err := s.revokeUserSessions(ctx, userID, target.Username, now, ip, "reset_token"); err != nil {
		return User{}, err
	}
	if err := Audit(ctx, s.db, AuditEntry{At: now, Event: EventResetCompleted, UserID: target.ID, Username: target.Username, IP: ip, Detail: "password reset by one-time token"}); err != nil {
		return User{}, err
	}
	updated, err := s.userByID(ctx, userID)
	if err != nil {
		return User{}, err
	}
	return updated.User, nil
}
