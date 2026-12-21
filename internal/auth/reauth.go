package auth

import (
	"context"
	"strings"
	"time"
)

// ConfirmCredential re-checks the signed-in user's password or, when TOTP is
// enabled, a current authenticator code. It is used for sensitive actions such
// as inverter setting changes and never creates a session or audit entry by
// itself.
func (s *Service) ConfirmCredential(ctx context.Context, user User, password, code string, now time.Time) error {
	now = s.nowOr(now)
	rec, err := s.userByID(ctx, user.ID)
	if err != nil {
		return err
	}
	if password != "" {
		if ok, err := VerifyPassword(rec.passwordHash, password); err == nil && ok {
			return nil
		}
	}
	if rec.TOTPEnabled {
		if trimmed := strings.TrimSpace(code); trimmed != "" && VerifyTOTP(rec.totpSecret, trimmed, now) {
			return nil
		}
	}
	return ErrReauthFailed
}
