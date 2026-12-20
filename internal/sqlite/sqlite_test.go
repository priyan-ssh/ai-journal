package sqlite

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"

	vec "github.com/asg017/sqlite-vec-go-bindings/cgo"
)

const (
	plainHeader = "SQLite format 3\x00"
	marker      = "zebrafish-lighthouse"
)

func newKey(t *testing.T) []byte {
	t.Helper()
	k := make([]byte, KeyLen)
	if _, err := rand.Read(k); err != nil {
		t.Fatal(err)
	}
	return k
}

func open(t *testing.T, path string, key []byte) *sql.DB {
	t.Helper()
	db, err := Open(t.Context(), path, key)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

func exec(t *testing.T, db *sql.DB, q string, args ...any) {
	t.Helper()
	if _, err := db.ExecContext(t.Context(), q, args...); err != nil {
		t.Fatalf("%s: %v", q, err)
	}
}

func queryString(t *testing.T, db *sql.DB, q string, args ...any) string {
	t.Helper()
	var s string
	if err := db.QueryRowContext(t.Context(), q, args...).Scan(&s); err != nil {
		t.Fatalf("%s: %v", q, err)
	}
	return s
}

func blob(t *testing.T, v ...float32) []byte {
	t.Helper()
	b, err := vec.SerializeFloat32(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func populate(t *testing.T, db *sql.DB) {
	t.Helper()
	exec(t, db, `CREATE TABLE chunks (id INTEGER PRIMARY KEY, content TEXT NOT NULL)`)
	exec(t, db, `CREATE VIRTUAL TABLE chunks_fts USING fts5(content, content='chunks', content_rowid='id')`)
	exec(t, db, `CREATE TRIGGER chunks_ai AFTER INSERT ON chunks BEGIN
		INSERT INTO chunks_fts(rowid, content) VALUES (new.id, new.content); END`)
	exec(t, db, `CREATE VIRTUAL TABLE chunk_vec USING vec0(chunk_id INTEGER PRIMARY KEY, embedding float[4])`)
	for i, c := range []string{"a quiet morning walk", "saw the " + marker, "rain all day"} {
		v := make([]float32, 4)
		v[i] = 1
		exec(t, db, `INSERT INTO chunks VALUES (?, ?)`, i+1, c)
		exec(t, db, `INSERT INTO chunk_vec VALUES (?, ?)`, i+1, blob(t, v...))
	}
}

func checkSearch(t *testing.T, db *sql.DB) {
	t.Helper()
	var id int
	if err := db.QueryRowContext(t.Context(), `SELECT chunk_id FROM chunk_vec
		WHERE embedding MATCH ? AND k = 1 ORDER BY distance`, blob(t, 0.1, 0.9, 0, 0)).Scan(&id); err != nil {
		t.Fatalf("vector query: %v", err)
	}
	if id != 2 {
		t.Errorf("nearest vector = %d, want 2", id)
	}
	if err := db.QueryRowContext(t.Context(), `SELECT rowid FROM chunks_fts
		WHERE chunks_fts MATCH 'lighthouse' ORDER BY bm25(chunks_fts)`).Scan(&id); err != nil {
		t.Fatalf("keyword query: %v", err)
	}
	if id != 2 {
		t.Errorf("keyword match = %d, want 2", id)
	}
	if got := queryString(t, db, `PRAGMA integrity_check`); got != "ok" {
		t.Errorf("integrity_check = %q", got)
	}
}

func assertEncrypted(t *testing.T, paths ...string) {
	t.Helper()
	for _, p := range paths {
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		if len(b) == 0 {
			t.Errorf("%s is empty, so it proves nothing", filepath.Base(p))
		}
		if bytes.HasPrefix(b, []byte(plainHeader)) || bytes.Contains(b, []byte(marker)) {
			t.Errorf("%s contains plaintext", filepath.Base(p))
		}
	}
}

func assertRefused(t *testing.T, path string, key []byte) {
	t.Helper()
	db, err := Open(context.Background(), path, key)
	if err == nil {
		db.Close()
		t.Fatal("opened with the wrong key")
	}
	if !strings.Contains(err.Error(), "file is not a database") {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestBuild(t *testing.T) {
	db := open(t, filepath.Join(t.TempDir(), "a.db"), newKey(t))
	t.Logf("SQLite %s, SQLCipher %s, sqlite-vec %s",
		queryString(t, db, `SELECT sqlite_version()`),
		queryString(t, db, `PRAGMA cipher_version`),
		queryString(t, db, `SELECT vec_version()`))
	for _, opt := range []string{"HAS_CODEC", "ENABLE_FTS5", "TEMP_STORE=3", "THREADSAFE=1"} {
		if queryString(t, db, `SELECT sqlite_compileoption_used(?)`, opt) != "1" {
			t.Errorf("SQLite was built without %s", opt)
		}
	}
}

func TestPlain(t *testing.T) {
	path := filepath.Join(t.TempDir(), "plain #1?.db") // characters a DSN must escape
	db := open(t, path, nil)
	populate(t, db)
	checkSearch(t, db)
	db.Close()

	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.HasPrefix(b, []byte(plainHeader)) {
		t.Error("plain database does not have the SQLite header")
	}
	// Control for assertEncrypted: the marker is findable when not encrypted.
	if !bytes.Contains(b, []byte(marker)) {
		t.Error("marker not found in the plain database")
	}
	checkSearch(t, open(t, path, nil))
}

func TestEncrypted(t *testing.T) {
	path, key := filepath.Join(t.TempDir(), "enc.db"), newKey(t)
	db := open(t, path, key)
	populate(t, db)
	checkSearch(t, db)
	assertEncrypted(t, path+"-wal") // before closing, which removes it
	db.Close()
	assertEncrypted(t, path)

	checkSearch(t, open(t, path, key))
	assertRefused(t, path, newKey(t))
	assertRefused(t, path, nil)
}

// Every pooled connection must be keyed, including ones opened in parallel with
// connections to other databases.
func TestPoolKeysEveryConnection(t *testing.T) {
	dir := t.TempDir()
	dbs := []*sql.DB{
		open(t, filepath.Join(dir, "a.db"), newKey(t)),
		open(t, filepath.Join(dir, "b.db"), newKey(t)),
		open(t, filepath.Join(dir, "plain.db"), nil),
	}
	for _, db := range dbs {
		populate(t, db)
	}

	const perDB = 8
	var ready, done sync.WaitGroup
	ready.Add(perDB * len(dbs))
	for _, db := range dbs {
		for range perDB {
			done.Go(func() {
				conn, err := db.Conn(t.Context())
				ready.Done()
				if err != nil {
					t.Error(err)
					return
				}
				defer conn.Close()
				ready.Wait() // hold all connections open at once
				var n int
				if err := conn.QueryRowContext(t.Context(), `SELECT count(*) FROM chunk_vec`).Scan(&n); err != nil || n != 3 {
					t.Errorf("rows = %d, err = %v", n, err)
				}
			})
		}
	}
	done.Wait()
}

// Encrypting an existing journal: the new database is main, so it is keyed by
// the hook, and the plain file is attached as the source.
func TestExportPlainToEncrypted(t *testing.T) {
	dir := t.TempDir()
	src, dst, key := filepath.Join(dir, "plain.db"), filepath.Join(dir, "enc.db"), newKey(t)
	plain := open(t, src, nil)
	populate(t, plain)
	plain.Close()

	enc := open(t, dst, key)
	enc.SetMaxOpenConns(1) // ATTACH belongs to one connection
	exec(t, enc, `ATTACH DATABASE ? AS src KEY ''`, src)
	var ignored any
	if err := enc.QueryRowContext(t.Context(), `SELECT sqlcipher_export('main', 'src')`).Scan(&ignored); err != nil {
		t.Fatal(err)
	}
	exec(t, enc, `DETACH DATABASE src`)
	enc.Close()
	assertEncrypted(t, dst)

	enc = open(t, dst, key)
	checkSearch(t, enc)
	// The virtual tables and the trigger must still accept writes.
	exec(t, enc, `INSERT INTO chunks VALUES (4, 'written after export')`)
	exec(t, enc, `INSERT INTO chunk_vec VALUES (4, ?)`, blob(t, 0, 0, 0, 1))
	if got := queryString(t, enc, `SELECT rowid FROM chunks_fts WHERE chunks_fts MATCH 'export'`); got != "4" {
		t.Errorf("new row not indexed, got %s", got)
	}
}

// The backup snapshot of an encrypted journal must itself be encrypted.
func TestVacuumInto(t *testing.T) {
	dir := t.TempDir()
	key, copyPath := newKey(t), filepath.Join(dir, "copy.db")
	db := open(t, filepath.Join(dir, "enc.db"), key)
	populate(t, db)
	exec(t, db, `VACUUM INTO ?`, copyPath)

	assertEncrypted(t, copyPath)
	assertRefused(t, copyPath, nil)
	assertRefused(t, copyPath, newKey(t))
	checkSearch(t, open(t, copyPath, key))
}

func TestErrorCode(t *testing.T) {
	db := open(t, filepath.Join(t.TempDir(), "a.db"), nil)
	exec(t, db, `CREATE TABLE a (x INTEGER CHECK (x > 0))`)
	_, err := db.ExecContext(t.Context(), `INSERT INTO a VALUES (-1)`)
	if code, ok := ErrorCode(err); !ok || code != 275 { // SQLITE_CONSTRAINT_CHECK
		t.Errorf("ErrorCode = %d, %v; want 275, true", code, ok)
	}
	if _, ok := ErrorCode(sql.ErrNoRows); ok {
		t.Error("ErrorCode found a code in an error that is not from SQLite")
	}
}

// captureStderr returns what C code and Go wrote to file descriptor 2 while fn ran.
func captureStderr(t *testing.T, fn func()) string {
	t.Helper()
	f, err := os.CreateTemp(t.TempDir(), "stderr")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	saved, err := syscall.Dup(2)
	if err != nil {
		t.Fatal(err)
	}
	defer syscall.Close(saved)
	if err := syscall.Dup3(int(f.Fd()), 2, 0); err != nil {
		t.Fatal(err)
	}
	fn()
	if err := syscall.Dup3(saved, 2, 0); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(f.Name())
	return string(b)
}

// A mistyped passphrase is an ordinary event; SQLCipher must not print to stderr.
func TestWrongKeyPrintsNothing(t *testing.T) {
	path, key := filepath.Join(t.TempDir(), "enc.db"), newKey(t)
	populateAndClose(t, path, key)

	quiet := captureStderr(t, func() {
		for range 3 {
			assertRefused(t, path, newKey(t))
		}
		assertRefused(t, path, nil)
	})
	if quiet != "" {
		t.Errorf("stderr: %q", quiet)
	}
	// Control: with logging switched on, the same open does print, so the
	// capture above would have seen it.
	loud := captureStderr(t, func() {
		db := open(t, filepath.Join(t.TempDir(), "x.db"), nil)
		exec(t, db, `PRAGMA cipher_log_level = DEBUG`)
		exec(t, db, `PRAGMA cipher_log = stderr`)
		assertRefused(t, path, newKey(t))
		exec(t, db, `PRAGMA cipher_log_level = NONE`)
	})
	if loud == "" {
		t.Skip("could not switch SQLCipher logging back on, so the control is missing")
	}
}

func populateAndClose(t *testing.T, path string, key []byte) {
	t.Helper()
	db, err := Open(t.Context(), path, key)
	if err != nil {
		t.Fatal(err)
	}
	populate(t, db)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
}

// The real schema has foreign keys, a version number and several tables, which
// the plain-to-encrypted export must carry over.
func TestExportEncryptedKeepsEverything(t *testing.T) {
	dir := t.TempDir()
	src, dst, key := filepath.Join(dir, "plain.db"), filepath.Join(dir, "new.db"), newKey(t)
	plain := open(t, src, nil)
	populate(t, plain)
	// The child table comes first, so it is copied before its parent exists.
	exec(t, plain, `CREATE TABLE child (id INTEGER PRIMARY KEY, parent_id INTEGER REFERENCES parent (id), note TEXT)`)
	exec(t, plain, `CREATE TABLE parent (id INTEGER PRIMARY KEY, name TEXT)`)
	exec(t, plain, `INSERT INTO parent VALUES (7, 'p')`)
	exec(t, plain, `INSERT INTO child VALUES (1, 7, 'ünï 日本')`)
	exec(t, plain, `PRAGMA user_version = 42`)
	exec(t, plain, `PRAGMA application_id = 1234`)
	plain.Close()
	srcBefore, _ := os.ReadFile(src)

	want, err := ExportEncrypted(t.Context(), src, dst, key)
	if err != nil {
		t.Fatal(err)
	}
	if want.UserVersion != 42 || want.Counts["child"] != 1 || want.Counts["chunks"] != 3 {
		t.Errorf("summary of the source: %+v", want)
	}
	got, err := Check(t.Context(), dst, key)
	if err != nil {
		t.Fatal(err)
	}
	if err := want.Equal(got); err != nil {
		t.Error(err)
	}
	db := open(t, dst, key)
	if v := queryString(t, db, `PRAGMA user_version`); v != "42" {
		t.Errorf("user_version = %s", v)
	}
	if v := queryString(t, db, `PRAGMA application_id`); v != "1234" {
		t.Errorf("application_id = %s", v)
	}
	checkSearch(t, db)
	db.Close()
	assertEncrypted(t, dst)
	for _, side := range []string{"-wal", "-shm"} {
		if _, err := os.Stat(dst + side); err == nil {
			t.Errorf("new database left a %s file", side)
		}
	}
	// The source was only read.
	if after, _ := os.ReadFile(src); !bytes.Equal(srcBefore, after) {
		t.Error("the plain database changed")
	}
	// A comparison that notices differences.
	got.Counts["child"]++
	if want.Equal(got) == nil {
		t.Error("Equal missed a changed count")
	}
	// It refuses to overwrite.
	if _, err := ExportEncrypted(t.Context(), src, dst, key); err == nil {
		t.Error("export over an existing file")
	}
	if _, err := Check(t.Context(), dst, newKey(t)); err == nil {
		t.Error("Check opened with the wrong key")
	}
}

// "Saved" must survive a power cut, not only a crash of the server.
func TestCommitsAreSyncedToDisk(t *testing.T) {
	db, err := Open(t.Context(), filepath.Join(t.TempDir(), "j.db"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var mode int
	if err := db.QueryRow("PRAGMA synchronous").Scan(&mode); err != nil || mode != 2 {
		t.Errorf("synchronous = %d (%v), want 2 (FULL)", mode, err)
	}
}
