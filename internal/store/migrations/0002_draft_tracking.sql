-- Drafts become safe to autosave from several tabs and after a restart.
--
-- seq and editor_id order autosaves: the server keeps only the newest one from
-- the editor that owns the draft, so a slow request cannot bring back older
-- text, and a second tab cannot overwrite the first without saying so.
-- base_updated_at is the updated_at of the entry when the draft was started,
-- so a draft restored after a crash can still tell that the entry has changed.
ALTER TABLE drafts ADD COLUMN tz_offset_min INTEGER CHECK (tz_offset_min BETWEEN -720 AND 840);
ALTER TABLE drafts ADD COLUMN base_updated_at TEXT
    CHECK (base_updated_at IS NULL OR base_updated_at GLOB '????-??-??T??:??:??.???Z');
ALTER TABLE drafts ADD COLUMN editor_id TEXT NOT NULL DEFAULT '';
ALTER TABLE drafts ADD COLUMN seq INTEGER NOT NULL DEFAULT 0 CHECK (seq >= 0);

CREATE INDEX drafts_by_time ON drafts (updated_at DESC);
