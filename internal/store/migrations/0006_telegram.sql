-- Telegram chats paired through single-use codes and the codes themselves.
-- Codes are stored only as SHA-256 hashes; the raw code is shown once in the
-- admin UI and is never persisted.
CREATE TABLE telegram_chats (
    chat_id         INTEGER PRIMARY KEY,
    language        TEXT NOT NULL DEFAULT 'en' CHECK (language IN ('en', 'id')),
    prefs           TEXT NOT NULL DEFAULT '{}',
    paired_at       INTEGER NOT NULL,
    last_daily_date TEXT NOT NULL DEFAULT ''
) STRICT;

CREATE TABLE telegram_pairing_codes (
    code_hash  TEXT PRIMARY KEY,
    expires_at INTEGER NOT NULL,
    used_at    INTEGER,
    created_at INTEGER NOT NULL
) STRICT;
