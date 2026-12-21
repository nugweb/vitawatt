package auth

import (
	"context"
	"fmt"
	"time"

	"github.com/nugweb/vitawatt/internal/order"
	"github.com/nugweb/vitawatt/internal/store"
)

// Audit entries record security-relevant events with the effective client IP
// after trusted-proxy resolution.
const (
	EventSetupCompleted     = "auth.setup_completed"
	EventLoginSuccess       = "auth.login_success"
	EventLoginFailed        = "auth.login_failed"
	EventLogout             = "auth.logout"
	EventSessionCreated     = "auth.session_created"
	EventSessionRevoked     = "auth.session_revoked"
	EventSessionRotated     = "auth.session_rotated"
	EventUserCreated        = "user.created"
	EventUserDeleted        = "user.deleted"
	EventUserDisabled       = "user.disabled"
	EventUserEnabled        = "user.enabled"
	EventUserRoleChanged    = "user.role_changed"
	EventUserPasswordReset  = "user.password_reset"
	EventPasswordChanged    = "user.password_changed"
	Event2FAEnabled         = "auth.2fa_enabled"
	Event2FADisabled        = "auth.2fa_disabled"
	Event2FARequired        = "auth.2fa_required"
	Event2FARecoveryUsed    = "auth.2fa_recovery_used"
	EventResetTokenIssued   = "auth.reset_token_issued" //nolint:gosec // audit event name, not a credential
	EventResetCompleted     = "auth.reset_completed"
	EventPreferencesChanged = "user.preferences_changed"
	EventInverterSetting    = "inverter.setting_changed"
	EventInverterWrites     = "inverter.writes_toggled"
)

// AuditEntry is one security event.
type AuditEntry struct {
	At       time.Time
	Event    string
	UserID   int64 // 0 stores NULL
	Username string
	IP       string
	Detail   string
}

// Audit appends an entry to the audit log.
func Audit(ctx context.Context, db *store.DB, e AuditEntry) error {
	at := e.At
	if at.IsZero() {
		at = time.Now()
	}
	var userID any
	if e.UserID > 0 {
		userID = e.UserID
	}
	_, err := db.ExecContext(ctx,
		`INSERT INTO audit_log (at, event, user_id, username, ip, detail) VALUES (?, ?, ?, ?, ?, ?)`,
		formatTime(at), e.Event, userID, e.Username, e.IP, e.Detail)
	if err != nil {
		return fmt.Errorf("auth: write audit entry: %w", err)
	}
	return nil
}

// AuditRecord is one row read back from the audit log.
type AuditRecord struct {
	ID       int64
	At       time.Time
	Event    string
	UserID   int64
	Username string
	IP       string
	Detail   string
}

// AuditRecords returns recent audit entries, newest first, limited to limit.
func AuditRecords(ctx context.Context, db *store.DB, limit int) ([]AuditRecord, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	rows, err := db.QueryContext(ctx,
		`SELECT id, at, event, COALESCE(user_id, 0), username, ip, detail FROM audit_log ORDER BY at DESC, id DESC LIMIT ?`, limit)
	if err != nil {
		return nil, fmt.Errorf("auth: read audit log: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []AuditRecord
	for rows.Next() {
		var (
			r  AuditRecord
			at string
		)
		if err := rows.Scan(&r.ID, &at, &r.Event, &r.UserID, &r.Username, &r.IP, &r.Detail); err != nil {
			return nil, err
		}
		if t, err := parseTime(at); err == nil {
			r.At = t
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return order.NewestFirst(out, func(r AuditRecord) time.Time { return r.At }), nil
}
