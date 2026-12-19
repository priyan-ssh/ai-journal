package vault

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/priyan-ssh/ai-journal/internal/sqlite"
	"github.com/priyan-ssh/ai-journal/internal/store"
)

const (
	marker   = "zebrafish-lighthouse"
	testPass = "correct horse battery staple"
	newPass  = "another quiet purple umbrella"
)

// testKDF is the smallest allowed setting, so tests stay quick under -race.
var testKDF = &KDFParams{MemoryKiB: minMemoryKiB, Iterations: 1, Parallelism: 2}

type logBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *logBuf) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *logBuf) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func newClock() *fakeClock { return &fakeClock{t: time.Date(2026, 12, 19, 9, 0, 0, 0, time.UTC)} }

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

func newMgr(t *testing.T, dir string, mods ...func(*Options)) (*Manager, *logBuf) {
	t.Helper()
	logs := &logBuf{}
	o := Options{
		Logger:       slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
		KDF:          testKDF,
		CheckEvery:   time.Hour, // tests call the idle check themselves
		DrainTimeout: 2 * time.Second,
	}
	for _, mod := range mods {
		mod(&o)
	}
	m, err := New(t.Context(), dir, o)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { m.Shutdown(context.Background()) })
	return m, logs
}

// setupEncrypted runs both steps of encrypted setup and returns the recovery
// key as shown to the owner.
func setupEncrypted(t *testing.T, m *Manager, pass string) string {
	t.Helper()
	return twoStep(t, m, false, pass)
}

func twoStep(t *testing.T, m *Manager, encrypt bool, pass string) string {
	t.Helper()
	p, err := m.Begin(encrypt, []byte(pass))
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	shown := string(p.RecoveryKey)
	if _, err := m.Confirm(t.Context(), encrypt, p.Token, groupsOf(shown, p.ConfirmGroups)); err != nil {
		t.Fatalf("confirm: %v", err)
	}
	return shown
}

// groupsOf picks the groups the owner is asked to retype out of the shown key.
func groupsOf(shown string, which [2]int) [][]byte {
	parts := strings.Split(shown, "-")
	return [][]byte{[]byte(parts[which[0]-1]), []byte(parts[which[1]-1])}
}

func unlock(t *testing.T, m *Manager, pass string) error {
	t.Helper()
	return m.Unlock(t.Context(), Credential{Passphrase: []byte(pass)})
}

func unlockRecovery(t *testing.T, m *Manager, key string) error {
	t.Helper()
	return m.Unlock(t.Context(), Credential{RecoveryKey: []byte(key)})
}

func wantState(t *testing.T, m *Manager, want State) {
	t.Helper()
	if got := m.Status().State; got != want {
		t.Fatalf("state = %q, want %q (problem: %+v)", got, want, m.Status().Problem)
	}
}

// journalData is what seedPlain wrote, for comparing after a migration.
type journalData struct {
	entries map[string]store.Entry
	summary sqlite.Summary
}

// seedPlain fills the open plain journal: see seed.
func seedPlain(t *testing.T, m *Manager, dir string) journalData {
	t.Helper()
	d, err := seed(t.Context(), m, dir)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func seedChild(ctx context.Context, m *Manager, dir string) {
	if _, err := seed(ctx, m, dir); err != nil {
		fmt.Fprintln(os.Stderr, "seed:", err)
		os.Exit(3)
	}
}

func mustCheck(t *testing.T, path string, key []byte) sqlite.Summary {
	t.Helper()
	s, err := sqlite.Check(t.Context(), path, key)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// seed writes entries with unicode text, and rows in the other tables through
// a second connection. The manager keeps the database open meanwhile, so the
// write-ahead log is not merged yet. It also makes a plain pre-migration copy,
// like the ones the store makes.
func seed(ctx context.Context, m *Manager, dir string) (journalData, error) {
	want := journalData{entries: map[string]store.Entry{}}
	lctx, st, release, err := m.Acquire(ctx)
	if err != nil {
		return want, err
	}
	texts := []string{
		"A quiet morning. " + marker,
		"Ünïcödé: naïve café, 日本語のメモ, עברית, 🌸🌸. " + marker,
		"Line one\nLine two\n\n    indented " + marker,
		strings.Repeat("long entry body "+marker+". ", 300),
		"short",
	}
	var first string
	for i, c := range texts {
		e, _, err := st.CreateEntry(lctx, store.NewEntry{Title: fmt.Sprintf("Title %d %s", i, marker), Content: c, EntryDate: "2026-12-1" + fmt.Sprint(i)})
		if err != nil {
			release()
			return want, err
		}
		want.entries[e.ID] = e
		first = e.ID
	}
	release()

	raw, err := sqlite.Open(ctx, filepath.Join(dir, store.DBFile), nil)
	if err != nil {
		return want, err
	}
	defer raw.Close() // the manager's connections keep the log, so it stays unmerged
	for _, q := range []string{
		`INSERT INTO mood_logs (id, logged_at, score, emotions, note, entry_id) VALUES ('m1', '2026-12-18T08:00:00.000Z', 4, '["calm","日本"]', 'mood note ` + marker + `', '` + first + `')`,
		`INSERT INTO mood_logs (id, logged_at, score) VALUES ('m2', '2026-12-18T09:00:00.000Z', 2)`,
		`INSERT INTO tags (entry_id, tag, source) VALUES ('` + first + `', 'ünï-tag', 'user')`,
		`INSERT INTO settings (key, value) VALUES ('k', 'v ` + marker + `')`,
		`INSERT INTO drafts (id, entry_id, title, content, updated_at) VALUES ('d1', '` + first + `', 't', 'draft ` + marker + `', '2026-12-18T10:00:00.000Z')`,
	} {
		if _, err := raw.ExecContext(ctx, q); err != nil {
			return want, fmt.Errorf("%s: %w", q, err)
		}
	}
	if _, err := raw.ExecContext(ctx, `VACUUM INTO ?`, filepath.Join(dir, "journal.pre-v0.20261218T080000Z.db")); err != nil {
		return want, err
	}
	want.summary, err = sqlite.Check(ctx, filepath.Join(dir, store.DBFile), nil)
	if err != nil {
		return want, err
	}
	if want.summary.Counts["entries"] != 5 || want.summary.Counts["mood_logs"] != 2 || want.summary.UserVersion < 1 {
		return want, fmt.Errorf("seed summary looks wrong: %+v", want.summary)
	}
	return want, nil
}

// verifyData checks that the open journal holds exactly what was seeded.
func verifyData(t *testing.T, m *Manager, want journalData) {
	t.Helper()
	ctx, st, release, err := m.Acquire(t.Context())
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	defer release()
	page, _, err := st.ListEntries(ctx, 100, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(page) != len(want.entries) {
		t.Fatalf("%d entries, want %d", len(page), len(want.entries))
	}
	for id, w := range want.entries {
		got, err := st.GetEntry(ctx, id)
		if err != nil || got != w && (got.Title != w.Title || got.Content != w.Content || got.EntryDate != w.EntryDate) {
			t.Errorf("entry %s differs after migration: %v", id, err)
		}
	}
	m.mu.Lock()
	var key []byte
	if m.key != nil {
		key = m.key.Bytes()
	}
	m.mu.Unlock()
	got, err := sqlite.Check(ctx, filepath.Join(m.dir, store.DBFile), key)
	if err != nil {
		t.Fatal(err)
	}
	if err := want.summary.Equal(got); err != nil {
		t.Errorf("tables differ: %v", err)
	}
}

// scanFiles returns the names of files in dir that contain text, or start
// like a plain SQLite database.
func scanFiles(t *testing.T, dir, text string) (found []string) {
	t.Helper()
	err := filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		if bytes.Contains(b, []byte(text)) || bytes.HasPrefix(b, []byte(plainHeader)) {
			found = append(found, filepath.Base(p))
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return found
}

func names(t *testing.T, dir string) []string {
	t.Helper()
	es, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range es {
		out = append(out, e.Name())
	}
	return out
}
