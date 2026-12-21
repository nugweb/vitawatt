-- Bearer tokens for the read-only MCP endpoint and the usage ledger. Only
-- SHA-256 hashes of tokens are stored; the raw token is shown once on creation.
CREATE TABLE api_tokens (
    id           INTEGER PRIMARY KEY,
    name         TEXT NOT NULL,
    token_hash   TEXT NOT NULL UNIQUE,
    expires_at   INTEGER,
    revoked_at   INTEGER,
    created_at   INTEGER NOT NULL,
    last_used_at INTEGER
) STRICT;

CREATE TABLE api_token_usage (
    id       INTEGER PRIMARY KEY,
    token_id INTEGER NOT NULL REFERENCES api_tokens(id) ON DELETE CASCADE,
    at       INTEGER NOT NULL,
    tool     TEXT NOT NULL
) STRICT;

CREATE INDEX idx_api_token_usage_token_at ON api_token_usage(token_id, at);
