package auth

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// ErrTOTPNotEnabled is returned when disabling 2FA that is not enabled.
var ErrTOTPNotEnabled = errors.New("auth: two-factor authentication is not enabled")

const recoveryCodeCount = 10

// BeginTOTPSetup returns (and persists as pending) a secret for the user's
// authenticator app. It is not active until EnableTOTP verifies a code.
func (s *Service) BeginTOTPSetup(ctx context.Context, userID int64, now time.Time) (secret, uri string, err error) {
	now = s.nowOr(now)
	rec, err := s.userByID(ctx, userID)
	if err != nil {
		return "", "", err
	}
	if rec.TOTPEnabled {
		return "", "", ErrTOTPAlreadyEnabled
	}
	secret = rec.totpSecret
	if secret == "" {
		secret, err = GenerateTOTPSecret()
		if err != nil {
			return "", "", err
		}
		if _, err := s.db.ExecContext(ctx,
			`UPDATE users SET totp_secret = ?, updated_at = ? WHERE id = ?`,
			secret, formatTime(now), userID); err != nil {
			return "", "", fmt.Errorf("auth: store TOTP secret: %w", err)
		}
	}
	return secret, TOTPUri(rec.Username, secret), nil
}

// EnableTOTP verifies the first code, activates 2FA, and returns one-time
// recovery codes (only their hashes are stored).
func (s *Service) EnableTOTP(ctx context.Context, userID int64, code string, now time.Time, ip string) ([]string, error) {
	now = s.nowOr(now)
	rec, err := s.userByID(ctx, userID)
	if err != nil {
		return nil, err
	}
	if rec.TOTPEnabled {
		return nil, ErrTOTPAlreadyEnabled
	}
	if rec.totpSecret == "" {
		return nil, ErrTOTPNotStarted
	}
	if !VerifyTOTP(rec.totpSecret, code, now) {
		return nil, ErrInvalidCode
	}
	if _, err := s.db.ExecContext(ctx,
		`UPDATE users SET totp_enabled = 1, updated_at = ? WHERE id = ?`, formatTime(now), userID); err != nil {
		return nil, fmt.Errorf("auth: enable TOTP: %w", err)
	}
	if _, err := s.db.ExecContext(ctx, `DELETE FROM recovery_codes WHERE user_id = ?`, userID); err != nil {
		return nil, fmt.Errorf("auth: clear recovery codes: %w", err)
	}
	codes, hashes, err := GenerateRecoveryCodes(recoveryCodeCount)
	if err != nil {
		return nil, err
	}
	for _, h := range hashes {
		if _, err := s.db.ExecContext(ctx,
			`INSERT INTO recovery_codes (user_id, code_hash) VALUES (?, ?)`, userID, h); err != nil {
			return nil, fmt.Errorf("auth: store recovery code: %w", err)
		}
	}
	// A session that was limited until 2FA enrollment is now complete.
	if _, err := s.db.ExecContext(ctx,
		`UPDATE sessions SET limited = 0 WHERE user_id = ? AND revoked_at IS NULL`, userID); err != nil {
		return nil, fmt.Errorf("auth: unlimit sessions: %w", err)
	}
	if err := Audit(ctx, s.db, AuditEntry{At: now, Event: Event2FAEnabled, UserID: rec.ID, Username: rec.Username, IP: ip}); err != nil {
		return nil, err
	}
	return codes, nil
}

// DisableTOTP turns 2FA off after verifying a current code.
func (s *Service) DisableTOTP(ctx context.Context, userID int64, code string, now time.Time, ip string) error {
	now = s.nowOr(now)
	rec, err := s.userByID(ctx, userID)
	if err != nil {
		return err
	}
	if !rec.TOTPEnabled {
		return ErrTOTPNotEnabled
	}
	if !VerifyTOTP(rec.totpSecret, code, now) {
		return ErrInvalidCode
	}
	if _, err := s.db.ExecContext(ctx,
		`UPDATE users SET totp_enabled = 0, totp_secret = '', updated_at = ? WHERE id = ?`, formatTime(now), userID); err != nil {
		return fmt.Errorf("auth: disable TOTP: %w", err)
	}
	if _, err := s.db.ExecContext(ctx, `DELETE FROM recovery_codes WHERE user_id = ?`, userID); err != nil {
		return fmt.Errorf("auth: clear recovery codes: %w", err)
	}
	return Audit(ctx, s.db, AuditEntry{At: now, Event: Event2FADisabled, UserID: rec.ID, Username: rec.Username, IP: ip})
}

func (s *Service) consumeRecoveryCode(ctx context.Context, userID int64, code string, now time.Time) (bool, error) {
	normalized := NormalizeRecoveryCode(code)
	if len(normalized) < 6 {
		return false, nil
	}
	var id int64
	err := s.db.QueryRowContext(ctx,
		`SELECT id FROM recovery_codes WHERE user_id = ? AND used_at IS NULL AND code_hash = ?`,
		userID, HashRecoveryCode(code)).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("auth: look up recovery code: %w", err)
	}
	res, err := s.db.ExecContext(ctx,
		`UPDATE recovery_codes SET used_at = ? WHERE id = ? AND used_at IS NULL`,
		formatTime(now), id)
	if err != nil {
		return false, fmt.Errorf("auth: use recovery code: %w", err)
	}
	n, _ := res.RowsAffected()
	return n == 1, nil
}

// RecoveryCodesRemaining reports how many unused recovery codes a user has.
func (s *Service) RecoveryCodesRemaining(ctx context.Context, userID int64) (int, error) {
	var n int
	if err := s.db.QueryRowContext(ctx,
		`SELECT count(*) FROM recovery_codes WHERE user_id = ? AND used_at IS NULL`, userID).Scan(&n); err != nil {
		return 0, fmt.Errorf("auth: count recovery codes: %w", err)
	}
	return n, nil
}

// NormalizeCode trims a user-entered code for logging-free comparisons.
func NormalizeCode(code string) string { return strings.TrimSpace(code) }
