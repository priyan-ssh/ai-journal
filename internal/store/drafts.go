package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

var (
	// ErrDraftTaken means another editor owns the draft. The caller may take
	// it over on purpose, with a newer sequence number.
	ErrDraftTaken = errors.New("the draft is being edited somewhere else")
	// ErrStale means a newer save of the same draft is already stored.
	ErrStale = errors.New("a newer save of this draft already exists")
	// ErrEntryGone means the entry a draft belongs to was deleted.
	ErrEntryGone = errors.New("the entry no longer exists")
)

const maxSeq = 1 << 53 // what a JavaScript number holds exactly

// Draft is unsaved text kept in the database, never in the browser.
//
// A draft is written by one editor at a time. Every autosave carries the
// editor's id and a number that only grows; the server keeps the highest
// number it has seen from the owner, so autosaves that arrive late are
// ignored and cannot bring back older text.
type Draft struct {
	ID          string  `json:"id"`
	EntryID     *string `json:"entry_id"` // the entry being edited; nil for a new one
	Title       string  `json:"title"`
	Content     string  `json:"content"`
	EntryDate   string  `json:"entry_date"`
	TZOffsetMin *int    `json:"tz_offset_min"`
	// BaseUpdatedAt is the entry's updated_at when the draft was started.
	BaseUpdatedAt *string `json:"base_updated_at"`
	EditorID      string  `json:"editor_id"`
	Seq           int64   `json:"seq"`
	UpdatedAt     string  `json:"updated_at"`
	// PhotoCount is how many photos hang on this draft; they are published, or discarded, with it.
	PhotoCount int `json:"photo_count"`
}

// DraftSummary is a draft as listed: the text is cut short.
type DraftSummary struct {
	ID         string  `json:"id"`
	EntryID    *string `json:"entry_id"`
	Title      string  `json:"title"`
	Snippet    string  `json:"snippet"`
	EntryDate  string  `json:"entry_date"`
	Seq        int64   `json:"seq"`
	UpdatedAt  string  `json:"updated_at"`
	PhotoCount int     `json:"photo_count"`
}

// DraftWrite is one autosave.
type DraftWrite struct {
	EntryID       string // empty for a new entry
	Title         string
	Content       string
	EntryDate     string
	TZOffsetMin   *int
	BaseUpdatedAt string // required with EntryID
	EditorID      string // a UUIDv7 chosen by the editor when it starts
	Seq           int64  // 1, 2, 3... per editor; must exceed the stored one
	// Takeover lets this editor replace another's draft, for the owner who
	// chose to continue it. The sequence number must still be newer.
	Takeover bool
}

const draftColumns = "id, entry_id, title, content, entry_date, tz_offset_min, base_updated_at, editor_id, seq, updated_at, (SELECT count(*) FROM media WHERE draft_id = drafts.id)"

func scanDraft(row scanner) (Draft, error) {
	var d Draft
	var entryID, title, base sql.NullString
	var date sql.NullString
	var tz sql.NullInt64
	if err := row.Scan(&d.ID, &entryID, &title, &d.Content, &date, &tz, &base, &d.EditorID, &d.Seq, &d.UpdatedAt, &d.PhotoCount); err != nil {
		return Draft{}, err
	}
	d.Title, d.EntryDate = title.String, date.String
	if entryID.Valid {
		d.EntryID = &entryID.String
	}
	if base.Valid {
		d.BaseUpdatedAt = &base.String
	}
	if tz.Valid {
		v := int(tz.Int64)
		d.TZOffsetMin = &v
	}
	return d, nil
}

func (w DraftWrite) validate(id string) error {
	if err := validateID(id); err != nil {
		return err
	}
	if err := validateID(w.EditorID); err != nil {
		return InvalidError("editor_id must be a lowercase UUIDv7")
	}
	if w.Seq < 1 || w.Seq > maxSeq {
		return InvalidError("seq must be a positive whole number")
	}
	if err := validateText(w.Title, w.Content); err != nil {
		return err
	}
	if err := validateDate(w.EntryDate); err != nil {
		return err
	}
	if err := validateOffset(w.TZOffsetMin); err != nil {
		return err
	}
	switch {
	case w.EntryID == "" && w.BaseUpdatedAt != "":
		return InvalidError("base_updated_at belongs to a draft of an existing entry")
	case w.EntryID != "":
		if err := validateID(w.EntryID); err != nil {
			return InvalidError("entry_id must be a lowercase UUIDv7")
		}
		if _, err := parseTime(w.BaseUpdatedAt); err != nil {
			return InvalidError("base_updated_at must be the updated_at the entry was loaded with")
		}
	}
	return nil
}

// PutDraft saves or replaces a draft. It is safe to repeat: the same request
// twice stores it once. applied is false when a newer save from the same
// editor is already stored; the stored draft is returned either way.
func (s *Store) PutDraft(ctx context.Context, id string, w DraftWrite) (d Draft, applied bool, err error) {
	if err := w.validate(id); err != nil {
		return Draft{}, false, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Draft{}, false, err
	}
	defer tx.Rollback()
	d, applied, err = putDraft(ctx, tx, id, w, s.now())
	if err != nil {
		return Draft{}, false, err
	}
	return d, applied, tx.Commit()
}

func putDraft(ctx context.Context, tx *sql.Tx, id string, w DraftWrite, now time.Time) (Draft, bool, error) {
	if w.EntryID != "" {
		var one int
		err := tx.QueryRowContext(ctx, `SELECT 1 FROM entries WHERE id = ?`, w.EntryID).Scan(&one)
		if errors.Is(err, sql.ErrNoRows) {
			return Draft{}, false, ErrEntryGone
		} else if err != nil {
			return Draft{}, false, err
		}
	}
	res, err := tx.ExecContext(ctx,
		`INSERT INTO drafts (id, entry_id, title, content, entry_date, tz_offset_min, base_updated_at, editor_id, seq, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT (id) DO UPDATE SET
		   entry_id = excluded.entry_id, title = excluded.title, content = excluded.content,
		   entry_date = excluded.entry_date, tz_offset_min = excluded.tz_offset_min,
		   base_updated_at = excluded.base_updated_at, editor_id = excluded.editor_id,
		   seq = excluded.seq, updated_at = excluded.updated_at
		 WHERE excluded.seq > drafts.seq AND (drafts.editor_id = excluded.editor_id OR ?)`,
		id, nullIfEmpty(w.EntryID), nullIfEmpty(w.Title), w.Content, w.EntryDate, w.TZOffsetMin,
		nullIfEmpty(w.BaseUpdatedAt), w.EditorID, w.Seq, formatTime(now.UTC().Truncate(time.Millisecond)), w.Takeover)
	if err != nil {
		return Draft{}, false, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return Draft{}, false, err
	}
	d, err := scanDraft(tx.QueryRowContext(ctx, `SELECT `+draftColumns+` FROM drafts WHERE id = ?`, id))
	if err != nil {
		return Draft{}, false, err
	}
	if n == 1 {
		return d, true, nil
	}
	// Not written: someone else's draft, or an older number from the owner.
	if d.EditorID != w.EditorID {
		return d, false, ErrDraftTaken
	}
	if w.Takeover && w.Seq <= d.Seq {
		return d, false, ErrDraftTaken
	}
	// The same request again, after a response was lost, is a success.
	same := w.Seq == d.Seq && w.Content == d.Content && w.Title == d.Title && w.EntryDate == d.EntryDate
	return d, same, nil
}

func (s *Store) GetDraft(ctx context.Context, id string) (Draft, error) {
	d, err := scanDraft(s.db.QueryRowContext(ctx, `SELECT `+draftColumns+` FROM drafts WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return Draft{}, ErrNotFound
	}
	return d, err
}

// ListDrafts returns every draft, newest first. There are few: a draft exists
// only between typing and saving.
func (s *Store) ListDrafts(ctx context.Context) ([]DraftSummary, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, entry_id, title, substr(content, 1, 200), entry_date, seq, updated_at,
		        (SELECT count(*) FROM media WHERE draft_id = drafts.id)
		 FROM drafts ORDER BY updated_at DESC, id DESC LIMIT 500`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	list := []DraftSummary{}
	for rows.Next() {
		var d DraftSummary
		var entryID, title, date sql.NullString
		if err := rows.Scan(&d.ID, &entryID, &title, &d.Snippet, &date, &d.Seq, &d.UpdatedAt, &d.PhotoCount); err != nil {
			return nil, err
		}
		d.Title, d.EntryDate = title.String, date.String
		if entryID.Valid {
			d.EntryID = &entryID.String
		}
		list = append(list, d)
	}
	return list, rows.Err()
}

// DeleteDraft deletes a draft. A draft that has photos is refused with
// ErrDraftHasPhotos: use DiscardDraft once the owner has agreed to lose them.
func (s *Store) DeleteDraft(ctx context.Context, id string) error {
	return s.deleteDraft(ctx, id, false)
}

// DiscardDraft deletes a draft together with its photos' rows. Their files are
// listed for removal (see PendingRemovals) in the same transaction.
func (s *Store) DiscardDraft(ctx context.Context, id string) error {
	return s.deleteDraft(ctx, id, true)
}

func (s *Store) deleteDraft(ctx context.Context, id string, withPhotos bool) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var photos int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM media WHERE draft_id = ?`, id).Scan(&photos); err != nil {
		return err
	}
	if photos > 0 {
		if !withPhotos {
			return ErrDraftHasPhotos
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM media WHERE draft_id = ?`, id); err != nil {
			return err
		}
	}
	res, err := tx.ExecContext(ctx, `DELETE FROM drafts WHERE id = ?`, id)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n == 0 {
		return ErrNotFound
	}
	return tx.Commit()
}

// Publish is a draft turned into an entry.
type Publish struct {
	DraftWrite
	// NewEntryID is the id of the entry to create, chosen by the client so
	// that a retry finds the entry it already made. Used when EntryID is empty.
	NewEntryID string
}

// PublishDraft saves the text as an entry and deletes the draft in one
// transaction, so a crash leaves either the draft or the entry and the draft
// never lingers after the entry has the text. The text comes with the request,
// not from the stored draft, so one request is the whole save.
//
// With EntryID the entry is updated, but only if it still has the updated_at
// the draft started from. Without, NewEntryID is created. If that did not
// work, the text is kept as the draft and ErrConflict is returned: nothing is
// lost and nothing is overwritten.
//
// A repeated request is harmless. If the entry already holds exactly this
// text, because the first request worked and its response was lost, that
// counts as success.
func (s *Store) PublishDraft(ctx context.Context, id string, p Publish) (e Entry, created bool, err error) {
	if err := p.DraftWrite.validate(id); err != nil {
		return Entry{}, false, err
	}
	if p.EntryID == "" {
		if err := validateID(p.NewEntryID); err != nil {
			return Entry{}, false, InvalidError("new_entry_id must be a lowercase UUIDv7")
		}
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Entry{}, false, err
	}
	defer tx.Rollback()
	now := s.now()

	// Keep the text first, so that a refusal below still leaves it stored.
	if _, applied, err := putDraft(ctx, tx, id, p.DraftWrite, now); err != nil {
		return Entry{}, false, err
	} else if !applied {
		return Entry{}, false, ErrStale
	}

	if p.EntryID != "" {
		e, err = updateOrAdopt(ctx, tx, p, now)
	} else {
		e, created, err = insertEntry(ctx, tx, NewEntry{
			ID: p.NewEntryID, Title: p.Title, Content: p.Content, EntryDate: p.EntryDate, TZOffsetMin: p.TZOffsetMin,
		}, now.UTC().Truncate(time.Millisecond))
		if err == nil && !created && !sameText(e, p.DraftWrite) {
			err = ErrConflict
		}
	}
	if errors.Is(err, ErrConflict) {
		return Entry{}, false, errors.Join(ErrConflict, tx.Commit()) // keep the draft
	}
	if err != nil {
		return Entry{}, false, err
	}
	// The photos go with the text, in this same transaction: after a crash they
	// are on the entry, or still on the draft, never on neither.
	if _, err := tx.ExecContext(ctx, `UPDATE media SET entry_id = ?, draft_id = NULL WHERE draft_id = ?`, e.ID, id); err != nil {
		return Entry{}, false, err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM drafts WHERE id = ?`, id); err != nil {
		return Entry{}, false, err
	}
	return e, created, tx.Commit()
}

func sameText(e Entry, w DraftWrite) bool {
	return e.Title == w.Title && e.Content == w.Content && e.EntryDate == w.EntryDate
}

// updateOrAdopt updates the entry the draft started from. If the entry is no
// longer at that version but already holds this exact text, an earlier try of
// this same request worked, and it is returned as is.
func updateOrAdopt(ctx context.Context, tx *sql.Tx, p Publish, now time.Time) (Entry, error) {
	e, err := updateEntry(ctx, tx, p.EntryID, EntryUpdate{
		Title: p.Title, Content: p.Content, EntryDate: p.EntryDate, ExpectedUpdatedAt: p.BaseUpdatedAt,
	}, now)
	if !errors.Is(err, ErrConflict) {
		return e, err
	}
	cur, gerr := scanEntry(tx.QueryRowContext(ctx, `SELECT `+entryColumns+` FROM entries WHERE id = ?`, p.EntryID))
	if gerr != nil {
		return Entry{}, gerr
	}
	if sameText(cur, p.DraftWrite) {
		return cur, nil
	}
	return Entry{}, ErrConflict
}
