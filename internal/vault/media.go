package vault

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/awnumar/memguard"
	"github.com/priyan-ssh/ai-journal/internal/media"
	"github.com/priyan-ssh/ai-journal/internal/sqlite"
)

// ErrPhotosDamaged means a photo file is missing or does not match its record,
// so it cannot be encrypted; nothing was changed. The owner removes those
// photos in the app, and tries again.
var ErrPhotosDamaged = errors.New("vault: some photo files are missing or damaged")

// ErrStrayPhotos means the photo folders hold files that no photo refers to.
// They are not deleted, since they might be someone's only copy, and not left
// readable either, so encryption does not start.
var ErrStrayPhotos = errors.New("vault: the photo folders hold files that are not part of the journal")

// encryptMedia is step 2 of the encryption (see encryptExisting): every photo
// file is copied, encrypted with its own key, into media.new and thumbs.new
// under a new random name, checked by reading the copy back and comparing its
// hash with the plain file's, and recorded in the NEW database only. The plain
// files and the plain database are not touched.
func (m *Manager) encryptMedia(ctx context.Context, key *memguard.LockedBuffer) error {
	plainKeys := key.Bytes()
	db, err := sqlite.Open(ctx, m.path(newDBName), plainKeys)
	if err != nil {
		return err
	}
	defer db.Close()

	// Files in the folders that no photo refers to: stop before anything is copied.
	known := map[string]struct{}{}
	rows, err := db.QueryContext(ctx, `SELECT file_name, screen_name, thumb_name FROM media`)
	if err != nil {
		return err
	}
	var n int
	for rows.Next() {
		var a, b, c string
		if err := rows.Scan(&a, &b, &c); err != nil {
			rows.Close()
			return err
		}
		known[a], known[b], known[c] = struct{}{}, struct{}{}, struct{}{}
		n++
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return err
	}
	// Files waiting to be removed are no one's photos; they go with the plain folders.
	waiting, err := db.QueryContext(ctx, `SELECT name FROM media_gc`)
	if err != nil {
		return err
	}
	for waiting.Next() {
		var name string
		if err := waiting.Scan(&name); err != nil {
			waiting.Close()
			return err
		}
		known[name], known[name+".tmp"] = struct{}{}, struct{}{}
	}
	if err := errors.Join(waiting.Err(), waiting.Close()); err != nil {
		return err
	}
	for _, d := range photoDirs {
		entries, err := os.ReadDir(m.path(d))
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		for _, e := range entries {
			if _, ok := known[e.Name()]; !ok && (media.ValidName(e.Name()) || filepath.Ext(e.Name()) == ".tmp") {
				return ErrStrayPhotos
			}
		}
	}
	if n == 0 {
		return nil
	}

	dk, err := media.DeriveWrapKey(plainKeys)
	if err != nil {
		return err
	}
	defer wipe(dk)
	w, err := media.NewKeyWrapper(dk)
	if err != nil {
		return err
	}
	defer w.Close()

	damaged := 0
	first := true
	after := ""
	for {
		batch, err := db.QueryContext(ctx, `SELECT id, file_name, size, sha256, screen_name, screen_size, screen_sha256, thumb_name, thumb_size, thumb_sha256
			FROM media WHERE id > ? ORDER BY id LIMIT 100`, after)
		if err != nil {
			return err
		}
		type row struct {
			id    string
			files [3]struct {
				name, sha string
				size      int64
			}
		}
		var rs []row
		for batch.Next() {
			var r row
			if err := batch.Scan(&r.id, &r.files[0].name, &r.files[0].size, &r.files[0].sha,
				&r.files[1].name, &r.files[1].size, &r.files[1].sha, &r.files[2].name, &r.files[2].size, &r.files[2].sha); err != nil {
				batch.Close()
				return err
			}
			rs = append(rs, r)
		}
		if err := errors.Join(batch.Err(), batch.Close()); err != nil {
			return err
		}
		if len(rs) == 0 {
			break
		}
		after = rs[len(rs)-1].id

		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		for _, r := range rs {
			if err := ctx.Err(); err != nil {
				tx.Rollback()
				return err
			}
			var refs [3]media.Ref
			bad := false
			kinds := [3]media.Kind{media.KindOriginal, media.KindScreen, media.KindThumb}
			for i, k := range kinds {
				f := r.files[i]
				if !media.ValidName(f.name) {
					bad = true
					break
				}
				src := m.path(filepath.Join(photoFolder(k), f.name))
				dst := m.path(photoFolder(k) + newSuffix)
				refs[i], err = media.CopyEncrypted(src, dst, k, r.id, f.size, f.sha, w)
				if err != nil {
					if errors.Is(err, media.ErrMissing) || errors.Is(err, media.ErrDamaged) {
						bad = true
						break
					}
					tx.Rollback()
					return fmt.Errorf("vault: encrypting a photo: %w", err)
				}
				if first {
					first = false
					m.o.step("media-file-written")
				}
			}
			if bad {
				damaged++
				continue
			}
			if _, err := tx.ExecContext(ctx, `UPDATE media SET file_name = ?, wrapped_key = ?, screen_name = ?, screen_key = ?, thumb_name = ?, thumb_key = ? WHERE id = ?`,
				refs[0].Name, refs[0].Key, refs[1].Name, refs[1].Key, refs[2].Name, refs[2].Key, r.id); err != nil {
				tx.Rollback()
				return err
			}
		}
		if damaged > 0 {
			tx.Rollback()
			return ErrPhotosDamaged
		}
		if err := tx.Commit(); err != nil {
			return err
		}
	}
	// The files that earlier deletions were still waiting to remove were in the plain folders.
	if _, err := db.ExecContext(ctx, `DELETE FROM media_gc`); err != nil {
		return err
	}
	if err := checkpoint(ctx, db); err != nil {
		return err
	}
	if err := db.Close(); err != nil && !errors.Is(err, sql.ErrConnDone) {
		return err
	}
	if err := sqlite.SyncFile(m.path(newDBName)); err != nil {
		return err
	}
	for _, d := range photoDirs {
		if err := syncDirIfExists(m.path(d + newSuffix)); err != nil {
			return err
		}
	}
	return syncDir(m.dir)
}

func photoFolder(k media.Kind) string {
	if k == media.KindOriginal {
		return media.MediaDir
	}
	return media.ThumbsDir
}

func checkpoint(ctx context.Context, db *sql.DB) error {
	var busy, frames, done int
	if err := db.QueryRowContext(ctx, "PRAGMA wal_checkpoint(TRUNCATE)").Scan(&busy, &frames, &done); err != nil {
		return err
	}
	if busy != 0 {
		return errors.New("vault: could not checkpoint the new database")
	}
	return nil
}

func syncDirIfExists(dir string) error {
	if !exists(dir) {
		return nil
	}
	return syncDir(dir)
}
