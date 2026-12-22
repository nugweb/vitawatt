package auth

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/nugweb/vitawatt/internal/order"
)

// Session is one server-side login session. Only the token hash is stored.
type Session struct {
	ID         int64
	UserID     int64
	CreatedAt  time.Time
	LastSeenAt time.Time
	IdleUntil  time.Time
	ExpiresAt  time.Time
	IP         string
	UserAgent  string
	Limited    bool // true when the user still has to enroll in required 2FA
	Remember   bool // created with "stay signed in": longer idle and absolute lifetime
}

// LoginInput carries the credentials of one login attempt.
type LoginInput struct {
	Username      string
	Password      string
	Code          string // TOTP code or one-time recovery code
	IP            string
	UserAgent     string
	ExistingToken string // an old session cookie to rotate away on success
	Remember      bool   // keep the session for the long "stay signed in" lifetime
	Now           time.Time
}

// LoginResult is a successful login: the new session token is only returned
// in the result, never stored in plain text.
type LoginResult struct {
	User       User
	Token      string
	Session    Session
	Pending2FA bool
}

func (s *Service) loginFailed(ctx context.Context, now time.Time, account, ip, detail string) (LoginResult, error) {
	if err := RecordLoginAttempt(ctx, s.db, account, ip, false, now); err != nil {
		return LoginResult{}, err
	}
	if err := Audit(ctx, s.db, AuditEntry{At: now, Event: EventLoginFailed, Username: account, IP: ip, Detail: detail}); err != nil {
		return LoginResult{}, err
	}
	return LoginResult{}, ErrInvalidCredentials
}

// Login authenticates a user, applies throttling, verifies 2FA when needed,
// and creates a fresh session (rotating away any existing token).
func (s *Service) Login(ctx context.Context, in LoginInput) (LoginResult, error) {
	now := s.nowOr(in.Now)
	account := normalizeUsername(in.Username)
	ip := in.IP

	delay, err := s.loginDelay(ctx, account, ip, now)
	if err != nil {
		return LoginResult{}, err
	}
	if delay > 0 {
		_ = s.opt.Sleep(ctx, delay)
	}

	rec, err := s.userByUsername(ctx, account)
	if errors.Is(err, ErrUserNotFound) {
		// Spend the same verification cost for unknown accounts.
		if s.dummyHash != "" {
			_, _ = VerifyPassword(s.dummyHash, in.Password)
		}
		return s.loginFailed(ctx, now, account, ip, "invalid credentials")
	}
	if err != nil {
		return LoginResult{}, err
	}
	ok, verr := VerifyPassword(rec.passwordHash, in.Password)
	if verr != nil || !ok || rec.Disabled {
		return s.loginFailed(ctx, now, account, ip, "invalid credentials")
	}

	pending2FA := false
	if rec.TOTPEnabled {
		code := strings.TrimSpace(in.Code)
		if code == "" {
			return s.loginFailed(ctx, now, account, ip, "missing 2FA code")
		}
		if VerifyTOTP(rec.totpSecret, code, now) {
			// ok
		} else {
			used, err := s.consumeRecoveryCode(ctx, rec.ID, code, now)
			if err != nil {
				return LoginResult{}, err
			}
			if !used {
				return s.loginFailed(ctx, now, account, ip, "invalid 2FA code")
			}
			if err := Audit(ctx, s.db, AuditEntry{At: now, Event: Event2FARecoveryUsed, UserID: rec.ID, Username: rec.Username, IP: ip}); err != nil {
				return LoginResult{}, err
			}
		}
	} else {
		required, err := s.Require2FA(ctx)
		if err != nil {
			return LoginResult{}, err
		}
		pending2FA = required
	}

	if in.ExistingToken != "" {
		if err := s.rotateExistingSession(ctx, in.ExistingToken, rec, now, ip); err != nil {
			return LoginResult{}, err
		}
	}

	token, sess, err := s.createSession(ctx, rec.User, ip, in.UserAgent, pending2FA, in.Remember, now)
	if err != nil {
		return LoginResult{}, err
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE users SET last_login_at = ?, updated_at = ? WHERE id = ?`,
		formatTime(now), formatTime(now), rec.ID); err != nil {
		return LoginResult{}, fmt.Errorf("auth: update last login: %w", err)
	}
	if err := RecordLoginAttempt(ctx, s.db, account, ip, true, now); err != nil {
		return LoginResult{}, err
	}
	if err := Audit(ctx, s.db, AuditEntry{At: now, Event: EventLoginSuccess, UserID: rec.ID, Username: rec.Username, IP: ip}); err != nil {
		return LoginResult{}, err
	}
	return LoginResult{User: rec.User, Token: token, Session: sess, Pending2FA: pending2FA}, nil
}

func (s *Service) rotateExistingSession(ctx context.Context, token string, user userRecord, now time.Time, ip string) error {
	res, err := s.db.ExecContext(ctx,
		`UPDATE sessions SET revoked_at = ? WHERE token_hash = ? AND revoked_at IS NULL`,
		formatTime(now), hashToken(token))
	if err != nil {
		return fmt.Errorf("auth: rotate existing session: %w", err)
	}
	if n, _ := res.RowsAffected(); n > 0 {
		return Audit(ctx, s.db, AuditEntry{At: now, Event: EventSessionRotated, UserID: user.ID, Username: user.Username, IP: ip, Detail: "login"})
	}
	return nil
}

// NewSession creates a full (unlimited) session for an already authenticated
// user, for example right after setup or a password change.
func (s *Service) NewSession(ctx context.Context, user User, ip, userAgent string, now time.Time) (string, Session, error) {
	now = s.nowOr(now)
	return s.createSession(ctx, user, ip, userAgent, false, false, now)
}

// NewRememberedSession is NewSession for a user who chose to stay signed in,
// for example when a password change replaces a remembered session.
func (s *Service) NewRememberedSession(ctx context.Context, user User, ip, userAgent string, now time.Time) (string, Session, error) {
	now = s.nowOr(now)
	return s.createSession(ctx, user, ip, userAgent, false, true, now)
}

func (s *Service) createSession(ctx context.Context, user User, ip, userAgent string, limited, remember bool, now time.Time) (string, Session, error) {
	token, err := randomToken()
	if err != nil {
		return "", Session{}, err
	}
	idleUntil := now.Add(s.idleTimeout(remember))
	expiresAt := now.Add(s.opt.AbsoluteTimeout)
	if remember {
		expiresAt = now.Add(s.opt.RememberAbsoluteTimeout)
	}
	if idleUntil.After(expiresAt) {
		idleUntil = expiresAt
	}
	limitedInt, rememberInt := 0, 0
	if limited {
		limitedInt = 1
	}
	if remember {
		rememberInt = 1
	}
	res, err := s.db.ExecContext(ctx, `
		INSERT INTO sessions (token_hash, user_id, created_at, last_seen_at, idle_until, expires_at, ip, user_agent, limited, remember)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		hashToken(token), user.ID, formatTime(now), formatTime(now), formatTime(idleUntil), formatTime(expiresAt),
		ip, truncate(userAgent, 300), limitedInt, rememberInt)
	if err != nil {
		return "", Session{}, fmt.Errorf("auth: create session: %w", err)
	}
	id, _ := res.LastInsertId()
	sess := Session{
		ID: id, UserID: user.ID, CreatedAt: now, LastSeenAt: now,
		IdleUntil: idleUntil, ExpiresAt: expiresAt, IP: ip,
		UserAgent: truncate(userAgent, 300), Limited: limited, Remember: remember,
	}
	if err := Audit(ctx, s.db, AuditEntry{At: now, Event: EventSessionCreated, UserID: user.ID, Username: user.Username, IP: ip,
		Detail: fmt.Sprintf("session %d", id)}); err != nil {
		return "", Session{}, err
	}
	return token, sess, nil
}

func (s *Service) idleTimeout(remember bool) time.Duration {
	if remember {
		return s.opt.RememberIdleTimeout
	}
	return s.opt.IdleTimeout
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}

func scanSession(sc rowScanner) (Session, error) {
	var (
		sess      Session
		created   string
		lastSeen  string
		idle      string
		expires   string
		limited   int
		remember  int
		revokedAt sql.NullString
	)
	if err := sc.Scan(&sess.ID, &sess.UserID, &created, &lastSeen, &idle, &expires,
		&sess.IP, &sess.UserAgent, &limited, &remember, &revokedAt); err != nil {
		return Session{}, err
	}
	if revokedAt.Valid && revokedAt.String != "" {
		return Session{}, ErrInvalidSession
	}
	var err error
	if sess.CreatedAt, err = parseTime(created); err != nil {
		return Session{}, ErrInvalidSession
	}
	if sess.LastSeenAt, err = parseTime(lastSeen); err != nil {
		return Session{}, ErrInvalidSession
	}
	if sess.IdleUntil, err = parseTime(idle); err != nil {
		return Session{}, ErrInvalidSession
	}
	if sess.ExpiresAt, err = parseTime(expires); err != nil {
		return Session{}, ErrInvalidSession
	}
	sess.Limited = limited != 0
	sess.Remember = remember != 0
	return sess, nil
}

// ValidateSession resolves a cookie token, refreshes its idle deadline, and
// returns the logged-in user.
func (s *Service) ValidateSession(ctx context.Context, token string, now time.Time) (User, Session, error) {
	now = s.nowOr(now)
	if strings.TrimSpace(token) == "" {
		return User{}, Session{}, ErrInvalidSession
	}
	row := s.db.QueryRowContext(ctx, `
		SELECT id, user_id, created_at, last_seen_at, idle_until, expires_at, ip, user_agent, limited, remember, revoked_at
		FROM sessions WHERE token_hash = ?`, hashToken(token))
	sess, err := scanSession(row)
	if errors.Is(err, sql.ErrNoRows) || errors.Is(err, ErrInvalidSession) {
		return User{}, Session{}, ErrInvalidSession
	}
	if err != nil {
		return User{}, Session{}, fmt.Errorf("auth: read session: %w", err)
	}
	if now.After(sess.ExpiresAt) || now.After(sess.IdleUntil) {
		return User{}, Session{}, ErrInvalidSession
	}
	rec, err := s.userByID(ctx, sess.UserID)
	if errors.Is(err, ErrUserNotFound) || (err == nil && rec.Disabled) {
		return User{}, Session{}, ErrInvalidSession
	}
	if err != nil {
		return User{}, Session{}, err
	}
	idleUntil := now.Add(s.idleTimeout(sess.Remember))
	if idleUntil.After(sess.ExpiresAt) {
		idleUntil = sess.ExpiresAt
	}
	if _, err := s.db.ExecContext(ctx,
		`UPDATE sessions SET last_seen_at = ?, idle_until = ? WHERE id = ?`,
		formatTime(now), formatTime(idleUntil), sess.ID); err != nil {
		return User{}, Session{}, fmt.Errorf("auth: touch session: %w", err)
	}
	sess.LastSeenAt = now
	sess.IdleUntil = idleUntil
	return rec.User, sess, nil
}

// RevokeSessionByToken logs a session out by its cookie token.
func (s *Service) RevokeSessionByToken(ctx context.Context, token string, now time.Time, ip string) error {
	now = s.nowOr(now)
	if strings.TrimSpace(token) == "" {
		return nil
	}
	var sess Session
	row := s.db.QueryRowContext(ctx, `
		SELECT id, user_id, created_at, last_seen_at, idle_until, expires_at, ip, user_agent, limited, remember, revoked_at
		FROM sessions WHERE token_hash = ?`, hashToken(token))
	sess, err := scanSession(row)
	if errors.Is(err, sql.ErrNoRows) || errors.Is(err, ErrInvalidSession) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("auth: read session for logout: %w", err)
	}
	if _, err := s.db.ExecContext(ctx,
		`UPDATE sessions SET revoked_at = ? WHERE id = ? AND revoked_at IS NULL`, formatTime(now), sess.ID); err != nil {
		return fmt.Errorf("auth: revoke session: %w", err)
	}
	username := ""
	if rec, err := s.userByID(ctx, sess.UserID); err == nil {
		username = rec.Username
	}
	return Audit(ctx, s.db, AuditEntry{At: now, Event: EventLogout, UserID: sess.UserID, Username: username, IP: ip,
		Detail: fmt.Sprintf("session %d", sess.ID)})
}

// RevokeSessionByID lets a user revoke one of their own sessions.
func (s *Service) RevokeSessionByID(ctx context.Context, actor User, sessionID int64, now time.Time, ip string) error {
	now = s.nowOr(now)
	res, err := s.db.ExecContext(ctx,
		`UPDATE sessions SET revoked_at = ? WHERE id = ? AND user_id = ? AND revoked_at IS NULL`,
		formatTime(now), sessionID, actor.ID)
	if err != nil {
		return fmt.Errorf("auth: revoke session: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrSessionNotFound
	}
	return Audit(ctx, s.db, AuditEntry{At: now, Event: EventSessionRevoked, UserID: actor.ID, Username: actor.Username, IP: ip,
		Detail: fmt.Sprintf("session %d", sessionID)})
}

// ListSessions returns the user's currently active sessions.
func (s *Service) ListSessions(ctx context.Context, userID int64, now time.Time) ([]Session, error) {
	now = s.nowOr(now)
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, user_id, created_at, last_seen_at, idle_until, expires_at, ip, user_agent, limited, remember, revoked_at
		FROM sessions WHERE user_id = ? AND revoked_at IS NULL ORDER BY created_at DESC, id DESC`, userID)
	if err != nil {
		return nil, fmt.Errorf("auth: list sessions: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []Session
	for rows.Next() {
		sess, err := scanSession(rows)
		if err != nil {
			continue
		}
		if now.After(sess.ExpiresAt) || now.After(sess.IdleUntil) {
			continue
		}
		out = append(out, sess)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return order.NewestFirst(out, func(s Session) time.Time { return s.CreatedAt }), nil
}

func (s *Service) revokeUserSessions(ctx context.Context, userID int64, username string, now time.Time, ip, reason string) error {
	res, err := s.db.ExecContext(ctx,
		`UPDATE sessions SET revoked_at = ? WHERE user_id = ? AND revoked_at IS NULL`,
		formatTime(now), userID)
	if err != nil {
		return fmt.Errorf("auth: revoke user sessions: %w", err)
	}
	if n, _ := res.RowsAffected(); n > 0 {
		return Audit(ctx, s.db, AuditEntry{At: now, Event: EventSessionRevoked, UserID: userID, Username: username, IP: ip,
			Detail: fmt.Sprintf("%d session(s) revoked: %s", n, reason)})
	}
	return nil
}

// CookieName returns the session cookie name for the request scheme. The
// __Host- prefix is only valid on HTTPS cookies.
func CookieName(https bool) string {
	if https {
		return sessionCookieHTTPS
	}
	return sessionCookieHTTP
}

// RequestHTTPS reports whether the effective request scheme is HTTPS. The
// proxy middleware sets r.TLS from a trusted X-Forwarded-Proto only when the
// immediate peer is a configured trusted proxy.
func RequestHTTPS(r *http.Request) bool { return r != nil && r.TLS != nil }

// NewSessionCookie builds the session cookie with the right name and flags.
func NewSessionCookie(token string, https bool, expires, now time.Time) *http.Cookie {
	maxAge := int(expires.Sub(now).Seconds())
	if maxAge <= 0 {
		maxAge = 1
	}
	return &http.Cookie{ //nolint:gosec // Secure follows the HTTPS flag; HttpOnly and SameSite are always set
		Name:     CookieName(https),
		Value:    token,
		Path:     "/",
		Expires:  expires.UTC(),
		MaxAge:   maxAge,
		HttpOnly: true,
		Secure:   https,
		SameSite: http.SameSiteLaxMode,
	}
}

// SessionCookie builds the cookie for sess. A remembered session gets a
// persistent cookie that lasts as long as the session; any other session gets a
// browser-session cookie that goes away when the browser closes.
func SessionCookie(token string, https bool, sess Session, now time.Time) *http.Cookie {
	c := NewSessionCookie(token, https, sess.ExpiresAt, now)
	if !sess.Remember {
		c.Expires = time.Time{}
		c.MaxAge = 0
	}
	return c
}

// ClearSessionCookie expires the session cookie.
func ClearSessionCookie(https bool) *http.Cookie {
	return &http.Cookie{ //nolint:gosec // Secure follows the HTTPS flag; HttpOnly and SameSite are always set
		Name:     CookieName(https),
		Value:    "",
		Path:     "/",
		Expires:  time.Unix(0, 0).UTC(),
		MaxAge:   -1,
		HttpOnly: true,
		Secure:   https,
		SameSite: http.SameSiteLaxMode,
	}
}
