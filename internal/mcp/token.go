// Package mcp implements VitaWatt's read-only MCP server, API token
// management, and the seven read-only tools.
package mcp

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/nugweb/vitawatt/internal/store"
)

// Token errors. HTTP handlers map all authentication failures to 401.
var (
	ErrTokenName     = errors.New("mcp: token name is required")
	ErrTokenExpiry   = errors.New("mcp: token expiry must be in the future")
	ErrTokenNotFound = errors.New("mcp: token not found")
	ErrTokenInvalid  = errors.New("mcp: invalid token")
	ErrTokenExpired  = errors.New("mcp: token expired")
	ErrTokenRevoked  = errors.New("mcp: token revoked")
)

// settingMCPEnabled is the global switch. MCP starts disabled until an admin
// creates the first token, and an admin may disable it again.
const settingMCPEnabled = "mcp_enabled"

// Token is the public metadata of an API token. The raw value and its hash
// never appear in this struct.
type Token struct {
	ID         int64
	Name       string
	CreatedAt  time.Time
	ExpiresAt  *time.Time
	RevokedAt  *time.Time
	LastUsedAt *time.Time
}

// UsageRecord is one recorded tool call.
type UsageRecord struct {
	At   time.Time
	Tool string
}

func hashToken(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}

func scanToken(sc interface{ Scan(...any) error }) (Token, error) {
	var (
		t         Token
		createdAt int64
		expires   sql.NullInt64
		revoked   sql.NullInt64
		lastUsed  sql.NullInt64
	)
	if err := sc.Scan(&t.ID, &t.Name, &createdAt, &expires, &revoked, &lastUsed); err != nil {
		return Token{}, err
	}
	t.CreatedAt = time.UnixMilli(createdAt).UTC()
	if expires.Valid {
		v := time.UnixMilli(expires.Int64).UTC()
		t.ExpiresAt = &v
	}
	if revoked.Valid {
		v := time.UnixMilli(revoked.Int64).UTC()
		t.RevokedAt = &v
	}
	if lastUsed.Valid {
		v := time.UnixMilli(lastUsed.Int64).UTC()
		t.LastUsedAt = &v
	}
	return t, nil
}

// Enabled reports whether the MCP endpoint is currently switched on.
func Enabled(ctx context.Context, db *store.DB) bool {
	raw, ok, err := db.GetSetting(ctx, settingMCPEnabled)
	return err == nil && ok && raw == "true"
}

// SetEnabled switches the MCP endpoint on or off.
func SetEnabled(ctx context.Context, db *store.DB, on bool) error {
	value := "false"
	if on {
		value = "true"
	}
	return db.SetSetting(ctx, settingMCPEnabled, value)
}

// CreateToken creates a random 256-bit bearer token, stores only its hash, and
// returns the raw token exactly once. Creating the first token also enables
// the endpoint.
func CreateToken(ctx context.Context, db *store.DB, name string, expiresAt *time.Time, now time.Time) (string, Token, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return "", Token{}, ErrTokenName
	}
	if len(name) > 120 {
		name = name[:120]
	}
	if expiresAt != nil && !expiresAt.After(now) {
		return "", Token{}, ErrTokenExpiry
	}
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", Token{}, fmt.Errorf("mcp: generate token: %w", err)
	}
	raw := "vw_" + base64.RawURLEncoding.EncodeToString(buf)
	ms := now.UTC().UnixMilli()
	var expiresArg any
	if expiresAt != nil {
		expiresArg = expiresAt.UTC().UnixMilli()
	}
	res, err := db.ExecContext(ctx, `
		INSERT INTO api_tokens (name, token_hash, expires_at, revoked_at, created_at, last_used_at)
		VALUES (?, ?, ?, NULL, ?, NULL)`, name, hashToken(raw), expiresArg, ms)
	if err != nil {
		return "", Token{}, fmt.Errorf("mcp: insert token: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return "", Token{}, fmt.Errorf("mcp: token id: %w", err)
	}
	if err := SetEnabled(ctx, db, true); err != nil {
		return "", Token{}, err
	}
	tok, err := GetToken(ctx, db, id)
	if err != nil {
		return "", Token{}, err
	}
	return raw, tok, nil
}

// GetToken returns one token's metadata by id.
func GetToken(ctx context.Context, db *store.DB, id int64) (Token, error) {
	row := db.QueryRowContext(ctx, `
		SELECT id, name, created_at, expires_at, revoked_at, last_used_at
		FROM api_tokens WHERE id = ?`, id)
	t, err := scanToken(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Token{}, ErrTokenNotFound
	}
	if err != nil {
		return Token{}, fmt.Errorf("mcp: get token: %w", err)
	}
	return t, nil
}

// ListTokens returns every token, newest first.
func ListTokens(ctx context.Context, db *store.DB) ([]Token, error) {
	rows, err := db.QueryContext(ctx, `
		SELECT id, name, created_at, expires_at, revoked_at, last_used_at
		FROM api_tokens ORDER BY id DESC`)
	if err != nil {
		return nil, fmt.Errorf("mcp: list tokens: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []Token
	for rows.Next() {
		t, err := scanToken(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

// RevokeToken marks a token revoked. Revoking an already revoked token is a
// no-op.
func RevokeToken(ctx context.Context, db *store.DB, id int64, now time.Time) error {
	res, err := db.ExecContext(ctx, `UPDATE api_tokens SET revoked_at = ? WHERE id = ? AND revoked_at IS NULL`, now.UTC().UnixMilli(), id)
	if err != nil {
		return fmt.Errorf("mcp: revoke token: %w", err)
	}
	if n, _ := res.RowsAffected(); n > 0 {
		return nil
	}
	var one int
	err = db.QueryRowContext(ctx, `SELECT 1 FROM api_tokens WHERE id = ?`, id).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrTokenNotFound
	}
	if err != nil {
		return fmt.Errorf("mcp: check token: %w", err)
	}
	return nil
}

// Authenticate verifies a bearer token and updates last_used_at on success.
func Authenticate(ctx context.Context, db *store.DB, raw string, now time.Time) (Token, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return Token{}, ErrTokenInvalid
	}
	row := db.QueryRowContext(ctx, `
		SELECT id, name, created_at, expires_at, revoked_at, last_used_at
		FROM api_tokens WHERE token_hash = ?`, hashToken(raw))
	t, err := scanToken(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Token{}, ErrTokenInvalid
	}
	if err != nil {
		return Token{}, fmt.Errorf("mcp: authenticate token: %w", err)
	}
	if t.RevokedAt != nil {
		return Token{}, ErrTokenRevoked
	}
	ms := now.UTC().UnixMilli()
	if t.ExpiresAt != nil && ms >= t.ExpiresAt.UTC().UnixMilli() {
		return Token{}, ErrTokenExpired
	}
	if _, err := db.ExecContext(ctx, `UPDATE api_tokens SET last_used_at = ? WHERE id = ?`, ms, t.ID); err != nil {
		return Token{}, fmt.Errorf("mcp: update last used: %w", err)
	}
	used := time.UnixMilli(ms).UTC()
	t.LastUsedAt = &used
	return t, nil
}

// RecordUsage records one tool call for a token.
func RecordUsage(ctx context.Context, db *store.DB, tokenID int64, tool string, now time.Time) error {
	if _, err := db.ExecContext(ctx, `
		INSERT INTO api_token_usage (token_id, at, tool) VALUES (?, ?, ?)`,
		tokenID, now.UTC().UnixMilli(), tool); err != nil {
		return fmt.Errorf("mcp: record usage: %w", err)
	}
	return nil
}

// Usage returns tool usage records for a token, oldest first.
func Usage(ctx context.Context, db *store.DB, tokenID int64, limit int) ([]UsageRecord, error) {
	if limit <= 0 {
		limit = 100
	}
	if limit > 1000 {
		limit = 1000
	}
	rows, err := db.QueryContext(ctx, `
		SELECT at, tool FROM api_token_usage
		WHERE token_id = ? ORDER BY id LIMIT ?`, tokenID, limit)
	if err != nil {
		return nil, fmt.Errorf("mcp: read usage: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []UsageRecord
	for rows.Next() {
		var (
			atMs int64
			tool string
		)
		if err := rows.Scan(&atMs, &tool); err != nil {
			return nil, err
		}
		out = append(out, UsageRecord{At: time.UnixMilli(atMs).UTC(), Tool: tool})
	}
	return out, rows.Err()
}

// UsageCount returns how many tool calls were recorded for a token.
func UsageCount(ctx context.Context, db *store.DB, tokenID int64) (int, error) {
	var n int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM api_token_usage WHERE token_id = ?`, tokenID).Scan(&n); err != nil {
		return 0, fmt.Errorf("mcp: count usage: %w", err)
	}
	return n, nil
}
