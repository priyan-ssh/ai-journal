package store

import (
	"context"
	"database/sql"
	"errors"

	"github.com/priyan-ssh/ai-journal/internal/media"
)

var (
	// ErrDraftHasPhotos means a draft cannot be deleted without its photos; the caller must say so.
	ErrDraftHasPhotos = errors.New("the draft has photos")
	// ErrDraftGone means the draft a photo was to be attached to does not exist (any more).
	ErrDraftGone = errors.New("the draft no longer exists")
)

// Media is a stored photo. The location is not part of it on purpose: it is
// kept for later use and only its existence is shown.
type Media struct {
	ID       string
	EntryID  *string
	DraftID  *string
	Mime     string
	Width    int
	Height   int
	Original media.Ref
	Screen   media.Ref
	Thumb    media.Ref
	PHash    string
	// TakenAt is UTC when TakenOffsetMin is set, else the camera's wall-clock time as if UTC.
	TakenAt        *string
	TakenOffsetMin *int
	HasLocation    bool
	CreatedAt      string
}

// NewMedia is a photo to add. Exactly one of EntryID and DraftID is set.
type NewMedia struct {
	Media
	Lat, Lon *float64
}

const mediaColumns = `id, entry_id, draft_id, mime, width, height,
	file_name, size, sha256, wrapped_key, screen_name, screen_size, screen_sha256, screen_key,
	thumb_name, thumb_size, thumb_sha256, thumb_key, phash, taken_at, taken_tz_offset_min, lat IS NOT NULL, created_at`

func scanMedia(row scanner) (Media, error) {
	var m Media
	var entry, draft, phash, taken sql.NullString
	var tz sql.NullInt64
	if err := row.Scan(&m.ID, &entry, &draft, &m.Mime, &m.Width, &m.Height,
		&m.Original.Name, &m.Original.Size, &m.Original.SHA256, &m.Original.Key,
		&m.Screen.Name, &m.Screen.Size, &m.Screen.SHA256, &m.Screen.Key,
		&m.Thumb.Name, &m.Thumb.Size, &m.Thumb.SHA256, &m.Thumb.Key,
		&phash, &taken, &tz, &m.HasLocation, &m.CreatedAt); err != nil {
		return Media{}, err
	}
	if entry.Valid {
		m.EntryID = &entry.String
	}
	if draft.Valid {
		m.DraftID = &draft.String
	}
	m.PHash = phash.String
	if taken.Valid {
		m.TakenAt = &taken.String
	}
	if tz.Valid {
		v := int(tz.Int64)
		m.TakenOffsetMin = &v
	}
	return m, nil
}

// AddMedia records a photo whose files are already on disk. It fails with
// ErrEntryGone or ErrDraftGone if what the photo hangs on has gone, and the
// caller then removes the files.
func (s *Store) AddMedia(ctx context.Context, in NewMedia) (Media, error) {
	if err := validateID(in.ID); err != nil {
		return Media{}, err
	}
	if (in.EntryID == nil) == (in.DraftID == nil) {
		return Media{}, InvalidError("a photo belongs to an entry or to a draft")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Media{}, err
	}
	defer tx.Rollback()
	if in.EntryID != nil {
		var one int
		err = tx.QueryRowContext(ctx, `SELECT 1 FROM entries WHERE id = ?`, *in.EntryID).Scan(&one)
		if errors.Is(err, sql.ErrNoRows) {
			return Media{}, ErrEntryGone
		}
	} else {
		var of sql.NullString
		err = tx.QueryRowContext(ctx, `SELECT entry_id FROM drafts WHERE id = ?`, *in.DraftID).Scan(&of)
		if errors.Is(err, sql.ErrNoRows) {
			return Media{}, ErrDraftGone
		}
		if err == nil && of.Valid {
			return Media{}, InvalidError("photos of an edited entry belong on the entry, not on its draft")
		}
	}
	if err != nil {
		return Media{}, err
	}
	// The files have an owner now: take them off the list of files to remove.
	if _, err := tx.ExecContext(ctx, `DELETE FROM media_gc WHERE name IN (?, ?, ?)`, in.Original.Name, in.Screen.Name, in.Thumb.Name); err != nil {
		return Media{}, err
	}
	created := formatTime(s.now())
	_, err = tx.ExecContext(ctx, `INSERT INTO media (`+mediaWriteColumns+`) VALUES (?,?,?,?,?,?, ?,?,?,?, ?,?,?,?, ?,?,?,?, ?,?,?,?,?, ?)`,
		in.ID, in.EntryID, in.DraftID, in.Mime, in.Width, in.Height,
		in.Original.Name, in.Original.Size, in.Original.SHA256, in.Original.Key,
		in.Screen.Name, in.Screen.Size, in.Screen.SHA256, in.Screen.Key,
		in.Thumb.Name, in.Thumb.Size, in.Thumb.SHA256, in.Thumb.Key,
		nullIfEmpty(in.PHash), in.TakenAt, in.TakenOffsetMin, in.Lat, in.Lon, created)
	if err != nil {
		return Media{}, err
	}
	m, err := scanMedia(tx.QueryRowContext(ctx, `SELECT `+mediaColumns+` FROM media WHERE id = ?`, in.ID))
	if err != nil {
		return Media{}, err
	}
	return m, tx.Commit()
}

const mediaWriteColumns = `id, entry_id, draft_id, mime, width, height,
	file_name, size, sha256, wrapped_key, screen_name, screen_size, screen_sha256, screen_key,
	thumb_name, thumb_size, thumb_sha256, thumb_key, phash, taken_at, taken_tz_offset_min, lat, lon, created_at`

func (s *Store) GetMedia(ctx context.Context, id string) (Media, error) {
	m, err := scanMedia(s.db.QueryRowContext(ctx, `SELECT `+mediaColumns+` FROM media WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return Media{}, ErrNotFound
	}
	return m, err
}

// MediaOf is where a list of photos is read from: one of the two is set.
type MediaOf struct{ EntryID, DraftID string }

// ListMedia returns the photos of an entry or of a draft, in the order they were added.
func (s *Store) ListMedia(ctx context.Context, of MediaOf) ([]Media, error) {
	col, id := "entry_id", of.EntryID
	if of.DraftID != "" {
		col, id = "draft_id", of.DraftID
	}
	rows, err := s.db.QueryContext(ctx, `SELECT `+mediaColumns+` FROM media WHERE `+col+` = ? ORDER BY created_at, id`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	list := []Media{}
	for rows.Next() {
		m, err := scanMedia(rows)
		if err != nil {
			return nil, err
		}
		list = append(list, m)
	}
	return list, rows.Err()
}

// DeleteMedia removes a photo's row. Its files are listed for removal by a
// trigger in the same transaction; see PendingRemovals.
func (s *Store) DeleteMedia(ctx context.Context, id string) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM media WHERE id = ?`, id)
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

// ClearLocation forgets where a photo was taken.
func (s *Store) ClearLocation(ctx context.Context, id string) error {
	res, err := s.db.ExecContext(ctx, `UPDATE media SET lat = NULL, lon = NULL WHERE id = ?`, id)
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

// Duplicate is a photo already in the journal that looks like a new one.
type Duplicate struct {
	ID      string
	EntryID *string
	DraftID *string
	Exact   bool
}

// FindDuplicates lists photos with the same content (exact) or a perceptual
// hash within maxDistance bits (near). It only looks; what to do is the owner's call.
func (s *Store) FindDuplicates(ctx context.Context, sha string, phash uint64, maxDistance int) ([]Duplicate, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, entry_id, draft_id, sha256 = ?, phash FROM media ORDER BY created_at, id`, sha)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Duplicate
	for rows.Next() {
		var d Duplicate
		var entry, draft, ph sql.NullString
		if err := rows.Scan(&d.ID, &entry, &draft, &d.Exact, &ph); err != nil {
			return nil, err
		}
		if entry.Valid {
			d.EntryID = &entry.String
		}
		if draft.Valid {
			d.DraftID = &draft.String
		}
		if d.Exact {
			out = append(out, d)
		} else if h, ok := media.ParseHash(ph.String); ok && media.Distance(h, phash) <= maxDistance {
			out = append(out, d)
		}
	}
	return out, rows.Err()
}

// MediaFiles lists the file names every photo refers to.
func (s *Store) MediaFiles(ctx context.Context) (map[string]struct{}, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT file_name, screen_name, thumb_name FROM media`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	names := map[string]struct{}{}
	for rows.Next() {
		var a, b, c string
		if err := rows.Scan(&a, &b, &c); err != nil {
			return nil, err
		}
		names[a], names[b], names[c] = struct{}{}, struct{}{}, struct{}{}
	}
	return names, rows.Err()
}

// Removal is a file to delete from disk because its photo is gone.
type Removal struct {
	Seq int64
	media.NameRef
}

// PendingRemovals returns files of deleted photos that are still on disk, oldest first.
func (s *Store) PendingRemovals(ctx context.Context, limit int) ([]Removal, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT seq, dir, name FROM media_gc ORDER BY seq LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Removal
	for rows.Next() {
		var r Removal
		if err := rows.Scan(&r.Seq, &r.Dir, &r.Name); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// ForgetRemovals records that these files are gone from disk.
func (s *Store) ForgetRemovals(ctx context.Context, seqs []int64) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, q := range seqs {
		if _, err := tx.ExecContext(ctx, `DELETE FROM media_gc WHERE seq = ?`, q); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// ReserveFiles lists files for removal before they are written. AddMedia takes
// them off the list. If the upload never gets that far, because of a crash or
// a lock, the list is what remembers them.
func (s *Store) ReserveFiles(ctx context.Context, files []media.NameRef) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, f := range files {
		if _, err := tx.ExecContext(ctx, `INSERT INTO media_gc (dir, name) VALUES (?, ?)`, f.Dir, f.Name); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// FileInUse reports whether a photo refers to this file.
func (s *Store) FileInUse(ctx context.Context, name string) (used bool, err error) {
	err = s.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM media WHERE file_name = ?1 OR screen_name = ?1 OR thumb_name = ?1)`, name).Scan(&used)
	return used, err
}
