package store

import (
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/priyan-ssh/ai-journal/internal/sqlite"
)

var fixedNow = time.Date(2026, 12, 19, 10, 30, 0, 0, time.UTC)

func openStore(t *testing.T, dir string) *Store {
	t.Helper()
	migrations, err := fs.Sub(embeddedMigrations, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	return openWith(t, dir, nil, migrations)
}

func openWith(t *testing.T, dir string, key []byte, migrations fs.FS) *Store {
	t.Helper()
	s, err := open(t.Context(), dir, key, migrations, func() time.Time { return fixedNow })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func userVersion(t *testing.T, s *Store) int {
	t.Helper()
	var v int
	if err := s.db.QueryRowContext(t.Context(), "PRAGMA user_version").Scan(&v); err != nil {
		t.Fatal(err)
	}
	return v
}

// latestVersion is the schema version a fresh database ends at.
func latestVersion(t *testing.T) int {
	t.Helper()
	migrations, err := fs.Sub(embeddedMigrations, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	migs, err := loadMigrations(migrations)
	if err != nil {
		t.Fatal(err)
	}
	return len(migs)
}

func TestEmbeddedMigrationsLoad(t *testing.T) {
	migrations, err := fs.Sub(embeddedMigrations, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	migs, err := loadMigrations(migrations)
	if err != nil || len(migs) == 0 {
		t.Fatalf("loadMigrations: %v, %d migrations", err, len(migs))
	}
}

func TestLoadMigrationsRejectsBadNumbering(t *testing.T) {
	for name, files := range map[string]fstest.MapFS{
		"gap":     {"0001_a.sql": {Data: []byte("")}, "0003_c.sql": {Data: []byte("")}},
		"start":   {"0002_b.sql": {Data: []byte("")}},
		"badname": {"1_a.sql": {Data: []byte("")}},
	} {
		if _, err := loadMigrations(files); err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
}

func TestMigrateFromEmpty(t *testing.T) {
	dir := t.TempDir()
	s := openStore(t, dir)
	if got := userVersion(t, s); got != latestVersion(t) {
		t.Errorf("user_version = %d, want %d", got, latestVersion(t))
	}
	for _, table := range []string{"entries", "mood_logs", "media", "tags", "settings", "index_state", "drafts"} {
		var n int
		if err := s.db.QueryRow("SELECT count(*) FROM " + table).Scan(&n); err != nil {
			t.Errorf("table %s: %v", table, err)
		}
	}
	if copies, _ := filepath.Glob(filepath.Join(dir, "*.pre-v*")); len(copies) != 0 {
		t.Errorf("a fresh database must not be copied, found %v", copies)
	}
}

func TestReopenIsNoop(t *testing.T) {
	dir := t.TempDir()
	s := openStore(t, dir)
	s.Close()
	s = openStore(t, dir)
	if got := userVersion(t, s); got != latestVersion(t) {
		t.Errorf("user_version = %d, want %d", got, latestVersion(t))
	}
	if copies, _ := filepath.Glob(filepath.Join(dir, "*.pre-v*")); len(copies) != 0 {
		t.Errorf("an up-to-date database must not be copied, found %v", copies)
	}
}

// testMigrations is a made-up schema history, independent of the real one.
func testMigrations(n int) fstest.MapFS {
	all := []string{
		`CREATE TABLE notes (id INTEGER PRIMARY KEY, body TEXT NOT NULL);`,
		`ALTER TABLE notes ADD COLUMN pinned INTEGER NOT NULL DEFAULT 0;`,
		`ALTER TABLE notes ADD COLUMN pinned INTEGER;`, // fails: duplicate column
	}
	m := fstest.MapFS{}
	for i := 0; i < n; i++ {
		m[fmt.Sprintf("%04d_step.sql", i+1)] = &fstest.MapFile{Data: []byte(all[i])}
	}
	return m
}

func TestMigrateFromPreviousVersionCopiesFirst(t *testing.T) {
	dir := t.TempDir()
	s := openWith(t, dir, nil, testMigrations(1))
	if _, err := s.db.Exec(`INSERT INTO notes (body) VALUES ('kept')`); err != nil {
		t.Fatal(err)
	}
	s.Close()

	s = openWith(t, dir, nil, testMigrations(2))
	if got := userVersion(t, s); got != 2 {
		t.Fatalf("user_version = %d, want 2", got)
	}
	var body string
	if err := s.db.QueryRow(`SELECT body FROM notes`).Scan(&body); err != nil || body != "kept" {
		t.Fatalf("data after migration: %q, %v", body, err)
	}

	copies, _ := filepath.Glob(filepath.Join(dir, "journal.pre-v1.*.db"))
	if len(copies) != 1 {
		t.Fatalf("want one copy, found %v", copies)
	}
	if info, err := os.Stat(copies[0]); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("copy mode: %v, %v", info, err)
	}
	if leftovers, _ := filepath.Glob(filepath.Join(dir, "*.tmp")); len(leftovers) != 0 {
		t.Errorf("temporary file left behind: %v", leftovers)
	}

	// The copy is the old version, not the new one.
	cp, err := sqlite.Open(t.Context(), copies[0], nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cp.Close()
	var v int
	if err := cp.QueryRow("PRAGMA user_version").Scan(&v); err != nil || v != 1 {
		t.Errorf("copy user_version = %d, %v; want 1", v, err)
	}
	if _, err := cp.Exec(`SELECT pinned FROM notes`); err == nil {
		t.Error("copy should predate the pinned column")
	}
}

func TestBackupOfEncryptedDatabaseIsEncrypted(t *testing.T) {
	key := make([]byte, sqlite.KeyLen)
	rand.Read(key)
	dir := t.TempDir()
	s := openWith(t, dir, key, testMigrations(1))
	if _, err := s.db.Exec(`INSERT INTO notes (body) VALUES ('zebrafish-lighthouse')`); err != nil {
		t.Fatal(err)
	}
	s.Close()
	s = openWith(t, dir, key, testMigrations(2))
	s.Close()

	copies, _ := filepath.Glob(filepath.Join(dir, "journal.pre-v1.*.db"))
	if len(copies) != 1 {
		t.Fatalf("want one copy, found %v", copies)
	}
	raw, _ := os.ReadFile(copies[0])
	if strings.HasPrefix(string(raw), "SQLite format 3") || strings.Contains(string(raw), "zebrafish") {
		t.Error("copy of an encrypted database is not encrypted")
	}
	cp, err := sqlite.Open(t.Context(), copies[0], key)
	if err != nil {
		t.Fatalf("copy does not open with the same key: %v", err)
	}
	cp.Close()
}

func TestBackupNeverOverwrites(t *testing.T) {
	dir := t.TempDir()
	s := openWith(t, dir, nil, testMigrations(1))
	s.Close()

	// Same clock, so the copy name collides with an existing older copy.
	existing := filepath.Join(dir, "journal.pre-v1."+fixedNow.Format("20060102T150405Z")+".db")
	if err := os.WriteFile(existing, []byte("older copy"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := open(t.Context(), dir, nil, testMigrations(2), func() time.Time { return fixedNow })
	if err == nil {
		t.Fatal("expected migration to be refused when its copy cannot be made")
	}
	if got, _ := os.ReadFile(existing); string(got) != "older copy" {
		t.Error("older copy was overwritten")
	}
	// And the database was not migrated.
	s = openWith(t, dir, nil, testMigrations(1))
	if got := userVersion(t, s); got != 1 {
		t.Errorf("user_version = %d, want 1", got)
	}
}

func TestFailedMigrationRollsBack(t *testing.T) {
	dir := t.TempDir()
	s := openWith(t, dir, nil, testMigrations(2))
	s.Close()

	_, err := open(t.Context(), dir, nil, testMigrations(3), func() time.Time { return fixedNow })
	if err == nil {
		t.Fatal("expected the failing migration to return an error")
	}
	// A server that restarts in a loop must not add a copy every time.
	if copies, _ := filepath.Glob(filepath.Join(dir, "*.pre-v*")); len(copies) != 0 {
		t.Errorf("copies left behind by a migration that changed nothing: %v", copies)
	}
	s = openWith(t, dir, nil, testMigrations(2))
	if got := userVersion(t, s); got != 2 {
		t.Errorf("user_version = %d, want 2 after a failed migration", got)
	}
}

func TestFailedMigrationLeavesNoPartialChanges(t *testing.T) {
	dir := t.TempDir()
	m := fstest.MapFS{"0001_x.sql": {Data: []byte(`CREATE TABLE a (x INTEGER); CREATE TABLE a (x INTEGER);`)}}
	if _, err := open(t.Context(), dir, nil, m, time.Now); err == nil {
		t.Fatal("expected an error")
	}
	db, err := sqlite.Open(t.Context(), filepath.Join(dir, DBFile), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var tables, v int
	db.QueryRow("SELECT count(*) FROM sqlite_master").Scan(&tables)
	db.QueryRow("PRAGMA user_version").Scan(&v)
	if tables != 0 || v != 0 {
		t.Errorf("tables = %d, user_version = %d; want an untouched database", tables, v)
	}
}

func TestNewerDatabaseIsRefused(t *testing.T) {
	dir := t.TempDir()
	s := openWith(t, dir, nil, testMigrations(2))
	s.Close()

	_, err := open(t.Context(), dir, nil, testMigrations(1), time.Now)
	if !errors.Is(err, ErrSchemaTooNew) {
		t.Fatalf("error = %v, want ErrSchemaTooNew", err)
	}
	if copies, _ := filepath.Glob(filepath.Join(dir, "*.pre-v*")); len(copies) != 0 {
		t.Errorf("refusing must not copy anything: %v", copies)
	}
	// Refusing left the database as it was.
	s = openWith(t, dir, nil, testMigrations(2))
	if got := userVersion(t, s); got != 2 {
		t.Errorf("user_version = %d, want 2", got)
	}
}

func TestForeignKeysOnForEveryPooledConnection(t *testing.T) {
	s := openStore(t, t.TempDir())
	ctx := t.Context()

	const n = 5
	conns := make([]*sql.Conn, n)
	for i := range conns {
		c, err := s.db.Conn(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		conns[i] = c
	}
	for i, c := range conns {
		var fk int
		var mode string
		if err := c.QueryRowContext(ctx, "PRAGMA foreign_keys").Scan(&fk); err != nil || fk != 1 {
			t.Errorf("connection %d: foreign_keys = %d, %v", i, fk, err)
		}
		if err := c.QueryRowContext(ctx, "PRAGMA journal_mode").Scan(&mode); err != nil || mode != "wal" {
			t.Errorf("connection %d: journal_mode = %q, %v", i, mode, err)
		}
		_, err := c.ExecContext(ctx, `INSERT INTO tags (entry_id, tag, source) VALUES ('missing', 't', 'user')`)
		if err == nil {
			t.Errorf("connection %d accepted a row that breaks a foreign key", i)
		}
	}
}

func TestDatabaseFilePermissions(t *testing.T) {
	dir := t.TempDir()
	s := openStore(t, dir)
	if _, _, err := s.CreateEntry(t.Context(), NewEntry{Content: "x"}); err != nil {
		t.Fatal(err)
	}
	// Do not close: -wal and -shm exist while the database is open.
	for _, name := range []string{DBFile, DBFile + "-wal", DBFile + "-shm"} {
		info, err := os.Stat(filepath.Join(dir, name))
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if info.Mode().Perm() != 0o600 {
			t.Errorf("%s mode = %o, want 600", name, info.Mode().Perm())
		}
	}
}

func TestSchemaConstraints(t *testing.T) {
	s := openStore(t, t.TempDir())
	bad := map[string]string{
		"mood score 0":     `INSERT INTO mood_logs (id, logged_at, score) VALUES ('m', '2026-12-19T10:30:00.000Z', 0)`,
		"mood score 6":     `INSERT INTO mood_logs (id, logged_at, score) VALUES ('m', '2026-12-19T10:30:00.000Z', 6)`,
		"mood time format": `INSERT INTO mood_logs (id, logged_at, score) VALUES ('m', '2026-12-19 10:30:00', 3)`,
		"entry date":       `INSERT INTO entries VALUES ('00000000-0000-7000-8000-000000000000', NULL, 'x', '2026-13-01', '2026-12-19T10:30:00.000Z', '2026-12-19T10:30:00.000Z', NULL)`,
		"tag source":       `INSERT INTO tags VALUES ('e', 't', 'robot')`,
	}
	for name, q := range bad {
		if _, err := s.db.Exec(q); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if _, err := s.db.Exec(`INSERT INTO mood_logs (id, logged_at, score) VALUES ('m', '2026-12-19T10:30:00.000Z', 5)`); err != nil {
		t.Errorf("valid mood log rejected: %v", err)
	}
}

func TestEntryDeleteCascadesAndDetaches(t *testing.T) {
	s := openStore(t, t.TempDir())
	ctx := t.Context()
	e, _, err := s.CreateEntry(ctx, NewEntry{Content: "x"})
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`INSERT INTO tags VALUES ('` + e.ID + `', 'a', 'user')`,
		`INSERT INTO mood_logs (id, logged_at, score, entry_id) VALUES ('m', '2026-12-19T10:30:00.000Z', 3, '` + e.ID + `')`,
	} {
		if _, err := s.db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.DeleteEntry(ctx, e.ID); err != nil {
		t.Fatal(err)
	}
	var tags int
	var entry sql.NullString
	s.db.QueryRow(`SELECT count(*) FROM tags`).Scan(&tags)
	s.db.QueryRow(`SELECT entry_id FROM mood_logs WHERE id = 'm'`).Scan(&entry)
	if tags != 0 || entry.Valid {
		t.Errorf("tags = %d, mood entry_id valid = %v", tags, entry.Valid)
	}
}

const idA = "0193abcd-0000-7000-8000-000000000001"

func TestCreateWithClientIDSavesOnce(t *testing.T) {
	s := openStore(t, t.TempDir())
	ctx := t.Context()

	first, created, err := s.CreateEntry(ctx, NewEntry{ID: idA, Title: "first", Content: "original"})
	if err != nil || !created {
		t.Fatalf("first create: created=%v err=%v", created, err)
	}
	s.now = func() time.Time { return fixedNow.Add(time.Hour) }
	again, created, err := s.CreateEntry(ctx, NewEntry{ID: idA, Title: "second", Content: "different"})
	if err != nil || created {
		t.Fatalf("second create: created=%v err=%v", created, err)
	}
	if again != first {
		t.Errorf("duplicate changed the entry:\n got %+v\nwant %+v", again, first)
	}
	var n int
	s.db.QueryRow(`SELECT count(*) FROM entries`).Scan(&n)
	if n != 1 {
		t.Errorf("%d rows, want 1", n)
	}
}

func TestCreateConcurrentDuplicatesSaveOnce(t *testing.T) {
	s := openStore(t, t.TempDir())
	var wg sync.WaitGroup
	var mu sync.Mutex
	createdCount := 0
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, created, err := s.CreateEntry(t.Context(), NewEntry{ID: idA, Content: "x"})
			if err != nil {
				t.Error(err)
			}
			if created {
				mu.Lock()
				createdCount++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if createdCount != 1 {
		t.Errorf("%d creations reported, want 1", createdCount)
	}
}

func TestCreateValidation(t *testing.T) {
	s := openStore(t, t.TempDir())
	huge := 5000
	cases := map[string]NewEntry{
		"uppercase id":  {ID: strings.ToUpper(idA), Content: "x"},
		"not a uuid":    {ID: "abc", Content: "x"},
		"uuid v4":       {ID: "550e8400-e29b-41d4-a716-446655440000", Content: "x"},
		"urn form":      {ID: "urn:uuid:" + idA, Content: "x"},
		"bad date":      {Content: "x", EntryDate: "2026-02-30"},
		"unpadded date": {Content: "x", EntryDate: "2026-2-3"},
		"offset":        {Content: "x", TZOffsetMin: &huge},
		"long title":    {Content: "x", Title: strings.Repeat("a", maxTitleBytes+1)},
		"long content":  {Content: strings.Repeat("a", maxContentBytes+1)},
		"nul":           {Content: "a\x00b"},
		"invalid utf-8": {Content: "a\xffb"},
	}
	for name, in := range cases {
		_, _, err := s.CreateEntry(t.Context(), in)
		var inv InvalidError
		if !errors.As(err, &inv) {
			t.Errorf("%s: error = %v, want InvalidError", name, err)
		}
	}
}

func TestCreateDefaults(t *testing.T) {
	s := openStore(t, t.TempDir())
	// 10:30 UTC is already the next day at +14:00, which is out of range, so use +13:30.
	tz := 13*60 + 30
	e, _, err := s.CreateEntry(t.Context(), NewEntry{Content: "x", TZOffsetMin: &tz})
	if err != nil {
		t.Fatal(err)
	}
	if e.EntryDate != "2026-12-20" {
		t.Errorf("entry_date = %q, want 2026-12-20 (local date at the offset)", e.EntryDate)
	}
	if e.CreatedAt != "2026-12-19T10:30:00.000Z" || e.UpdatedAt != e.CreatedAt {
		t.Errorf("timestamps = %q, %q", e.CreatedAt, e.UpdatedAt)
	}
	if e.ID == "" || validateID(e.ID) != nil {
		t.Errorf("generated id %q is not a UUIDv7", e.ID)
	}
	if e.TZOffsetMin == nil || *e.TZOffsetMin != tz {
		t.Errorf("tz_offset_min = %v", e.TZOffsetMin)
	}
}

func TestGetNotFound(t *testing.T) {
	s := openStore(t, t.TempDir())
	if _, err := s.GetEntry(t.Context(), idA); !errors.Is(err, ErrNotFound) {
		t.Errorf("error = %v, want ErrNotFound", err)
	}
}

func TestStaleUpdateConflicts(t *testing.T) {
	s := openStore(t, t.TempDir())
	ctx := t.Context()
	e, _, err := s.CreateEntry(ctx, NewEntry{Content: "v1", EntryDate: "2026-12-19"})
	if err != nil {
		t.Fatal(err)
	}

	// Two tabs load the same version. The first save wins.
	tabA, err := s.UpdateEntry(ctx, e.ID, EntryUpdate{Content: "from tab A", EntryDate: "2026-12-19", ExpectedUpdatedAt: e.UpdatedAt})
	if err != nil {
		t.Fatal(err)
	}
	if tabA.UpdatedAt <= e.UpdatedAt {
		t.Errorf("updated_at did not advance: %q -> %q", e.UpdatedAt, tabA.UpdatedAt)
	}
	_, err = s.UpdateEntry(ctx, e.ID, EntryUpdate{Content: "from tab B", EntryDate: "2026-12-19", ExpectedUpdatedAt: e.UpdatedAt})
	if !errors.Is(err, ErrConflict) {
		t.Fatalf("stale update error = %v, want ErrConflict", err)
	}
	got, _ := s.GetEntry(ctx, e.ID)
	if got.Content != "from tab A" {
		t.Errorf("content = %q, stale save overwrote the newer one", got.Content)
	}

	// With the clock frozen the new timestamp still moves forward.
	again, err := s.UpdateEntry(ctx, e.ID, EntryUpdate{Content: "v3", Title: "t", EntryDate: "2026-12-18", ExpectedUpdatedAt: tabA.UpdatedAt})
	if err != nil || again.UpdatedAt <= tabA.UpdatedAt || again.Title != "t" || again.EntryDate != "2026-12-18" {
		t.Errorf("third update: %+v, %v", again, err)
	}
}

func TestUpdateErrors(t *testing.T) {
	s := openStore(t, t.TempDir())
	ctx := t.Context()
	up := EntryUpdate{Content: "x", EntryDate: "2026-12-19", ExpectedUpdatedAt: "2026-12-19T10:30:00.000Z"}
	if _, err := s.UpdateEntry(ctx, idA, up); !errors.Is(err, ErrNotFound) {
		t.Errorf("missing entry: %v, want ErrNotFound", err)
	}
	up.ExpectedUpdatedAt = "yesterday"
	var inv InvalidError
	if _, err := s.UpdateEntry(ctx, idA, up); !errors.As(err, &inv) {
		t.Errorf("bad expected_updated_at: %v, want InvalidError", err)
	}
}

func TestDelete(t *testing.T) {
	s := openStore(t, t.TempDir())
	ctx := t.Context()
	e, _, _ := s.CreateEntry(ctx, NewEntry{Content: "x"})
	if err := s.DeleteEntry(ctx, e.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteEntry(ctx, e.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("second delete: %v, want ErrNotFound", err)
	}
	if _, err := s.GetEntry(ctx, e.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("get after delete: %v", err)
	}
}

func TestListPagesByDateWithKeyset(t *testing.T) {
	s := openStore(t, t.TempDir())
	ctx := t.Context()
	// 25 entries over 4 dates, several per date, inserted in scrambled order.
	var want []string
	for i := 0; i < 25; i++ {
		id := fmt.Sprintf("01930000-0000-7000-8000-%012d", (i*7)%25)
		date := fmt.Sprintf("2026-12-%02d", 10+(i*7)%25/7)
		if _, _, err := s.CreateEntry(ctx, NewEntry{ID: id, Content: "entry " + id, EntryDate: date}); err != nil {
			t.Fatal(err)
		}
		want = append(want, date+" "+id)
	}
	sortDesc(want)

	var got []string
	cursor := ""
	pages := 0
	for {
		page, next, err := s.ListEntries(ctx, 10, cursor)
		if err != nil {
			t.Fatal(err)
		}
		pages++
		for _, e := range page {
			got = append(got, e.EntryDate+" "+e.ID)
		}
		// Changes between pages must not skip or repeat rows after the cursor.
		if pages == 1 {
			if _, _, err := s.CreateEntry(ctx, NewEntry{Content: "newest", EntryDate: "2027-01-01"}); err != nil {
				t.Fatal(err)
			}
		}
		if next == "" {
			break
		}
		cursor = next
	}
	if pages != 3 {
		t.Errorf("%d pages, want 3", pages)
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("order or contents differ\n got %v\nwant %v", got, want)
	}
}

func TestListEmptyAndLimits(t *testing.T) {
	s := openStore(t, t.TempDir())
	page, next, err := s.ListEntries(t.Context(), 0, "")
	if err != nil || page == nil || len(page) != 0 || next != "" {
		t.Errorf("empty list: %v %q %v (page must be non-nil so it encodes as [])", page, next, err)
	}
	var inv InvalidError
	if _, _, err := s.ListEntries(t.Context(), 10, "not-a-cursor"); !errors.As(err, &inv) {
		t.Errorf("bad cursor: %v", err)
	}
}

func TestListSnippetIsShortened(t *testing.T) {
	s := openStore(t, t.TempDir())
	s.CreateEntry(t.Context(), NewEntry{Content: strings.Repeat("é", 500)})
	page, _, err := s.ListEntries(t.Context(), 10, "")
	if err != nil || len(page) != 1 {
		t.Fatal(err)
	}
	if got := len([]rune(page[0].Snippet)); got != 200 {
		t.Errorf("snippet length = %d characters, want 200", got)
	}
}

func sortDesc(s []string) {
	for i := 1; i < len(s); i++ {
		for j := i; j > 0 && s[j] > s[j-1]; j-- {
			s[j], s[j-1] = s[j-1], s[j]
		}
	}
}

// Open is for existing databases only: a missing file may mean a damaged data
// folder, so it must never be answered by making a new empty journal.
func TestOpenNeverCreates(t *testing.T) {
	dir := t.TempDir()
	if _, err := Open(t.Context(), dir, nil); !errors.Is(err, ErrNoDatabase) {
		t.Fatalf("Open on an empty folder = %v", err)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Errorf("Open created %d files", len(entries))
	}
	// An empty file is not a database either, and is left as it is.
	if err := os.WriteFile(filepath.Join(dir, DBFile), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(t.Context(), dir, nil); !errors.Is(err, ErrNoDatabase) {
		t.Fatalf("Open on an empty file = %v", err)
	}
	if fi, _ := os.Stat(filepath.Join(dir, DBFile)); fi.Size() != 0 {
		t.Error("the empty file was written to")
	}
}

func TestCreateMakesAMigratedDatabaseAndRefusesToOverwrite(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "new.db")
	key := make([]byte, sqlite.KeyLen)
	rand.Read(key)
	if err := Create(t.Context(), path, key); err != nil {
		t.Fatal(err)
	}
	for _, side := range []string{"-wal", "-shm"} {
		if _, err := os.Stat(path + side); err == nil {
			t.Errorf("a %s file was left behind", side)
		}
	}
	if err := Create(t.Context(), path, key); err == nil {
		t.Fatal("Create over an existing file succeeded")
	}
	if err := os.Rename(path, filepath.Join(dir, DBFile)); err != nil {
		t.Fatal(err)
	}
	s, err := Open(t.Context(), dir, key)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if v := userVersion(t, s); v < 1 {
		t.Errorf("user_version = %d", v)
	}
	if _, err := Open(t.Context(), dir, nil); err == nil {
		t.Error("an encrypted database opened without a key")
	}
}
