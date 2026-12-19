-- Timestamps are UTC text written by the application as YYYY-MM-DDTHH:MM:SS.mmmZ.
-- That fixed width sorts correctly as a plain string. Calendar dates are YYYY-MM-DD.

CREATE TABLE entries (
    id            TEXT PRIMARY KEY CHECK (length(id) = 36),   -- UUIDv7
    title         TEXT,
    content       TEXT NOT NULL,                              -- Markdown
    entry_date    TEXT NOT NULL CHECK (date(entry_date) IS entry_date),
    created_at    TEXT NOT NULL CHECK (created_at GLOB '????-??-??T??:??:??.???Z'),
    updated_at    TEXT NOT NULL CHECK (updated_at GLOB '????-??-??T??:??:??.???Z'),
    tz_offset_min INTEGER CHECK (tz_offset_min BETWEEN -720 AND 840)
) STRICT;

CREATE INDEX entries_by_date ON entries (entry_date DESC, id DESC);

CREATE TABLE drafts (
    id         TEXT PRIMARY KEY,
    entry_id   TEXT REFERENCES entries (id) ON DELETE CASCADE,
    title      TEXT,
    content    TEXT NOT NULL,
    entry_date TEXT CHECK (entry_date IS NULL OR date(entry_date) IS entry_date),
    updated_at TEXT NOT NULL CHECK (updated_at GLOB '????-??-??T??:??:??.???Z')
) STRICT;

CREATE INDEX drafts_by_entry ON drafts (entry_id);

CREATE TABLE mood_logs (
    id            TEXT PRIMARY KEY,
    logged_at     TEXT NOT NULL CHECK (logged_at GLOB '????-??-??T??:??:??.???Z'),
    tz_offset_min INTEGER CHECK (tz_offset_min BETWEEN -720 AND 840),
    score         INTEGER NOT NULL CHECK (score BETWEEN 1 AND 5),
    emotions      TEXT CHECK (emotions IS NULL OR json_valid(emotions)),   -- JSON array
    energy        INTEGER,
    sleep_hours   REAL CHECK (sleep_hours IS NULL OR sleep_hours BETWEEN 0 AND 24),
    entry_id      TEXT REFERENCES entries (id) ON DELETE SET NULL,
    note          TEXT
) STRICT;

CREATE INDEX mood_logs_by_time ON mood_logs (logged_at DESC);
CREATE INDEX mood_logs_by_entry ON mood_logs (entry_id);

CREATE TABLE media (
    id            TEXT PRIMARY KEY,
    entry_id      TEXT REFERENCES entries (id) ON DELETE SET NULL,
    file_name     TEXT NOT NULL UNIQUE,                 -- random, no extension
    sha256        TEXT NOT NULL,
    phash         TEXT,
    taken_at      TEXT,
    lat           REAL CHECK (lat IS NULL OR lat BETWEEN -90 AND 90),
    lon           REAL CHECK (lon IS NULL OR lon BETWEEN -180 AND 180),
    wrapped_key   BLOB,
    caption       TEXT,
    caption_model TEXT
) STRICT;

CREATE INDEX media_by_entry ON media (entry_id);
CREATE INDEX media_by_sha256 ON media (sha256);

CREATE TABLE tags (
    entry_id TEXT NOT NULL REFERENCES entries (id) ON DELETE CASCADE,
    tag      TEXT NOT NULL,
    source   TEXT NOT NULL CHECK (source IN ('user', 'auto')),
    PRIMARY KEY (entry_id, tag)
) STRICT;

CREATE INDEX tags_by_tag ON tags (tag);

CREATE TABLE settings (
    key   TEXT PRIMARY KEY,
    value TEXT
) STRICT;

CREATE TABLE index_state (
    key   TEXT PRIMARY KEY,
    value TEXT
) STRICT;
