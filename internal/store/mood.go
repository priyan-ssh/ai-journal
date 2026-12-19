package store

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"math"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"
)

const (
	maxEmotions     = 12
	maxEmotionRunes = 32
	maxNoteBytes    = 10_000
)

// Mood is one check-in.
type Mood struct {
	ID          string   `json:"id"`
	LoggedAt    string   `json:"logged_at"`
	TZOffsetMin *int     `json:"tz_offset_min"`
	Score       int      `json:"score"` // 1 (low) to 5 (high)
	Emotions    []string `json:"emotions"`
	Energy      *int     `json:"energy"`      // 1 to 5
	SleepHours  *float64 `json:"sleep_hours"` // 0 to 24
	EntryID     *string  `json:"entry_id"`    // the entry it is linked to, if any
	Note        string   `json:"note"`
}

// MoodInput is what a caller sends. LoggedAt defaults to now.
type MoodInput struct {
	ID          string   `json:"id"` // optional on create: a UUIDv7
	LoggedAt    string   `json:"logged_at"`
	TZOffsetMin *int     `json:"tz_offset_min"`
	Score       int      `json:"score"`
	Emotions    []string `json:"emotions"`
	Energy      *int     `json:"energy"`
	SleepHours  *float64 `json:"sleep_hours"`
	EntryID     string   `json:"entry_id"`
	Note        string   `json:"note"`
}

const moodColumns = "id, logged_at, tz_offset_min, score, emotions, energy, sleep_hours, entry_id, note"

func scanMood(row scanner) (Mood, error) {
	var m Mood
	var tz, energy sql.NullInt64
	var emotions, entryID, note sql.NullString
	var sleep sql.NullFloat64
	if err := row.Scan(&m.ID, &m.LoggedAt, &tz, &m.Score, &emotions, &energy, &sleep, &entryID, &note); err != nil {
		return Mood{}, err
	}
	m.Emotions = []string{}
	if emotions.Valid {
		if err := json.Unmarshal([]byte(emotions.String), &m.Emotions); err != nil {
			return Mood{}, errors.New("stored emotions are not a list of text")
		}
	}
	m.Note = note.String
	if tz.Valid {
		v := int(tz.Int64)
		m.TZOffsetMin = &v
	}
	if energy.Valid {
		v := int(energy.Int64)
		m.Energy = &v
	}
	if sleep.Valid {
		m.SleepHours = &sleep.Float64
	}
	if entryID.Valid {
		m.EntryID = &entryID.String
	}
	return m, nil
}

// validate checks the input and returns the emotions as stored JSON.
func (in *MoodInput) validate() (emotionsJSON string, err error) {
	if in.Score < 1 || in.Score > 5 {
		return "", InvalidError("score must be from 1 to 5")
	}
	// The column has no CHECK for energy, so it is enforced here.
	if in.Energy != nil && (*in.Energy < 1 || *in.Energy > 5) {
		return "", InvalidError("energy must be from 1 to 5")
	}
	if in.SleepHours != nil && !(*in.SleepHours >= 0 && *in.SleepHours <= 24 && !math.IsNaN(*in.SleepHours)) {
		return "", InvalidError("sleep_hours must be from 0 to 24")
	}
	if err := validateOffset(in.TZOffsetMin); err != nil {
		return "", err
	}
	if len(in.Note) > maxNoteBytes {
		return "", InvalidError("note is too long")
	}
	if !utf8.ValidString(in.Note) || strings.ContainsRune(in.Note, 0) {
		return "", InvalidError("note must be valid UTF-8 without NUL characters")
	}
	if in.EntryID != "" {
		if err := validateID(in.EntryID); err != nil {
			return "", InvalidError("entry_id must be a lowercase UUIDv7")
		}
	}
	if in.LoggedAt != "" {
		if _, err := parseTime(in.LoggedAt); err != nil {
			return "", InvalidError("logged_at must be a UTC time like 2026-12-19T10:30:00.000Z")
		}
	}
	if len(in.Emotions) > maxEmotions {
		return "", InvalidError("too many emotions")
	}
	seen := map[string]bool{}
	list := make([]string, 0, len(in.Emotions))
	for _, e := range in.Emotions {
		e = strings.TrimSpace(e)
		switch {
		case e == "" || utf8.RuneCountInString(e) > maxEmotionRunes || !utf8.ValidString(e):
			return "", InvalidError("each emotion must be 1 to 32 characters")
		case strings.IndexFunc(e, unicode.IsControl) >= 0:
			return "", InvalidError("emotions must not contain control characters")
		case seen[strings.ToLower(e)]:
			return "", InvalidError("emotions must not repeat")
		}
		seen[strings.ToLower(e)] = true
		list = append(list, e)
	}
	in.Emotions = list
	b, err := json.Marshal(list)
	return string(b), err
}

// checkEntry fails with an InvalidError if the linked entry does not exist.
func checkEntry(ctx context.Context, tx *sql.Tx, id string) error {
	if id == "" {
		return nil
	}
	var one int
	err := tx.QueryRowContext(ctx, `SELECT 1 FROM entries WHERE id = ?`, id).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return InvalidError("entry_id refers to an entry that does not exist")
	}
	return err
}

// CreateMood saves a check-in. If the id already exists nothing is written and
// the stored mood is returned with created false, so a retry is harmless.
func (s *Store) CreateMood(ctx context.Context, in MoodInput) (m Mood, created bool, err error) {
	emotions, err := in.validate()
	if err != nil {
		return Mood{}, false, err
	}
	if in.ID == "" {
		u, err := uuid.NewV7()
		if err != nil {
			return Mood{}, false, err
		}
		in.ID = u.String()
	} else if err := validateID(in.ID); err != nil {
		return Mood{}, false, err
	}
	if in.LoggedAt == "" {
		in.LoggedAt = formatTime(s.now())
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Mood{}, false, err
	}
	defer tx.Rollback()
	if err := checkEntry(ctx, tx, in.EntryID); err != nil {
		return Mood{}, false, err
	}
	res, err := tx.ExecContext(ctx,
		`INSERT INTO mood_logs (`+moodColumns+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?) ON CONFLICT (id) DO NOTHING`,
		in.ID, in.LoggedAt, in.TZOffsetMin, in.Score, emotions, in.Energy, in.SleepHours,
		nullIfEmpty(in.EntryID), nullIfEmpty(in.Note))
	if err != nil {
		return Mood{}, false, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return Mood{}, false, err
	}
	m, err = scanMood(tx.QueryRowContext(ctx, `SELECT `+moodColumns+` FROM mood_logs WHERE id = ?`, in.ID))
	if err != nil {
		return Mood{}, false, err
	}
	return m, n == 1, tx.Commit()
}

func (s *Store) GetMood(ctx context.Context, id string) (Mood, error) {
	m, err := scanMood(s.db.QueryRowContext(ctx, `SELECT `+moodColumns+` FROM mood_logs WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return Mood{}, ErrNotFound
	}
	return m, err
}

// UpdateMood replaces a check-in. The last write wins: a mood has no version
// to compare, because it is a few taps and not text worth a conflict screen.
// The id and, unless the input names a new one, the time are kept.
func (s *Store) UpdateMood(ctx context.Context, id string, in MoodInput) (Mood, error) {
	emotions, err := in.validate()
	if err != nil {
		return Mood{}, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Mood{}, err
	}
	defer tx.Rollback()
	if err := checkEntry(ctx, tx, in.EntryID); err != nil {
		return Mood{}, err
	}
	res, err := tx.ExecContext(ctx,
		`UPDATE mood_logs SET logged_at = COALESCE(?, logged_at), tz_offset_min = ?, score = ?, emotions = ?,
		   energy = ?, sleep_hours = ?, entry_id = ?, note = ? WHERE id = ?`,
		nullIfEmpty(in.LoggedAt), in.TZOffsetMin, in.Score, emotions, in.Energy, in.SleepHours,
		nullIfEmpty(in.EntryID), nullIfEmpty(in.Note), id)
	if err != nil {
		return Mood{}, err
	}
	if n, err := res.RowsAffected(); err != nil {
		return Mood{}, err
	} else if n == 0 {
		return Mood{}, ErrNotFound
	}
	m, err := scanMood(tx.QueryRowContext(ctx, `SELECT `+moodColumns+` FROM mood_logs WHERE id = ?`, id))
	if err != nil {
		return Mood{}, err
	}
	return m, tx.Commit()
}

func (s *Store) DeleteMood(ctx context.Context, id string) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM mood_logs WHERE id = ?`, id)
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

// ListMoods returns check-ins newest first, optionally only those linked to
// one entry. Paging is by position in (logged_at, id).
func (s *Store) ListMoods(ctx context.Context, limit int, cursor, entryID string) (page []Mood, next string, err error) {
	if limit <= 0 {
		limit = DefaultPageSize
	}
	limit = min(limit, MaxPageSize)
	var where []string
	var args []any
	if entryID != "" {
		if err := validateID(entryID); err != nil {
			return nil, "", InvalidError("entry_id must be a lowercase UUIDv7")
		}
		where = append(where, "entry_id = ?")
		args = append(args, entryID)
	}
	if cursor != "" {
		at, id, err := decodeMoodCursor(cursor)
		if err != nil {
			return nil, "", err
		}
		where = append(where, "(logged_at, id) < (?, ?)")
		args = append(args, at, id)
	}
	query := `SELECT ` + moodColumns + ` FROM mood_logs`
	if len(where) > 0 {
		query += ` WHERE ` + strings.Join(where, " AND ")
	}
	query += ` ORDER BY logged_at DESC, id DESC LIMIT ?`
	args = append(args, limit+1)

	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, "", err
	}
	defer rows.Close()
	page = []Mood{}
	for rows.Next() {
		m, err := scanMood(rows)
		if err != nil {
			return nil, "", err
		}
		page = append(page, m)
	}
	if err := rows.Err(); err != nil {
		return nil, "", err
	}
	if len(page) > limit {
		page = page[:limit]
		last := page[limit-1]
		next = encodeCursor(last.LoggedAt, last.ID)
	}
	return page, next, nil
}

func decodeMoodCursor(c string) (at, id string, err error) {
	raw, derr := base64.RawURLEncoding.DecodeString(c)
	at, id, ok := strings.Cut(string(raw), "|")
	if derr != nil || !ok || validateID(id) != nil {
		return "", "", InvalidError("invalid cursor")
	}
	if _, err := parseTime(at); err != nil {
		return "", "", InvalidError("invalid cursor")
	}
	return at, id, nil
}
