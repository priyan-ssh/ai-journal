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
	"runtime"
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
