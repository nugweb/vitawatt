// Package device stores the configured devices and defines the scanner, port
// lister, prober, and read-tester interfaces the setup wizard uses.
package device

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/nugweb/vitawatt/internal/store"
)

// Kind is the device category.
type Kind string

const (
	KindInverter Kind = "inverter"
	KindBMS      Kind = "bms"
)

// Validation errors.
var (
	ErrNotFound     = errors.New("device: not found")
	ErrInvalidKind  = errors.New("device: unknown kind")
	ErrNameRequired = errors.New("device: name is required")
	ErrDriver       = errors.New("device: driver is required")
)

// Config describes one configured device. Params never holds secrets.
type Config struct {
	ID        string
	Name      string
	Kind      Kind
	Driver    string
	Params    map[string]string
	CreatedAt time.Time
	UpdatedAt time.Time
}

// Validate checks the user-editable fields.
func (c Config) Validate() error {
	if strings.TrimSpace(c.Name) == "" {
		return ErrNameRequired
	}
	if c.Kind != KindInverter && c.Kind != KindBMS {
		return ErrInvalidKind
	}
	if strings.TrimSpace(c.Driver) == "" {
		return ErrDriver
	}
	return nil
}

// isSecretKey reports whether a parameter key looks like a credential. Such
// parameters are dropped before they ever reach the database.
func isSecretKey(key string) bool {
	k := strings.ToLower(key)
	for _, word := range []string{"token", "secret", "password", "passwd", "credential", "private", "apikey", "api_key"} {
		if strings.Contains(k, word) {
			return true
		}
	}
	return false
}

// SanitizeParams returns a copy of params without secret-like keys.
func SanitizeParams(params map[string]string) map[string]string {
	out := make(map[string]string, len(params))
	for k, v := range params {
		if isSecretKey(k) || strings.TrimSpace(k) == "" {
			continue
		}
		out[k] = strings.TrimSpace(v)
	}
	return out
}

// Slug returns a stable id fragment from a display name.
func Slug(name string) string {
	var b strings.Builder
	prevDash := true
	for _, r := range strings.ToLower(strings.TrimSpace(name)) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
			prevDash = false
		default:
			if !prevDash {
				b.WriteByte('-')
				prevDash = true
			}
		}
	}
	s := strings.Trim(b.String(), "-")
	if s == "" {
		s = "device"
	}
	return s
}

const deviceColumns = `SELECT id, name, kind, driver, params, created_at, updated_at FROM devices`

func scanConfig(sc interface{ Scan(...any) error }) (Config, error) {
	var (
		c          Config
		kind       string
		params     string
		createdRaw string
		updatedRaw string
	)
	if err := sc.Scan(&c.ID, &c.Name, &kind, &c.Driver, &params, &createdRaw, &updatedRaw); err != nil {
		return Config{}, err
	}
	c.Kind = Kind(kind)
	c.Params = map[string]string{}
	if params != "" {
		if err := json.Unmarshal([]byte(params), &c.Params); err != nil {
			return Config{}, fmt.Errorf("device: decode params for %q: %w", c.ID, err)
		}
	}
	c.CreatedAt, _ = time.Parse(time.RFC3339Nano, createdRaw)
	c.UpdatedAt, _ = time.Parse(time.RFC3339Nano, updatedRaw)
	return c, nil
}

// List returns every configured device ordered by kind and name.
func List(ctx context.Context, db *store.DB) ([]Config, error) {
	rows, err := db.QueryContext(ctx, deviceColumns+` ORDER BY kind, name, id`)
	if err != nil {
		return nil, fmt.Errorf("device: list: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []Config
	for rows.Next() {
		c, err := scanConfig(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// Get returns one device by id.
func Get(ctx context.Context, db *store.DB, id string) (Config, error) {
	row := db.QueryRowContext(ctx, deviceColumns+` WHERE id = ?`, id)
	c, err := scanConfig(row)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Config{}, ErrNotFound
		}
		return Config{}, fmt.Errorf("device: get %q: %w", id, err)
	}
	return c, nil
}

// Save validates and upserts a device. Secret-like parameters are removed and
// never persisted. When ID is empty a unique id is derived from the name.
func Save(ctx context.Context, db *store.DB, c Config, now time.Time) (Config, error) {
	if err := c.Validate(); err != nil {
		return Config{}, err
	}
	if now.IsZero() {
		now = time.Now()
	}
	c.Name = strings.TrimSpace(c.Name)
	c.Driver = strings.TrimSpace(c.Driver)
	c.Params = SanitizeParams(c.Params)
	if c.ID == "" {
		base := Slug(c.Name)
		c.ID = base
		for i := 2; ; i++ {
			var n int
			if err := db.QueryRowContext(ctx, `SELECT count(*) FROM devices WHERE id = ?`, c.ID).Scan(&n); err != nil {
				return Config{}, fmt.Errorf("device: check id: %w", err)
			}
			if n == 0 {
				break
			}
			c.ID = fmt.Sprintf("%s-%d", base, i)
		}
	}
	params, err := json.Marshal(c.Params)
	if err != nil {
		return Config{}, fmt.Errorf("device: encode params: %w", err)
	}
	var existing string
	err = db.QueryRowContext(ctx, `SELECT created_at FROM devices WHERE id = ?`, c.ID).Scan(&existing)
	newRow := errors.Is(err, sql.ErrNoRows)
	ts := now.UTC().Format(time.RFC3339Nano)
	if newRow {
		if _, err := db.ExecContext(ctx, `
			INSERT INTO devices (id, name, kind, driver, params, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?)`, c.ID, c.Name, string(c.Kind), c.Driver, string(params), ts, ts); err != nil {
			return Config{}, fmt.Errorf("device: insert %q: %w", c.ID, err)
		}
		c.CreatedAt = now.UTC()
	} else if err != nil {
		return Config{}, fmt.Errorf("device: check %q: %w", c.ID, err)
	} else {
		if _, err := db.ExecContext(ctx, `
			UPDATE devices SET name = ?, kind = ?, driver = ?, params = ?, updated_at = ? WHERE id = ?`,
			c.Name, string(c.Kind), c.Driver, string(params), ts, c.ID); err != nil {
			return Config{}, fmt.Errorf("device: update %q: %w", c.ID, err)
		}
		c.CreatedAt, _ = time.Parse(time.RFC3339Nano, existing)
	}
	c.UpdatedAt = now.UTC()
	return c, nil
}

// Delete removes a configured device.
func Delete(ctx context.Context, db *store.DB, id string) error {
	res, err := db.ExecContext(ctx, `DELETE FROM devices WHERE id = ?`, id)
	if err != nil {
		return fmt.Errorf("device: delete %q: %w", id, err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// SortedParamKeys returns the keys of params in stable order.
func SortedParamKeys(params map[string]string) []string {
	keys := make([]string, 0, len(params))
	for k := range params {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
