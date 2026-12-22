// Package telegram implements the read-only Telegram bot: pairing, per-chat
// language and notification preferences, event notifications, daily summary,
// and read-only commands.
package telegram

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/nugweb/vitawatt/internal/store"
)

// Pairing errors.
var (
	ErrPairingInvalid = errors.New("telegram: pairing code is invalid or expired")
	ErrChatNotFound   = errors.New("telegram: chat not found")
)

// DefaultPairingTTL is how long an admin pairing code stays valid.
const DefaultPairingTTL = 10 * time.Minute

// Notification category keys stored per chat.
const (
	CategoryGrid        = "grid"
	CategoryBattery     = "battery"
	CategoryBatteryMode = "battery_mode"
	CategoryConnection  = "connection"
	CategoryInverter    = "inverter"
	CategoryBMS         = "bms"
	CategoryTemperature = "temperature"
	CategoryImbalance   = "imbalance"
)

// Categories is the stable list of notification categories for the UI.
var Categories = []string{
	CategoryGrid,
	CategoryBattery,
	CategoryBatteryMode,
	CategoryConnection,
	CategoryInverter,
	CategoryBMS,
	CategoryTemperature,
	CategoryImbalance,
}

// ChatPrefs says which notification categories a chat wants. A missing key is
// treated as enabled so older rows keep all notifications.
type ChatPrefs map[string]bool

// DefaultPrefs returns every category enabled.
func DefaultPrefs() ChatPrefs {
	out := make(ChatPrefs, len(Categories))
	for _, c := range Categories {
		out[c] = true
	}
	return out
}

// NormalizePrefs drops unknown keys and fills missing categories with true.
func NormalizePrefs(p ChatPrefs) ChatPrefs {
	out := ChatPrefs{}
	for _, c := range Categories {
		if v, ok := p[c]; ok {
			out[c] = v
		} else {
			out[c] = true
		}
	}
	return out
}

// Enabled reports whether a category is enabled for p.
func (p ChatPrefs) Enabled(category string) bool {
	if p == nil {
		return true
	}
	if v, ok := p[category]; ok {
		return v
	}
	return true
}

// Chat is one paired Telegram chat.
type Chat struct {
	ChatID        int64
	Language      string
	Prefs         ChatPrefs
	PairedAt      time.Time
	LastDailyDate string
}

// CategoryForEvent maps an event code to its notification category. An empty
// result means the event is not notified automatically.
func CategoryForEvent(code string) string {
	switch code {
	case "grid_outage", "grid_restored":
		return CategoryGrid
	case "battery_low", "battery_critical":
		return CategoryBattery
	case "battery_charging", "battery_discharging", "battery_idle":
		return CategoryBatteryMode
	case "device_disconnected", "device_connected":
		return CategoryConnection
	case "inverter_fault":
		return CategoryInverter
	case "bms_protection":
		return CategoryBMS
	case "high_temp":
		return CategoryTemperature
	case "cell_imbalance":
		return CategoryImbalance
	default:
		return ""
	}
}

// Notifies reports whether a chat wants the event code.
func Notifies(prefs ChatPrefs, code string) bool {
	cat := CategoryForEvent(code)
	if cat == "" {
		return false
	}
	return prefs.Enabled(cat)
}

func normalizeCode(raw string) string {
	raw = strings.ToUpper(strings.TrimSpace(raw))
	raw = strings.NewReplacer("-", "", " ", "").Replace(raw)
	return raw
}

func hashCode(raw string) string {
	sum := sha256.Sum256([]byte(normalizeCode(raw)))
	return hex.EncodeToString(sum[:])
}

// CreatePairingCode generates a single-use short-lived code, stores its hash,
// and returns the raw code for one-time display.
func CreatePairingCode(ctx context.Context, db *store.DB, now time.Time, ttl time.Duration) (string, time.Time, error) {
	if ttl <= 0 {
		ttl = DefaultPairingTTL
	}
	const alphabet = "ABCDEFGHJKLMNPQRSTUVWXYZ23456789"
	buf := make([]byte, 8)
	if _, err := rand.Read(buf); err != nil {
		return "", time.Time{}, fmt.Errorf("telegram: generate pairing code: %w", err)
	}
	chars := make([]byte, 8)
	for i, b := range buf {
		chars[i] = alphabet[int(b)%len(alphabet)]
	}
	raw := string(chars[0:4]) + "-" + string(chars[4:8])
	expires := now.Add(ttl)
	if _, err := db.ExecContext(ctx, `
		INSERT INTO telegram_pairing_codes (code_hash, expires_at, used_at, created_at)
		VALUES (?, ?, NULL, ?)`, hashCode(raw), expires.UTC().UnixMilli(), now.UTC().UnixMilli()); err != nil {
		return "", time.Time{}, fmt.Errorf("telegram: store pairing code: %w", err)
	}
	return raw, expires, nil
}

// PairWithCode consumes a valid pairing code and registers the chat. The
// default language comes from the instance default_language setting.
func PairWithCode(ctx context.Context, db *store.DB, raw string, chatID int64, now time.Time) (Chat, error) {
	norm := normalizeCode(raw)
	if len(norm) < 4 {
		return Chat{}, ErrPairingInvalid
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return Chat{}, fmt.Errorf("telegram: begin pairing: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	hash := hashCode(norm)
	var expires int64
	var usedAt sql.NullInt64
	err = tx.QueryRowContext(ctx,
		`SELECT expires_at, used_at FROM telegram_pairing_codes WHERE code_hash = ?`, hash).Scan(&expires, &usedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return Chat{}, ErrPairingInvalid
	}
	if err != nil {
		return Chat{}, fmt.Errorf("telegram: read pairing code: %w", err)
	}
	ms := now.UTC().UnixMilli()
	if usedAt.Valid || ms > expires {
		return Chat{}, ErrPairingInvalid
	}
	if _, err := tx.ExecContext(ctx, `UPDATE telegram_pairing_codes SET used_at = ? WHERE code_hash = ?`, ms, hash); err != nil {
		return Chat{}, fmt.Errorf("telegram: consume pairing code: %w", err)
	}
	var existing int
	err = tx.QueryRowContext(ctx, `SELECT count(*) FROM telegram_chats WHERE chat_id = ?`, chatID).Scan(&existing)
	if err != nil {
		return Chat{}, fmt.Errorf("telegram: check chat: %w", err)
	}
	if existing == 0 {
		lang := "en"
		var rawLang string
		lerr := tx.QueryRowContext(ctx, `SELECT value FROM settings WHERE key = 'default_language'`).Scan(&rawLang)
		if lerr == nil && (rawLang == "en" || rawLang == "id") {
			lang = rawLang
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO telegram_chats (chat_id, language, prefs, paired_at, last_daily_date)
			VALUES (?, ?, ?, ?, '')`, chatID, lang, `{"grid":true,"battery":true,"battery_mode":true,"connection":true,"inverter":true,"bms":true,"temperature":true,"imbalance":true}`, ms); err != nil {
			return Chat{}, fmt.Errorf("telegram: insert chat: %w", err)
		}
	} else {
		if _, err := tx.ExecContext(ctx, `UPDATE telegram_chats SET paired_at = ? WHERE chat_id = ?`, ms, chatID); err != nil {
			return Chat{}, fmt.Errorf("telegram: update chat: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return Chat{}, fmt.Errorf("telegram: commit pairing: %w", err)
	}
	return GetChat(ctx, db, chatID)
}

func scanChat(sc interface{ Scan(...any) error }) (Chat, error) {
	var (
		c        Chat
		rawPrefs string
		pairedAt int64
	)
	if err := sc.Scan(&c.ChatID, &c.Language, &rawPrefs, &pairedAt, &c.LastDailyDate); err != nil {
		return Chat{}, err
	}
	c.PairedAt = time.UnixMilli(pairedAt).UTC()
	c.Prefs = DefaultPrefs()
	if rawPrefs != "" {
		var stored ChatPrefs
		if err := json.Unmarshal([]byte(rawPrefs), &stored); err != nil {
			return Chat{}, fmt.Errorf("telegram: decode chat prefs: %w", err)
		}
		c.Prefs = NormalizePrefs(stored)
	}
	return c, nil
}

// GetChat returns one paired chat.
func GetChat(ctx context.Context, db *store.DB, chatID int64) (Chat, error) {
	row := db.QueryRowContext(ctx,
		`SELECT chat_id, language, prefs, paired_at, last_daily_date FROM telegram_chats WHERE chat_id = ?`, chatID)
	c, err := scanChat(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Chat{}, ErrChatNotFound
	}
	if err != nil {
		return Chat{}, fmt.Errorf("telegram: get chat: %w", err)
	}
	return c, nil
}

// ListChats returns every paired chat ordered by chat id.
func ListChats(ctx context.Context, db *store.DB) ([]Chat, error) {
	rows, err := db.QueryContext(ctx,
		`SELECT chat_id, language, prefs, paired_at, last_daily_date FROM telegram_chats ORDER BY chat_id`)
	if err != nil {
		return nil, fmt.Errorf("telegram: list chats: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []Chat
	for rows.Next() {
		c, err := scanChat(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ChatID < out[j].ChatID })
	return out, nil
}

// RevokeChat removes a chat from the allowlist.
func RevokeChat(ctx context.Context, db *store.DB, chatID int64) error {
	res, err := db.ExecContext(ctx, `DELETE FROM telegram_chats WHERE chat_id = ?`, chatID)
	if err != nil {
		return fmt.Errorf("telegram: revoke chat: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrChatNotFound
	}
	return nil
}

// SetLanguage updates the chat language.
func SetLanguage(ctx context.Context, db *store.DB, chatID int64, lang string) error {
	if lang != "en" && lang != "id" {
		return fmt.Errorf("telegram: unsupported language %q", lang)
	}
	res, err := db.ExecContext(ctx, `UPDATE telegram_chats SET language = ? WHERE chat_id = ?`, lang, chatID)
	if err != nil {
		return fmt.Errorf("telegram: set language: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrChatNotFound
	}
	return nil
}

// SetPrefs stores normalized notification preferences for a chat.
func SetPrefs(ctx context.Context, db *store.DB, chatID int64, prefs ChatPrefs) error {
	normalized := NormalizePrefs(prefs)
	raw, err := json.Marshal(normalized)
	if err != nil {
		return fmt.Errorf("telegram: encode prefs: %w", err)
	}
	res, err := db.ExecContext(ctx, `UPDATE telegram_chats SET prefs = ? WHERE chat_id = ?`, string(raw), chatID)
	if err != nil {
		return fmt.Errorf("telegram: set prefs: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrChatNotFound
	}
	return nil
}

// SetLastDailyDate records the local date a summary was sent to a chat.
func SetLastDailyDate(ctx context.Context, db *store.DB, chatID int64, date string) error {
	if _, err := db.ExecContext(ctx, `UPDATE telegram_chats SET last_daily_date = ? WHERE chat_id = ?`, date, chatID); err != nil {
		return fmt.Errorf("telegram: set last daily date: %w", err)
	}
	return nil
}

// LoadDailyHour reads the configured daily summary hour (0-23), default 20.
func LoadDailyHour(ctx context.Context, db *store.DB) int {
	raw, ok, err := db.GetSetting(ctx, "telegram_daily_hour")
	if err != nil || !ok {
		return 20
	}
	var h int
	if _, err := fmt.Sscanf(strings.TrimSpace(raw), "%d", &h); err != nil || h < 0 || h > 23 {
		return 20
	}
	return h
}
