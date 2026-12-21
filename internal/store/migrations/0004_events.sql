-- Event log: one row per condition episode or recorded action, stored as a
-- code plus JSON parameters so the page renders it in the reader's language.
CREATE TABLE events (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    code       TEXT NOT NULL,
    level      TEXT NOT NULL CHECK (level IN ('info', 'warning', 'danger')),
    started_at INTEGER NOT NULL, -- unix milliseconds UTC
    ended_at   INTEGER,          -- NULL while the condition is ongoing
    params     TEXT NOT NULL DEFAULT '{}',
    device     TEXT NOT NULL DEFAULT ''
) STRICT;

CREATE INDEX idx_events_started ON events(started_at);
CREATE INDEX idx_events_level ON events(level);
