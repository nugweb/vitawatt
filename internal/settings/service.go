// Package settings enforces the layered gates for inverter setting changes:
// driver capability, per-model verification, the admin toggle, password/TOTP
// re-confirmation, a per-instance rate limit, read-back verification, audit,
// and the setting-changed event.
package settings

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/nugweb/vitawatt/internal/auth"
	"github.com/nugweb/vitawatt/internal/device"
	"github.com/nugweb/vitawatt/internal/driver"
	"github.com/nugweb/vitawatt/internal/driver/pi30"
	"github.com/nugweb/vitawatt/internal/events"
	"github.com/nugweb/vitawatt/internal/store"
)

const (
	// SettingEnabled is the admin switch in Settings. It defaults to off.
	SettingEnabled = "inverter_changes_enabled"
	// DefaultRateLimit is the minimum gap between setting-change attempts.
	DefaultRateLimit = 10 * time.Second
)

// Gate reason keys shown next to disabled controls.
const (
	ReasonUnverified = "inverter.gate.unverified"
	ReasonDisabled   = "inverter.gate.disabled"
)

// Typed errors callers map to translated messages.
var (
	ErrForbidden        = errors.New("settings: admin role required")
	ErrUnknownDevice    = errors.New("settings: inverter device not found")
	ErrUnsupported      = errors.New("settings: driver does not support writing")
	ErrUnknownSetting   = errors.New("settings: setting is outside the driver whitelist")
	ErrDisabled         = errors.New("settings: inverter setting changes are turned off")
	ErrUnverified       = errors.New("settings: setting is not verified for this device model")
	ErrInvalidValue     = errors.New("settings: invalid setting value")
	ErrReauthFailed     = errors.New("settings: password or TOTP confirmation failed")
	ErrRateLimited      = errors.New("settings: a setting was changed less than 10 seconds ago")
	ErrReadFailed       = errors.New("settings: could not read the current setting")
	ErrWriteFailed      = errors.New("settings: the inverter rejected the change")
	ErrReadbackFailed   = errors.New("settings: could not read the setting back")
	ErrReadbackMismatch = errors.New("settings: read-back value does not match")
)

// OpenFunc opens a writer for one configured device and returns its closer.
type OpenFunc func(ctx context.Context, cfg device.Config) (driver.Writer, func() error, error)

// Options configures a Service.
type Options struct {
	DB   *store.DB
	Auth *auth.Service
	Log  *slog.Logger
	// Now defaults to time.Now. Tests inject a fake clock.
	Now func() time.Time
	// Open defaults to the real pi30 serial driver.
	Open OpenFunc
	// Verification overrides the driver's per-model support declaration. Tests
	// use it to mark a setting verified without changing production defaults.
	Verification func(model string, setting driver.Setting) driver.Support
	// RateLimit defaults to DefaultRateLimit.
	RateLimit time.Duration
}

// Service is the inverter setting change coordinator.
type Service struct {
	db           *store.DB
	auth         *auth.Service
	log          *slog.Logger
	now          func() time.Time
	open         OpenFunc
	verification func(string, driver.Setting) driver.Support
	rateLimit    time.Duration

	mu         sync.Mutex
	lastChange time.Time
}

// NewService builds the service with safe defaults.
func NewService(opt Options) *Service {
	if opt.Log == nil {
		opt.Log = slog.Default()
	}
	if opt.Now == nil {
		opt.Now = time.Now
	}
	if opt.Open == nil {
		opt.Open = openDefault
	}
	if opt.RateLimit <= 0 {
		opt.RateLimit = DefaultRateLimit
	}
	return &Service{
		db: opt.DB, auth: opt.Auth, log: opt.Log, now: opt.Now,
		open: opt.Open, verification: opt.Verification, rateLimit: opt.RateLimit,
	}
}

func openDefault(ctx context.Context, cfg device.Config) (driver.Writer, func() error, error) {
	switch cfg.Driver {
	case "pi30":
		d, err := pi30.Open(ctx, driver.Config{
			ID: cfg.ID, Name: cfg.Name, Driver: cfg.Driver, Params: cfg.Params,
		})
		if err != nil {
			return nil, nil, err
		}
		writer, ok := d.(driver.Writer)
		if !ok {
			_ = d.Close()
			return nil, nil, fmt.Errorf("%w: pi30 writer", ErrUnsupported)
		}
		return writer, d.Close, nil
	default:
		return nil, nil, fmt.Errorf("%w: %s", ErrUnsupported, cfg.Driver)
	}
}

func (s *Service) support(model string, setting driver.Setting) driver.Support {
	if s.verification != nil {
		return s.verification(model, setting)
	}
	return setting.SupportFor(model)
}

// Enabled reports whether the admin switch allows inverter writes.
func (s *Service) Enabled(ctx context.Context) (bool, error) {
	if s.db == nil {
		return false, errors.New("settings: no database")
	}
	raw, ok, err := s.db.GetSetting(ctx, SettingEnabled)
	if err != nil {
		return false, fmt.Errorf("settings: read %s: %w", SettingEnabled, err)
	}
	return ok && raw == "true", nil
}

// SetEnabled changes the admin switch and records who toggled it.
func (s *Service) SetEnabled(ctx context.Context, actor auth.User, enabled bool, now time.Time, ip string) error {
	if actor.ID == 0 || !actor.IsAdmin() {
		return ErrForbidden
	}
	if s.db == nil {
		return errors.New("settings: no database")
	}
	if now.IsZero() {
		now = s.now()
	}
	val := "false"
	if enabled {
		val = "true"
	}
	if err := s.db.SetSetting(ctx, SettingEnabled, val); err != nil {
		return fmt.Errorf("settings: write %s: %w", SettingEnabled, err)
	}
	return auth.Audit(ctx, s.db, auth.AuditEntry{
		At: now, Event: auth.EventInverterWrites, UserID: actor.ID, Username: actor.Username, IP: ip,
		Detail: "enabled=" + val,
	})
}

// SettingSnapshot is one writable setting and its current value/gate state.
type SettingSnapshot struct {
	Setting    driver.Setting
	Current    string
	ReadErr    error
	Support    driver.Support
	Verified   bool
	Enabled    bool
	CanChange  bool
	ReasonKeys []string
}

// DeviceSnapshot is one configured inverter and its writable settings.
type DeviceSnapshot struct {
	Device   device.Config
	Model    string
	Settings []SettingSnapshot
	Err      error
}

// Snapshot reads configured inverters and their current setting values. A
// per-device failure is returned on that device rather than hiding the others.
func (s *Service) Snapshot(ctx context.Context) ([]DeviceSnapshot, error) {
	enabled, err := s.Enabled(ctx)
	if err != nil {
		return nil, err
	}
	devices, err := device.List(ctx, s.db)
	if err != nil {
		return nil, fmt.Errorf("settings: list devices: %w", err)
	}
	var out []DeviceSnapshot
	for _, cfg := range devices {
		if cfg.Kind != device.KindInverter {
			continue
		}
		snap := DeviceSnapshot{Device: cfg}
		w, closeFn, err := s.open(ctx, cfg)
		if err != nil {
			snap.Err = err
			out = append(out, snap)
			continue
		}
		info := w.Info()
		snap.Model = settingModel(cfg, info)
		for _, setting := range w.WritableSettings() {
			ss := SettingSnapshot{
				Setting: setting,
				Support: s.support(snap.Model, setting),
				Enabled: enabled,
			}
			ss.Verified = ss.Support == driver.Verified
			ss.CanChange = ss.Verified && enabled
			if !ss.Verified {
				ss.ReasonKeys = append(ss.ReasonKeys, ReasonUnverified)
			}
			if !enabled {
				ss.ReasonKeys = append(ss.ReasonKeys, ReasonDisabled)
			}
			ss.Current, ss.ReadErr = w.ReadSetting(ctx, setting.Key)
			if ss.ReadErr == nil {
				if canonical, nerr := setting.NormalizeValue(ss.Current); nerr == nil {
					ss.Current = canonical
				}
			}
			snap.Settings = append(snap.Settings, ss)
		}
		if cerr := closeFn(); cerr != nil {
			s.log.Warn("close inverter after reading settings", "device", cfg.ID, "err", cerr)
		}
		out = append(out, snap)
	}
	return out, nil
}

func settingModel(cfg device.Config, info driver.Info) string {
	if m := strings.TrimSpace(cfg.Params["model"]); m != "" {
		return m
	}
	if strings.TrimSpace(info.Model) != "" {
		return info.Model
	}
	return info.Driver
}

// ChangeRequest asks for one inverter setting change.
type ChangeRequest struct {
	Actor   auth.User
	Device  string
	Setting string
	Value   string
	// Re-authentication: either the account password or, when enabled, a
	// current TOTP code.
	Password string
	TOTPCode string
	IP       string
}

// ChangeResult reports the outcome of a change attempt.
type ChangeResult struct {
	Device   string
	Setting  string
	Old      string
	New      string
	Readback string
	Result   string // success, write_failed, readback_failed, readback_mismatch
}

// Change executes the full gated change flow and always records an audit row
// once the write stage is reached. A setting-changed event is recorded only
// when the read-back confirms the new value.
func (s *Service) Change(ctx context.Context, req ChangeRequest) (ChangeResult, error) {
	if req.Actor.ID == 0 || !req.Actor.IsAdmin() {
		return ChangeResult{}, ErrForbidden
	}
	if s.db == nil {
		return ChangeResult{}, errors.New("settings: no database")
	}
	if s.auth == nil {
		return ChangeResult{}, errors.New("settings: no auth service")
	}
	now := s.now()

	s.mu.Lock()
	defer s.mu.Unlock()

	if !s.lastChange.IsZero() && now.Sub(s.lastChange) < s.rateLimit {
		return ChangeResult{}, ErrRateLimited
	}

	cfg, err := device.Get(ctx, s.db, strings.TrimSpace(req.Device))
	if err != nil {
		if errors.Is(err, device.ErrNotFound) {
			return ChangeResult{}, ErrUnknownDevice
		}
		return ChangeResult{}, fmt.Errorf("settings: read device: %w", err)
	}
	if cfg.Kind != device.KindInverter {
		return ChangeResult{}, ErrUnknownDevice
	}

	w, closeFn, err := s.open(ctx, cfg)
	if err != nil {
		if errors.Is(err, ErrUnsupported) {
			return ChangeResult{}, err
		}
		return ChangeResult{}, fmt.Errorf("%w: %w", ErrReadFailed, err)
	}
	defer func() {
		if cerr := closeFn(); cerr != nil {
			s.log.Warn("close inverter after setting change", "device", cfg.ID, "err", cerr)
		}
	}()

	// Gate 1: the driver must declare this setting on its write whitelist.
	var setting driver.Setting
	found := false
	for _, candidate := range w.WritableSettings() {
		if candidate.Key == req.Setting {
			setting = candidate
			found = true
			break
		}
	}
	if !found {
		return ChangeResult{}, ErrUnknownSetting
	}

	// Gate 2: the setting must be verified for this model.
	model := settingModel(cfg, w.Info())
	if s.support(model, setting) != driver.Verified {
		return ChangeResult{}, ErrUnverified
	}

	// Gate 3: the admin switch must be on.
	enabled, err := s.Enabled(ctx)
	if err != nil {
		return ChangeResult{}, err
	}
	if !enabled {
		return ChangeResult{}, ErrDisabled
	}

	value, err := setting.NormalizeValue(req.Value)
	if err != nil {
		return ChangeResult{}, fmt.Errorf("%w: %w", ErrInvalidValue, err)
	}

	if err := s.auth.ConfirmCredential(ctx, req.Actor, req.Password, req.TOTPCode, now); err != nil {
		if errors.Is(err, auth.ErrReauthFailed) {
			return ChangeResult{}, ErrReauthFailed
		}
		return ChangeResult{}, fmt.Errorf("%w: %w", ErrReauthFailed, err)
	}

	oldRaw, err := w.ReadSetting(ctx, setting.Key)
	if err != nil {
		return ChangeResult{}, fmt.Errorf("%w: %w", ErrReadFailed, err)
	}
	old := strings.TrimSpace(oldRaw)
	if canonical, nerr := setting.NormalizeValue(oldRaw); nerr == nil {
		old = canonical
	}

	// From here on the device is touched; the rate-limit window starts even
	// if the write or read-back later fails.
	s.lastChange = now
	res := ChangeResult{Device: cfg.ID, Setting: setting.Key, Old: old, New: value, Result: "success"}
	var failure error
	if werr := w.WriteSetting(ctx, setting.Key, value); werr != nil {
		res.Result = "write_failed"
		failure = fmt.Errorf("%w: %w", ErrWriteFailed, werr)
	} else {
		readbackRaw, rerr := w.ReadSetting(ctx, setting.Key)
		if rerr != nil {
			res.Result = "readback_failed"
			failure = fmt.Errorf("%w: %w", ErrReadbackFailed, rerr)
		} else {
			readback := strings.TrimSpace(readbackRaw)
			if canonical, nerr := setting.NormalizeValue(readbackRaw); nerr == nil {
				readback = canonical
			}
			res.Readback = readback
			if readback != value {
				res.Result = "readback_mismatch"
				failure = fmt.Errorf("%w: wanted %s, read %s", ErrReadbackMismatch, value, readback)
			}
		}
	}

	detail, _ := json.Marshal(map[string]string{
		"device": cfg.ID, "setting": setting.Key, "old": old, "new": value,
		"readback": res.Readback, "result": res.Result,
	})
	if aerr := auth.Audit(ctx, s.db, auth.AuditEntry{
		At: now, Event: auth.EventInverterSetting, UserID: req.Actor.ID,
		Username: req.Actor.Username, IP: req.IP, Detail: string(detail),
	}); aerr != nil {
		if failure == nil {
			return res, fmt.Errorf("settings: write audit: %w", aerr)
		}
		s.log.Error("write inverter setting audit after failure", "err", aerr)
	}
	if res.Result == "success" {
		if _, eerr := events.Record(ctx, s.db, events.RecordInput{
			Code: events.CodeSettingChanged, At: now, Device: cfg.ID,
			Params: map[string]any{
				"setting": setting.Key, "old": old, "new": value, "user": req.Actor.Username,
			},
		}); eerr != nil {
			return res, fmt.Errorf("settings: record event: %w", eerr)
		}
	}
	return res, failure
}
