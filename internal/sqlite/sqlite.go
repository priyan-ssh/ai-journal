// Package sqlite opens plain or SQLCipher-encrypted databases with sqlite-vec
// and FTS5 available on every connection.
package sqlite

/*
#cgo CFLAGS: -DSQLITE_HAS_CODEC
#cgo LDFLAGS: -lsqlite3 -lcrypto -lm
#include "hook.h"
*/
import "C"

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"unsafe"

	vec "github.com/asg017/sqlite-vec-go-bindings/cgo"
	sqlite3 "github.com/mattn/go-sqlite3"
)

// KeyLen is the length of a raw database key in bytes.
const KeyLen = C.AIJ_KEY_LEN

func init() {
	if rc := C.aij_register(); rc != 0 {
		panic(fmt.Sprintf("sqlite: registering key hook: code %d", int(rc)))
	}
	vec.Auto()
	C.aij_silence_cipher_log()
}

// Open opens the database at path. A nil key means an unencrypted database.
//
// The pool opens connections on demand, so key must stay valid until the
// returned DB is closed. The caller owns it and should wipe it after that.
func Open(ctx context.Context, path string, key []byte) (*sql.DB, error) {
	if key != nil && len(key) != KeyLen {
		return nil, fmt.Errorf("sqlite: key must be %d bytes", KeyLen)
	}
	db := sql.OpenDB(&connector{dsn: dsn(path), key: key})
	// A wrong key only shows up on the first read.
	var n int
	if err := db.QueryRowContext(ctx, "SELECT count(*) FROM sqlite_master").Scan(&n); err != nil {
		return nil, errors.Join(fmt.Errorf("sqlite: opening database: %w", err), db.Close())
	}
	return db, nil
}

func dsn(path string) string {
	q := url.Values{}
	q.Set("_busy_timeout", "5000")
	q.Set("_foreign_keys", "1")
	q.Set("_journal_mode", "WAL")
	// Every commit reaches the disk before it is reported. The driver's default
	// in WAL mode, NORMAL, can lose the last commits in a power cut.
	q.Set("_synchronous", "FULL")
	q.Set("_txlock", "immediate")
	return "file:" + (&url.URL{Path: path}).EscapedPath() + "?" + q.Encode()
}

type connector struct {
	dsn string
	key []byte
}

func (c *connector) Driver() driver.Driver { return &sqlite3.SQLiteDriver{} }

func (c *connector) Connect(context.Context) (driver.Conn, error) {
	d := &sqlite3.SQLiteDriver{}
	if c.key == nil {
		return d.Open(c.dsn)
	}

	// The pending key is thread-local, so stay on one thread until it is used.
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	C.aij_set_pending_key((*C.uchar)(unsafe.Pointer(&c.key[0])))
	conn, err := d.Open(c.dsn)
	used := C.aij_clear_pending_key() == 1
	if err != nil {
		return nil, err
	}
	if !used {
		return nil, errors.Join(errors.New("sqlite: connection was not keyed"), conn.Close())
	}
	return conn, nil
}

// ErrorCode returns the extended SQLite result code behind err, if there is
// one. Unlike the error text, it is always safe to log.
func ErrorCode(err error) (code int, ok bool) {
	var e sqlite3.Error
	if !errors.As(err, &e) {
		return 0, false
	}
	return int(e.ExtendedCode), true
}

// Summary is what a database holds, for comparing two copies.
type Summary struct {
	Counts      map[string]int64 // rows per table, shadow tables of virtual tables included
	UserVersion int64
}

type queryer interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

func quote(name string) string { return `"` + strings.ReplaceAll(name, `"`, `""`) + `"` }

func summarize(ctx context.Context, q queryer, schema string) (Summary, error) {
	s := Summary{Counts: map[string]int64{}}
	if err := q.QueryRowContext(ctx, "PRAGMA "+schema+".user_version").Scan(&s.UserVersion); err != nil {
		return s, err
	}
	rows, err := q.QueryContext(ctx, "SELECT name FROM "+schema+".sqlite_master WHERE type = 'table'")
	if err != nil {
		return s, err
	}
	var names []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			rows.Close()
			return s, err
		}
		names = append(names, n)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return s, err
	}
	for _, n := range names {
		var c int64
		if err := q.QueryRowContext(ctx, "SELECT count(*) FROM "+schema+"."+quote(n)).Scan(&c); err != nil {
			return s, fmt.Errorf("sqlite: counting rows of %s: %w", n, err)
		}
		s.Counts[n] = c
	}
	return s, nil
}

// Check reopens the database at path with key and returns what it holds. It
// fails unless integrity_check and foreign_key_check find nothing wrong.
func Check(ctx context.Context, path string, key []byte) (Summary, error) {
	db, err := Open(ctx, path, key)
	if err != nil {
		return Summary{}, err
	}
	defer db.Close()
	var res string
	if err := db.QueryRowContext(ctx, "PRAGMA integrity_check").Scan(&res); err != nil {
		return Summary{}, err
	}
	if res != "ok" {
		return Summary{}, errors.New("sqlite: integrity_check failed")
	}
	rows, err := db.QueryContext(ctx, "PRAGMA foreign_key_check")
	if err != nil {
		return Summary{}, err
	}
	bad := rows.Next()
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return Summary{}, err
	}
	if bad {
		return Summary{}, errors.New("sqlite: foreign_key_check found a broken reference")
	}
	return summarize(ctx, db, "main")
}

// Equal reports the first difference between two summaries, without naming
// any values.
func (s Summary) Equal(o Summary) error {
	if s.UserVersion != o.UserVersion {
		return fmt.Errorf("sqlite: user_version differs (%d and %d)", s.UserVersion, o.UserVersion)
	}
	if len(s.Counts) != len(o.Counts) {
		return fmt.Errorf("sqlite: %d tables and %d tables", len(s.Counts), len(o.Counts))
	}
	for n, c := range s.Counts {
		if oc, ok := o.Counts[n]; !ok || oc != c {
			return fmt.Errorf("sqlite: table %s has %d rows and %d rows", n, c, oc)
		}
	}
	return nil
}

// ExportEncrypted copies the plain database at plainPath into a new encrypted
// file at newPath, which must not exist. The plain file is opened read-only and
// never modified. The new file is checkpointed, closed and synced when this
// returns, so it has no -wal or -shm file.
//
// sqlcipher_export copies schema and rows but not the header pragmas, so
// user_version (the migration level) and application_id are copied here.
func ExportEncrypted(ctx context.Context, plainPath, newPath string, key []byte) (Summary, error) {
	// Create the file ourselves so its mode never depends on the umask.
	f, err := os.OpenFile(newPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return Summary{}, fmt.Errorf("sqlite: creating %s: %w", filepath.Base(newPath), err)
	}
	if err := f.Close(); err != nil {
		return Summary{}, err
	}
	db, err := Open(ctx, newPath, key)
	if err != nil {
		return Summary{}, err
	}
	defer db.Close()
	// ATTACH belongs to one connection, so take it and keep it.
	conn, err := db.Conn(ctx)
	if err != nil {
		return Summary{}, err
	}
	defer conn.Close()

	// Foreign keys stay off so tables can be copied in any order; the caller
	// runs foreign_key_check on the result.
	if _, err := conn.ExecContext(ctx, "PRAGMA foreign_keys = OFF"); err != nil {
		return Summary{}, err
	}
	src := "file:" + (&url.URL{Path: plainPath}).EscapedPath() + "?mode=ro"
	if _, err := conn.ExecContext(ctx, "ATTACH DATABASE ? AS src KEY ''", src); err != nil {
		return Summary{}, fmt.Errorf("sqlite: attaching the plain database: %w", err)
	}
	want, err := summarize(ctx, conn, "src")
	if err != nil {
		return Summary{}, err
	}
	var appID int64
	if err := conn.QueryRowContext(ctx, "PRAGMA src.application_id").Scan(&appID); err != nil {
		return Summary{}, err
	}
	var ignored any
	if err := conn.QueryRowContext(ctx, "SELECT sqlcipher_export('main', 'src')").Scan(&ignored); err != nil {
		return Summary{}, fmt.Errorf("sqlite: export: %w", err)
	}
	for _, q := range []string{
		fmt.Sprintf("PRAGMA main.user_version = %d", want.UserVersion),
		fmt.Sprintf("PRAGMA main.application_id = %d", appID),
		"DETACH DATABASE src",
	} {
		if _, err := conn.ExecContext(ctx, q); err != nil {
			return Summary{}, err
		}
	}
	var busy, logFrames, checkpointed int
	if err := conn.QueryRowContext(ctx, "PRAGMA wal_checkpoint(TRUNCATE)").Scan(&busy, &logFrames, &checkpointed); err != nil {
		return Summary{}, err
	}
	if busy != 0 {
		return Summary{}, errors.New("sqlite: could not checkpoint the new database")
	}
	if err := conn.Close(); err != nil {
		return Summary{}, err
	}
	if err := db.Close(); err != nil {
		return Summary{}, err
	}
	return want, SyncFile(newPath)
}

// SyncFile flushes the file at path to disk.
func SyncFile(path string) error {
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Sync()
}
