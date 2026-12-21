package auth

import (
	"context"
	"fmt"
	"time"

	"github.com/nugweb/vitawatt/internal/store"
)

// RateLimitOptions configures the progressive login delay.
type RateLimitOptions struct {
	Window       time.Duration // how far back failed attempts are counted; default 15m
	FreeAttempts int           // failures allowed before delaying; default 5
	BaseDelay    time.Duration // delay after the free attempts; default 1s
	MaxDelay     time.Duration // longest delay; default 30s
}

func (o *RateLimitOptions) fill() {
	if o.Window <= 0 {
		o.Window = 15 * time.Minute
	}
	if o.FreeAttempts <= 0 {
		o.FreeAttempts = 5
	}
	if o.BaseDelay <= 0 {
		o.BaseDelay = time.Second
	}
	if o.MaxDelay <= 0 {
		o.MaxDelay = 30 * time.Second
	}
	if o.MaxDelay < o.BaseDelay {
		o.MaxDelay = o.BaseDelay
	}
}

// RecordLoginAttempt stores one login attempt for throttling and auditing.
func RecordLoginAttempt(ctx context.Context, db *store.DB, account, ip string, success bool, at time.Time) error {
	ok := 0
	if success {
		ok = 1
	}
	if _, err := db.ExecContext(ctx,
		`INSERT INTO login_attempts (at, account, ip, success) VALUES (?, ?, ?, ?)`,
		at.UTC().UnixMilli(), account, ip, ok); err != nil {
		return fmt.Errorf("auth: record login attempt: %w", err)
	}
	return nil
}

// loginDelay computes the progressive delay from recent failures for the
// account and for the IP; the larger of the two wins.
func (s *Service) loginDelay(ctx context.Context, account, ip string, now time.Time) (time.Duration, error) {
	since := now.Add(-s.opt.RateLimit.Window).UTC().UnixMilli()
	accountCount, err := s.failureCount(ctx, "account = ?", account, since)
	if err != nil {
		return 0, err
	}
	ipCount, err := s.failureCount(ctx, "ip = ?", ip, since)
	if err != nil {
		return 0, err
	}
	delay := s.opt.RateLimit.delayFor(max(accountCount, ipCount))
	return delay, nil
}

func (s *Service) failureCount(ctx context.Context, where, value string, sinceMs int64) (int, error) {
	if value == "" {
		return 0, nil
	}
	var n int
	err := s.db.QueryRowContext(ctx,
		`SELECT count(*) FROM login_attempts WHERE success = 0 AND at >= ? AND `+where,
		sinceMs, value).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("auth: count login failures: %w", err)
	}
	return n, nil
}

func (o RateLimitOptions) delayFor(failures int) time.Duration {
	if failures < o.FreeAttempts {
		return 0
	}
	d := o.BaseDelay
	for i := o.FreeAttempts; i < failures && d < o.MaxDelay; i++ {
		d *= 2
	}
	if d > o.MaxDelay {
		d = o.MaxDelay
	}
	return d
}
