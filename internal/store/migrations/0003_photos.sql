-- Photos (milestone 1.4). The media table of 0001 was never written to, so it
-- is replaced, which is the only way to change its foreign keys. The guard
-- stops the migration, and changes nothing, if a row was ever added.
CREATE TABLE media_guard (rows_in_old_table INTEGER NOT NULL CHECK (rows_in_old_table = 0)) STRICT;
INSERT INTO media_guard SELECT count(*) FROM media;
DROP TABLE media_guard;
DROP TABLE media;

-- A photo belongs to an entry, or, while a new entry is still a draft, to that
-- draft. Publishing moves it to the entry in the same transaction that
-- deletes the draft. Deleting an entry deletes its photos' rows (and the
-- trigger below lists their files for removal). A draft that still has photos
-- cannot be deleted by accident: the foreign key refuses.
--
-- Each photo has three files: the cleaned original (media/), a screen-sized
-- JPEG and a thumbnail (thumbs/). Every file has its own name, size, SHA-256 of
-- its plain content and, in an encrypted journal, its own wrapped key.
-- taken_at is UTC when taken_tz_offset_min is set; otherwise it is the camera's
-- wall-clock time, written as if it were UTC.
CREATE TABLE media (
    id                  TEXT PRIMARY KEY CHECK (length(id) = 36),
    entry_id            TEXT REFERENCES entries (id) ON DELETE CASCADE,
    draft_id            TEXT REFERENCES drafts (id) ON DELETE RESTRICT,
    mime                TEXT NOT NULL CHECK (mime IN ('image/jpeg', 'image/png', 'image/webp')),
    width               INTEGER NOT NULL CHECK (width > 0),
    height              INTEGER NOT NULL CHECK (height > 0),
    file_name           TEXT NOT NULL UNIQUE CHECK (length(file_name) = 32 AND file_name NOT GLOB '*[^0-9a-f]*'),
    size                INTEGER NOT NULL CHECK (size >= 0),
    sha256              TEXT NOT NULL CHECK (length(sha256) = 64),
    wrapped_key         BLOB,
    screen_name         TEXT NOT NULL UNIQUE CHECK (length(screen_name) = 32 AND screen_name NOT GLOB '*[^0-9a-f]*'),
    screen_size         INTEGER NOT NULL CHECK (screen_size >= 0),
    screen_sha256       TEXT NOT NULL CHECK (length(screen_sha256) = 64),
    screen_key          BLOB,
    thumb_name          TEXT NOT NULL UNIQUE CHECK (length(thumb_name) = 32 AND thumb_name NOT GLOB '*[^0-9a-f]*'),
    thumb_size          INTEGER NOT NULL CHECK (thumb_size >= 0),
    thumb_sha256        TEXT NOT NULL CHECK (length(thumb_sha256) = 64),
    thumb_key           BLOB,
    phash               TEXT CHECK (phash IS NULL OR length(phash) = 16),
    taken_at            TEXT CHECK (taken_at IS NULL OR taken_at GLOB '????-??-??T??:??:??.???Z'),
    taken_tz_offset_min INTEGER CHECK (taken_tz_offset_min BETWEEN -840 AND 840),
    lat                 REAL CHECK (lat IS NULL OR lat BETWEEN -90 AND 90),
    lon                 REAL CHECK (lon IS NULL OR lon BETWEEN -180 AND 180),
    caption             TEXT,
    caption_model       TEXT,
    created_at          TEXT NOT NULL CHECK (created_at GLOB '????-??-??T??:??:??.???Z'),
    CHECK ((entry_id IS NULL) <> (draft_id IS NULL)),
    CHECK ((lat IS NULL) = (lon IS NULL)),
    CHECK ((wrapped_key IS NULL) = (screen_key IS NULL) AND (wrapped_key IS NULL) = (thumb_key IS NULL))
) STRICT;

CREATE INDEX media_by_entry ON media (entry_id, created_at, id);
CREATE INDEX media_by_draft ON media (draft_id, created_at, id);
CREATE INDEX media_by_sha256 ON media (sha256);

-- Files to delete from disk. Those of a deleted photo are added by the trigger,
-- in the same transaction as the deletion. Those of an upload are added before
-- they are written, and taken off in the transaction that adds the photo. So a
-- crash at any point cannot leave a file that nothing remembers.
CREATE TABLE media_gc (
    seq  INTEGER PRIMARY KEY AUTOINCREMENT,
    dir  TEXT NOT NULL CHECK (dir IN ('media', 'thumbs')),
    name TEXT NOT NULL
) STRICT;

CREATE TRIGGER media_files_to_remove AFTER DELETE ON media
BEGIN
    INSERT INTO media_gc (dir, name) VALUES
        ('media', old.file_name), ('thumbs', old.screen_name), ('thumbs', old.thumb_name);
END;
