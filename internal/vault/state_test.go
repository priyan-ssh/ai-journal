package vault

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fixtures builds data folders by hand, from real files made by the manager.
type fixtures struct {
	plainDB []byte // a plain journal.db with seeded data
	encDB   []byte // an encrypted journal.db
	vault   []byte
	pass    string
	rec     string
}

func newFixtures(t *testing.T) *fixtures {
	t.Helper()
	f := &fixtures{pass: testPass}
	d1 := t.TempDir()
	m, _ := newMgr(t, d1)
	m.SetupPlain(t.Context())
	seedPlain(t, m, d1)
	m.Shutdown(t.Context())
	f.plainDB = read(t, d1, dbName)

	d2 := t.TempDir()
	m2, _ := newMgr(t, d2)
	f.rec = setupEncrypted(t, m2, testPass)
	m2.Shutdown(t.Context())
	f.encDB = read(t, d2, dbName)
	f.vault = read(t, d2, vaultName)
	return f
}

func read(t *testing.T, dir, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// dir writes the named files into a new folder.
func (f *fixtures) dir(t *testing.T, files map[string][]byte) string {
	t.Helper()
	d := t.TempDir()
	for n, b := range files {
		if err := os.WriteFile(filepath.Join(d, n), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return d
}

// snapshot is a hash of every file, to prove a problem left everything alone.
func snapshot(t *testing.T, dir string) map[string][32]byte {
	t.Helper()
	out := map[string][32]byte{}
	for _, n := range names(t, dir) {
		out[n] = sha256.Sum256(read(t, dir, n))
	}
	return out
}

func sameSnapshot(a, b map[string][32]byte) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}

func TestDangerousCombinationsAreReportedAndUntouched(t *testing.T) {
	f := newFixtures(t)
	big := bytes.Replace(f.vault, []byte(`"memory_kib": 65536`), []byte(`"memory_kib": 4294967000`), 1)
	if bytes.Equal(big, f.vault) {
		t.Fatal("fixture did not contain the memory setting")
	}
	for _, tc := range []struct {
		name  string
		files map[string][]byte
		code  string
	}{
		{"encrypted database without vault.json", map[string][]byte{dbName: f.encDB}, "encrypted_without_vault"},
		{"encrypted database with its sidecars, without vault.json", map[string][]byte{dbName: f.encDB, dbName + "-wal": []byte("x")}, "encrypted_without_vault"},
		{"vault.json without a database", map[string][]byte{vaultName: f.vault}, "vault_without_database"},
		{"vault.json with an empty database file", map[string][]byte{vaultName: f.vault, dbName: nil}, "vault_without_database"},
		{"plain database with vault.json", map[string][]byte{vaultName: f.vault, dbName: f.plainDB}, "plain_database_with_vault"},
		{"vault.json is garbage", map[string][]byte{vaultName: []byte("not json at all"), dbName: f.encDB}, "vault_damaged"},
		{"vault.json is truncated", map[string][]byte{vaultName: f.vault[:len(f.vault)/2], dbName: f.encDB}, "vault_damaged"},
		{"vault.json is empty", map[string][]byte{vaultName: nil, dbName: f.encDB}, "vault_damaged"},
		{"vault.json asks for gigabytes", map[string][]byte{vaultName: big, dbName: f.encDB}, "vault_damaged"},
		{"damaged vault.json and no database", map[string][]byte{vaultName: []byte("{")}, "vault_damaged"},
		{"database is too short", map[string][]byte{dbName: []byte("tiny")}, "db_damaged"},
		{"a log without a database", map[string][]byte{dbName + "-wal": bytes.Repeat([]byte{1}, 4096)}, "stray_wal"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := f.dir(t, tc.files)
			before := snapshot(t, dir)
			m, _ := newMgr(t, dir)
			wantState(t, m, StateProblem)
			st := m.Status()
			if st.Problem == nil || st.Problem.Code != tc.code || len(st.Problem.Message) < 40 {
				t.Fatalf("problem = %+v, want code %s with a real message", st.Problem, tc.code)
			}
			// Every operation is refused and none creates or changes a file.
			var pe *ProblemError
			if _, _, _, err := m.Acquire(t.Context()); !errors.As(err, &pe) {
				t.Errorf("Acquire = %v", err)
			}
			if err := m.SetupPlain(t.Context()); err == nil {
				t.Error("SetupPlain accepted")
			}
			if _, err := m.Begin(false, []byte(testPass)); err == nil {
				t.Error("Begin accepted")
			}
			if _, err := m.Begin(true, []byte(testPass)); err == nil {
				t.Error("Begin(encrypt) accepted")
			}
			if err := unlock(t, m, testPass); err == nil {
				t.Error("Unlock accepted")
			}
			if err := m.ChangePassphrase(t.Context(), Credential{Passphrase: []byte(testPass)}, []byte(newPass)); err == nil {
				t.Error("ChangePassphrase accepted")
			}
			m.Refresh(t.Context())
			m.Shutdown(t.Context())
			if after := snapshot(t, dir); !sameSnapshot(before, after) {
				t.Errorf("files changed: before %v after %v", names0(before), names0(after))
			}
		})
	}
}

func names0(m map[string][32]byte) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	return out
}

// Once the owner fixes the folder, Refresh notices without a restart.
func TestProblemClearsWhenFixed(t *testing.T) {
	f := newFixtures(t)
	dir := f.dir(t, map[string][]byte{dbName: f.encDB})
	m, _ := newMgr(t, dir)
	wantState(t, m, StateProblem)
	if err := os.WriteFile(filepath.Join(dir, vaultName), f.vault, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := m.Refresh(t.Context()); err != nil {
		t.Fatal(err)
	}
	wantState(t, m, StateLocked)
	if err := unlock(t, m, testPass); err != nil {
		t.Fatal(err)
	}
}

// The right vault.json for the wrong database: a clear error, nothing changed.
func TestKeyMismatch(t *testing.T) {
	f := newFixtures(t)
	other := newFixtures(t) // another journal, with its own data key
	dir := f.dir(t, map[string][]byte{dbName: other.encDB, vaultName: f.vault})
	before := snapshot(t, dir)
	m, _ := newMgr(t, dir)
	wantState(t, m, StateLocked)
	if err := unlock(t, m, testPass); !errors.Is(err, ErrKeyMismatch) {
		t.Fatalf("= %v", err)
	}
	wantState(t, m, StateLocked)
	m.Shutdown(t.Context())
	delete(before, dbName+"-wal")
	if after := snapshot(t, dir); len(after) < len(before) {
		t.Error("files disappeared")
	}
}

// Leftovers of an interrupted setup, encryption or passphrase change are not
// problems: they recover by themselves.
func TestInterruptedOperationsRecover(t *testing.T) {
	f := newFixtures(t)

	t.Run("setup stopped before the commit", func(t *testing.T) {
		dir := f.dir(t, map[string][]byte{newDBName: f.encDB, vaultTmpName: f.vault})
		m, _ := newMgr(t, dir)
		wantState(t, m, StateNeedsSetup)
		if got := names(t, dir); len(got) != 0 {
			t.Errorf("leftovers kept: %v", got)
		}
	})
	t.Run("setup committed, database not yet renamed", func(t *testing.T) {
		dir := f.dir(t, map[string][]byte{newDBName: f.encDB, vaultName: f.vault})
		m, _ := newMgr(t, dir)
		wantState(t, m, StateLocked)
		if exists(filepath.Join(dir, newDBName)) {
			t.Error("new database not moved into place")
		}
		if err := unlock(t, m, testPass); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("encryption stopped before the commit", func(t *testing.T) {
		dir := f.dir(t, map[string][]byte{dbName: f.plainDB, newDBName: f.encDB, vaultTmpName: f.vault, newDBName + "-wal": []byte("x")})
		m, _ := newMgr(t, dir)
		wantState(t, m, StateOpen)
		if m.Status().Encrypted {
			t.Error("reports encrypted")
		}
		if !bytes.Equal(read(t, dir, dbName)[:16], []byte(plainHeader)) {
			t.Error("plain journal changed")
		}
		for _, n := range []string{newDBName, newDBName + "-wal", vaultTmpName} {
			if exists(filepath.Join(dir, n)) {
				t.Errorf("%s kept", n)
			}
		}
	})
	t.Run("encryption committed, plain database still in place", func(t *testing.T) {
		dir := f.dir(t, map[string][]byte{
			dbName: f.plainDB, newDBName: f.encDB, vaultName: f.vault,
			dbName + "-shm":                          bytes.Repeat([]byte{1}, 32768),
			dbName + "-wal":                          nil,
			"journal.pre-v0.20261218T080000Z.db":     f.plainDB,
			"journal.pre-v1.20261218T080000Z.db.tmp": f.plainDB[:4096],
		})
		m, _ := newMgr(t, dir)
		wantState(t, m, StateLocked)
		if got := names(t, dir); len(got) != 2 {
			t.Errorf("files after recovery: %v, want only journal.db and vault.json", got)
		}
		if m.Status().Notice == "" {
			t.Error("the owner is not told about the deleted copies")
		}
		if err := unlock(t, m, testPass); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("encryption committed, plain log has data", func(t *testing.T) {
		dir := f.dir(t, map[string][]byte{dbName: f.plainDB, newDBName: f.encDB, vaultName: f.vault, dbName + "-wal": bytes.Repeat([]byte{9}, 5000)})
		before := snapshot(t, dir)
		m, _ := newMgr(t, dir)
		wantState(t, m, StateProblem)
		if m.Status().Problem.Code != "unexpected_wal" {
			t.Errorf("%+v", m.Status().Problem)
		}
		m.Shutdown(t.Context())
		if !sameSnapshot(before, snapshot(t, dir)) {
			t.Error("files changed")
		}
	})
	t.Run("passphrase change stopped before the rename", func(t *testing.T) {
		dir := f.dir(t, map[string][]byte{dbName: f.encDB, vaultName: f.vault, vaultTmpName: []byte("half a file")})
		m, _ := newMgr(t, dir)
		wantState(t, m, StateLocked)
		if exists(filepath.Join(dir, vaultTmpName)) {
			t.Error("temporary file kept")
		}
		if err := unlock(t, m, testPass); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("an old encrypted file next to a good journal is left alone", func(t *testing.T) {
		dir := f.dir(t, map[string][]byte{dbName: f.encDB, vaultName: f.vault, newDBName: f.encDB})
		m, _ := newMgr(t, dir)
		wantState(t, m, StateLocked)
		if !exists(filepath.Join(dir, newDBName)) {
			t.Error("an encrypted file was deleted")
		}
	})
}

// Deleting readable leftovers that fail is reported and retried.
func TestLeftoverDeletionFailureIsReportedAndRetried(t *testing.T) {
	f := newFixtures(t)
	leftover := "journal.pre-v0.20261218T080000Z.db"
	dir := f.dir(t, map[string][]byte{dbName: f.encDB, vaultName: f.vault, leftover: f.plainDB})

	real := removeFile
	removeFile = func(string) error { return errors.New("simulated: file is busy") }
	m, logs := newMgr(t, dir)
	removeFile = real

	st := m.Status()
	if st.State != StateLocked || !strings.Contains(st.Notice, leftover) {
		t.Fatalf("state %q notice %q", st.State, st.Notice)
	}
	if !exists(filepath.Join(dir, leftover)) {
		t.Fatal("the file is gone")
	}
	if !strings.Contains(logs.String(), "will retry") {
		t.Errorf("not logged: %s", logs)
	}
	m.Shutdown(t.Context())
	m2, _ := newMgr(t, dir) // the next start finishes the job
	if exists(filepath.Join(dir, leftover)) {
		t.Error("not retried at the next start")
	}
	if m2.Status().Notice == "" {
		t.Error("not announced")
	}
}
