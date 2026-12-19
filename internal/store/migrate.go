package store

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
)

// ErrSchemaTooNew means the database was written by a newer version of the app.
var ErrSchemaTooNew = errors.New("database schema is newer than this version of ai-journal")

type migration struct {
	version int
	name    string
	sql     string
}

var migrationName = regexp.MustCompile(`^(\d{4})_[a-z0-9_]+\.sql$`)

// loadMigrations reads NNNN_name.sql files, which must be numbered from 0001
// without gaps.
func loadMigrations(fsys fs.FS) ([]migration, error) {
	files, err := fs.ReadDir(fsys, ".")
	if err != nil {
		return nil, err
	}
	var migs []migration
	for _, f := range files {
		m := migrationName.FindStringSubmatch(f.Name())
		if m == nil {
			return nil, fmt.Errorf("store: unexpected migration file name %q", f.Name())
		}
		version, _ := strconv.Atoi(m[1])
		if version != len(migs)+1 {
			return nil, fmt.Errorf("store: migration %q breaks the numbering, want %04d", f.Name(), len(migs)+1)
		}
		body, err := fs.ReadFile(fsys, f.Name())
		if err != nil {
			return nil, err
		}
		migs = append(migs, migration{version: version, name: f.Name(), sql: string(body)})
	}
	return migs, nil
}

func (s *Store) migrate(ctx context.Context, dir string, migs []migration) error {
	var current int
	if err := s.db.QueryRowContext(ctx, "PRAGMA user_version").Scan(&current); err != nil {
		return fmt.Errorf("store: reading schema version: %w", err)
	}
	if current > len(migs) {
		return fmt.Errorf("%w (database is at version %d, this build knows %d)", ErrSchemaTooNew, current, len(migs))
	}
	if current == len(migs) {
		return nil
	}

	var tables int
	if err := s.db.QueryRowContext(ctx, "SELECT count(*) FROM sqlite_master").Scan(&tables); err != nil {
		return err
	}
	var copyPath string
	if current > 0 || tables > 0 {
		var err error
		if copyPath, err = s.backup(ctx, dir, current); err != nil {
			return fmt.Errorf("store: backing up before migration: %w", err)
		}
	}

	for i, m := range migs[current:] {
		if err := s.apply(ctx, m); err != nil {
			// Nothing changed, so the copy is redundant. Keeping it would add one
			// per attempt and fill the disk when the server restarts in a loop.
			if i == 0 && copyPath != "" {
				err = errors.Join(err, os.Remove(copyPath))
			}
			return fmt.Errorf("store: migration %s: %w", m.name, err)
		}
	}
	return nil
}

// apply runs a migration and its version bump in one transaction, so a failure
// leaves the database exactly as it was.
func (s *Store) apply(ctx context.Context, m migration) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, m.sql); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, fmt.Sprintf("PRAGMA user_version = %d", m.version)); err != nil {
		return err
	}
	return tx.Commit()
}

// backup copies the database with VACUUM INTO, which keeps it encrypted when
// it is. The copy is never written over an older one.
func (s *Store) backup(ctx context.Context, dir string, version int) (string, error) {
	final := filepath.Join(dir, fmt.Sprintf("journal.pre-v%d.%s.db", version, s.now().UTC().Format("20060102T150405Z")))
	tmp := final + ".tmp"

	// VACUUM INTO accepts an existing empty file, so the mode is ours to set.
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return "", err
	}
	defer os.Remove(tmp)
	if err := f.Close(); err != nil {
		return "", err
	}
	if _, err := s.db.ExecContext(ctx, "VACUUM INTO ?", tmp); err != nil {
		return "", err
	}
	if err := syncFile(tmp); err != nil {
		return "", err
	}
	// A hard link fails if final exists, where rename would replace it.
	if err := os.Link(tmp, final); err != nil {
		return "", err
	}
	return final, nil
}

func syncFile(path string) error {
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Sync()
}
