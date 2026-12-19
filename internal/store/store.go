// Package store owns the journal database: schema migrations and queries.
package store

import (
	"context"
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/priyan-ssh/ai-journal/internal/sqlite"
)

// DBFile is the database file name inside the data directory.
const DBFile = "journal.db"

//go:embed migrations/*.sql
var embeddedMigrations embed.FS

// timeLayout is the one timestamp format in the database: UTC, fixed width,
// so that string order is time order.
const timeLayout = "2006-01-02T15:04:05.000Z"

// Store is an open, migrated journal database.
type Store struct {
	db  *sql.DB
	now func() time.Time
}

// ErrNoDatabase means there is no database file to open.
var ErrNoDatabase = errors.New("store: no database file")

// Open opens and migrates the existing database in dir. A nil key opens it as
// a plain database. It never creates a database: a missing file is an error,
// because it may mean a damaged data folder and not a first run. See Create.
func Open(ctx context.Context, dir string, key []byte) (*Store, error) {
	info, err := os.Stat(filepath.Join(dir, DBFile))
	if errors.Is(err, fs.ErrNotExist) || err == nil && info.Size() == 0 {
		return nil, ErrNoDatabase
	}
	if err != nil {
		return nil, err
	}
	migrations, err := fs.Sub(embeddedMigrations, "migrations")
	if err != nil {
		return nil, err
	}
	return open(ctx, dir, key, migrations, time.Now)
}

// Create makes a new database with the current schema at path, which must not
// exist, and closes it again. The caller moves the finished file into place.
func Create(ctx context.Context, path string, key []byte) error {
	migrations, err := fs.Sub(embeddedMigrations, "migrations")
	if err != nil {
		return err
	}
	migs, err := loadMigrations(migrations)
	if err != nil {
		return err
	}
	// O_EXCL: never open, and so never migrate, a database that is already there.
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o600)
	if err != nil {
		return fmt.Errorf("store: creating database file: %w", err)
	}
	if err := f.Close(); err != nil {
		return err
	}
	s, err := openAt(ctx, path, key, migs, time.Now)
	if err != nil {
		return err
	}
	if err := s.Close(); err != nil {
		return err
	}
	return sqlite.SyncFile(path)
}

func open(ctx context.Context, dir string, key []byte, migrationFS fs.FS, now func() time.Time) (*Store, error) {
	migrations, err := loadMigrations(migrationFS)
	if err != nil {
		return nil, err
	}
	return openAt(ctx, filepath.Join(dir, DBFile), key, migrations, now)
}

// openAt opens the database file at path, creating it if needed.
func openAt(ctx context.Context, path string, key []byte, migrations []migration, now func() time.Time) (*Store, error) {
	// Create the file ourselves so its mode never depends on the umask. SQLite
	// gives the -wal and -shm files the mode of the database file.
	if f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600); err != nil {
		return nil, fmt.Errorf("store: creating database file: %w", err)
	} else {
		f.Close()
	}
	if err := os.Chmod(path, 0o600); err != nil {
		return nil, err
	}

	db, err := sqlite.Open(ctx, path, key)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(8)
	s := &Store{db: db, now: now}
	if err := s.migrate(ctx, filepath.Dir(path), migrations); err != nil {
		return nil, errors.Join(err, db.Close())
	}
	for _, suffix := range []string{"-wal", "-shm"} {
		if err := os.Chmod(path+suffix, 0o600); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return nil, errors.Join(err, db.Close())
		}
	}
	return s, nil
}

// Close checkpoints the write-ahead log and closes the database.
func (s *Store) Close() error {
	_, cerr := s.db.ExecContext(context.Background(), "PRAGMA wal_checkpoint(TRUNCATE)")
	return errors.Join(cerr, s.db.Close())
}

func formatTime(t time.Time) string { return t.UTC().Format(timeLayout) }

// parseTime accepts only the exact stored format.
func parseTime(s string) (time.Time, error) {
	t, err := time.Parse(timeLayout, s)
	if err != nil || formatTime(t) != s {
		return time.Time{}, errors.New("not a timestamp in the form 2006-01-02T15:04:05.000Z")
	}
	return t, nil
}
