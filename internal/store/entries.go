package store

import (
	"context"
	"database/sql"
	"encoding/base64"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
)

var (
	ErrNotFound = errors.New("not found")
	// ErrConflict means the entry changed since the caller last read it.
	ErrConflict = errors.New("entry was changed by someone else")
)

// InvalidError describes bad input. Its text never contains the input itself.
type InvalidError string

func (e InvalidError) Error() string { return string(e) }

const (
	maxTitleBytes   = 1000
	maxContentBytes = 1 << 20
	DefaultPageSize = 50
	MaxPageSize     = 200
)

type Entry struct {
	ID          string `json:"id"`
	Title       string `json:"title"`
	Content     string `json:"content"`
	EntryDate   string `json:"entry_date"`
	CreatedAt   string `json:"created_at"`
	UpdatedAt   string `json:"updated_at"`
	TZOffsetMin *int   `json:"tz_offset_min"`
}

// Summary is an entry as shown in a list: the text is cut short.
type Summary struct {
	ID        string `json:"id"`
	Title     string `json:"title"`
	Snippet   string `json:"snippet"`
	EntryDate string `json:"entry_date"`
	CreatedAt string `json:"created_at"`
	UpdatedAt string `json:"updated_at"`
}

type NewEntry struct {
	ID          string // optional; must be a UUIDv7
	Title       string
	Content     string
	EntryDate   string // optional; defaults to today at TZOffsetMin
	TZOffsetMin *int
}

type EntryUpdate struct {
	Title     string
	Content   string
	EntryDate string
	// ExpectedUpdatedAt is the updated_at the caller last saw.
	ExpectedUpdatedAt string
}

const entryColumns = "id, title, content, entry_date, created_at, updated_at, tz_offset_min"

type scanner interface{ Scan(...any) error }

func scanEntry(row scanner) (Entry, error) {
	var e Entry
	var title sql.NullString
	var tz sql.NullInt64
	if err := row.Scan(&e.ID, &title, &e.Content, &e.EntryDate, &e.CreatedAt, &e.UpdatedAt, &tz); err != nil {
		return Entry{}, err
	}
	e.Title = title.String
	if tz.Valid {
		v := int(tz.Int64)
		e.TZOffsetMin = &v
	}
	return e, nil
}

func nullIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func validateText(title, content string) error {
	switch {
	case len(title) > maxTitleBytes:
		return InvalidError("title is too long")
	case len(content) > maxContentBytes:
		return InvalidError("content is too long")
	case !utf8.ValidString(title) || !utf8.ValidString(content):
		return InvalidError("text must be valid UTF-8")
	case strings.ContainsRune(title, 0) || strings.ContainsRune(content, 0):
		return InvalidError("text must not contain NUL characters")
	}
	return nil
}

func validateDate(s string) error {
	if t, err := time.Parse(time.DateOnly, s); err != nil || t.Format(time.DateOnly) != s {
		return InvalidError("entry_date must be a date in the form YYYY-MM-DD")
	}
	return nil
}

func validateOffset(tz *int) error {
	if tz != nil && (*tz < -720 || *tz > 840) {
		return InvalidError("tz_offset_min is out of range")
	}
	return nil
}

// validateID accepts only the canonical lowercase form of a UUIDv7.
func validateID(id string) error {
	u, err := uuid.Parse(id)
	if err != nil || u.String() != id || u.Version() != 7 || u.Variant() != uuid.RFC4122 {
		return InvalidError("id must be a lowercase UUIDv7")
	}
	return nil
}

// CreateEntry saves a new entry. If the caller supplies an id that already
// exists, nothing is written and the stored entry is returned with created
// false, so a retried request is harmless.
func (s *Store) CreateEntry(ctx context.Context, in NewEntry) (entry Entry, created bool, err error) {
	if err := validateText(in.Title, in.Content); err != nil {
		return Entry{}, false, err
	}
	if err := validateOffset(in.TZOffsetMin); err != nil {
		return Entry{}, false, err
	}
	now := s.now().UTC().Truncate(time.Millisecond)
	if in.EntryDate == "" {
		offset := 0
		if in.TZOffsetMin != nil {
			offset = *in.TZOffsetMin
		}
		in.EntryDate = now.Add(time.Duration(offset) * time.Minute).Format(time.DateOnly)
	}
	if err := validateDate(in.EntryDate); err != nil {
		return Entry{}, false, err
	}
	if in.ID == "" {
		u, err := uuid.NewV7()
		if err != nil {
			return Entry{}, false, err
		}
		in.ID = u.String()
	} else if err := validateID(in.ID); err != nil {
		return Entry{}, false, err
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Entry{}, false, err
	}
	defer tx.Rollback()
	entry, created, err = insertEntry(ctx, tx, in, now)
	if err != nil {
		return Entry{}, false, err
	}
	return entry, created, tx.Commit()
}

// insertEntry writes an entry whose fields are already validated, unless its
// id exists. Either way it returns the stored row.
func insertEntry(ctx context.Context, tx *sql.Tx, in NewEntry, now time.Time) (Entry, bool, error) {
	ts := formatTime(now)
	res, err := tx.ExecContext(ctx,
		`INSERT INTO entries (`+entryColumns+`) VALUES (?, ?, ?, ?, ?, ?, ?) ON CONFLICT (id) DO NOTHING`,
		in.ID, nullIfEmpty(in.Title), in.Content, in.EntryDate, ts, ts, in.TZOffsetMin)
	if err != nil {
		return Entry{}, false, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return Entry{}, false, err
	}
	entry, err := scanEntry(tx.QueryRowContext(ctx, `SELECT `+entryColumns+` FROM entries WHERE id = ?`, in.ID))
	return entry, n == 1, err
}

func (s *Store) GetEntry(ctx context.Context, id string) (Entry, error) {
	e, err := scanEntry(s.db.QueryRowContext(ctx, `SELECT `+entryColumns+` FROM entries WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return Entry{}, ErrNotFound
	}
	return e, err
}

// ListEntries returns entries newest date first. Pass the returned cursor to
// get the next page; it is empty after the last one. Paging is by position in
// (entry_date, id), so it stays correct while entries are added or removed.
func (s *Store) ListEntries(ctx context.Context, limit int, cursor string) (page []Summary, next string, err error) {
	if limit <= 0 {
		limit = DefaultPageSize
	}
	limit = min(limit, MaxPageSize)

	query := `SELECT id, title, substr(content, 1, 200), entry_date, created_at, updated_at FROM entries`
	var args []any
	if cursor != "" {
		date, id, err := decodeCursor(cursor)
		if err != nil {
			return nil, "", err
		}
		query += ` WHERE (entry_date, id) < (?, ?)`
		args = append(args, date, id)
	}
	query += ` ORDER BY entry_date DESC, id DESC LIMIT ?`
	args = append(args, limit+1)

	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, "", err
	}
	defer rows.Close()
	page = []Summary{}
	for rows.Next() {
		var e Summary
		var title sql.NullString
		if err := rows.Scan(&e.ID, &title, &e.Snippet, &e.EntryDate, &e.CreatedAt, &e.UpdatedAt); err != nil {
			return nil, "", err
		}
		e.Title = title.String
		page = append(page, e)
	}
	if err := rows.Err(); err != nil {
		return nil, "", err
	}
	if len(page) > limit {
		page = page[:limit]
		last := page[limit-1]
		next = encodeCursor(last.EntryDate, last.ID)
	}
	return page, next, nil
}

func encodeCursor(date, id string) string {
	return base64.RawURLEncoding.EncodeToString([]byte(date + "|" + id))
}

func decodeCursor(c string) (date, id string, err error) {
	raw, err := base64.RawURLEncoding.DecodeString(c)
	date, id, ok := strings.Cut(string(raw), "|")
	if err != nil || !ok || validateDate(date) != nil || validateID(id) != nil {
		return "", "", InvalidError("invalid cursor")
	}
	return date, id, nil
}

// UpdateEntry replaces an entry's title, content and date. It fails with
// ErrConflict unless ExpectedUpdatedAt is the stored value, so a save made
// from stale text can never overwrite a newer one.
func (s *Store) UpdateEntry(ctx context.Context, id string, in EntryUpdate) (Entry, error) {
	if err := validateText(in.Title, in.Content); err != nil {
		return Entry{}, err
	}
	if err := validateDate(in.EntryDate); err != nil {
		return Entry{}, err
	}
	if _, err := parseTime(in.ExpectedUpdatedAt); err != nil {
		return Entry{}, InvalidError("expected_updated_at must be the updated_at the entry was loaded with")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Entry{}, err
	}
	defer tx.Rollback()
	e, err := updateEntry(ctx, tx, id, in, s.now())
	if err != nil {
		return Entry{}, err
	}
	return e, tx.Commit()
}

// updateEntry is UpdateEntry for validated input, inside a transaction.
func updateEntry(ctx context.Context, tx *sql.Tx, id string, in EntryUpdate, now time.Time) (Entry, error) {
	expected, _ := parseTime(in.ExpectedUpdatedAt)
	// Strictly later than what the caller saw, even within the same millisecond.
	updated := now.UTC().Truncate(time.Millisecond)
	if !updated.After(expected) {
		updated = expected.Add(time.Millisecond)
	}
	res, err := tx.ExecContext(ctx,
		`UPDATE entries SET title = ?, content = ?, entry_date = ?, updated_at = ? WHERE id = ? AND updated_at = ?`,
		nullIfEmpty(in.Title), in.Content, in.EntryDate, formatTime(updated), id, in.ExpectedUpdatedAt)
	if err != nil {
		return Entry{}, err
	}
	if n, err := res.RowsAffected(); err != nil {
		return Entry{}, err
	} else if n == 0 {
		var one int
		err := tx.QueryRowContext(ctx, `SELECT 1 FROM entries WHERE id = ?`, id).Scan(&one)
		if errors.Is(err, sql.ErrNoRows) {
			return Entry{}, ErrNotFound
		} else if err != nil {
			return Entry{}, err
		}
		return Entry{}, ErrConflict
	}
	return scanEntry(tx.QueryRowContext(ctx, `SELECT `+entryColumns+` FROM entries WHERE id = ?`, id))
}

func (s *Store) DeleteEntry(ctx context.Context, id string) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM entries WHERE id = ?`, id)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n == 0 {
		return ErrNotFound
	}
	return nil
}
