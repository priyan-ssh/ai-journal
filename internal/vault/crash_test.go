package vault

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/priyan-ssh/ai-journal/internal/media"
	"github.com/priyan-ssh/ai-journal/internal/store"
)

// Crash tests run the real steps in a child process, which kills itself with
// SIGKILL at a named step: no deferred code, no flushing, no clean shutdown.
// (SIGKILL does not lose data already handed to the kernel, so this proves
// the order of steps, not the fsync calls: those are checked by reading the code.)
//
// The test binary is the child: TestMain runs childMain when AIJ_CHILD is set.

func TestMain(m *testing.M) {
	if op := os.Getenv("AIJ_CHILD"); op != "" {
		childMain(op)
		return
	}
	os.Exit(m.Run())
}

func killSelf() { syscall.Kill(os.Getpid(), syscall.SIGKILL); select {} }

func childMain(op string) {
	dir, crashAt, out := os.Getenv("AIJ_DIR"), os.Getenv("AIJ_CRASH_AT"), os.Getenv("AIJ_OUT")
	fail := func(err error) { fmt.Fprintln(os.Stderr, "child:", err); os.Exit(3) }
	ctx := context.Background()
	m, err := New(ctx, dir, Options{
		KDF: testKDF,
		step: func(s string) {
			if s == crashAt {
				killSelf()
			}
		},
	})
	if err != nil {
		fail(err)
	}
	switch op {
	case "seed":
		// A populated plain journal whose log is never checkpointed: the
		// process dies with the database open.
		if err := m.SetupPlain(ctx); err != nil {
			fail(err)
		}
		seedChild(ctx, m, dir)
		killSelf()
	case "plain":
		if err := m.SetupPlain(ctx); err != nil {
			fail(err)
		}
	case "setup", "encrypt":
		p, err := m.Begin(op == "encrypt", []byte(testPass))
		if err != nil {
			fail(err)
		}
		os.WriteFile(out, p.RecoveryKey, 0o600) // what the owner saw
		if _, err := m.Confirm(ctx, op == "encrypt", p.Token, groupsOf(string(p.RecoveryKey), p.ConfirmGroups)); err != nil {
			fail(err)
		}
	case "passwd":
		if err := m.ChangePassphrase(ctx, Credential{Passphrase: []byte(testPass)}, []byte(newPass)); err != nil {
			fail(err)
		}
	default:
		fail(errors.New("unknown op"))
	}
	// Reaching here means the crash step never ran.
	os.Exit(0)
}

type crashCase struct {
	op        string
	step      string
	committed bool // vault.json is in place when the process dies
}

func runChild(t *testing.T, dir, op, crashAt, out string) (killed bool, stderr string) {
	t.Helper()
	cmd := exec.Command(os.Args[0])
	cmd.Env = append(os.Environ(), "AIJ_CHILD="+op, "AIJ_DIR="+dir, "AIJ_CRASH_AT="+crashAt, "AIJ_OUT="+out)
	var eb bytes.Buffer
	cmd.Stderr = &eb
	err := cmd.Run()
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		ws := ee.Sys().(syscall.WaitStatus)
		return ws.Signaled() && ws.Signal() == syscall.SIGKILL, eb.String()
	}
	if err != nil {
		t.Fatal(err)
	}
	return false, eb.String()
}

func seedDir(t *testing.T) (dir string, want journalData) {
	t.Helper()
	dir = t.TempDir()
	if killed, se := runChild(t, dir, "seed", "", ""); !killed {
		t.Fatalf("seed child was not killed: %s", se)
	}
	// The log really is unmerged: that is the point of the seed.
	wal, err := os.Stat(filepath.Join(dir, dbName+"-wal"))
	if err != nil || wal.Size() == 0 {
		t.Fatalf("no unmerged write-ahead log after the crash: %v", err)
	}
	// Reading the expected data merges the log, so work on a copy.
	cp := t.TempDir()
	copyDir(t, dir, cp)
	m, _ := newMgr(t, cp)
	wantState(t, m, StateOpen)
	ctx, st, rel, err := m.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	want = journalData{entries: map[string]store.Entry{}, photos: map[string][3][]byte{}}
	files := media.NewFiles(cp)
	page, _, _ := st.ListEntries(ctx, 100, "")
	for _, s := range page {
		e, err := st.GetEntry(ctx, s.ID)
		if err != nil {
			t.Fatal(err)
		}
		want.entries[e.ID] = e
		ms, err := st.ListMedia(ctx, store.MediaOf{EntryID: e.ID})
		if err != nil {
			t.Fatal(err)
		}
		for _, row := range ms {
			var d [3][]byte
			for k, kind := range []media.Kind{media.KindOriginal, media.KindScreen, media.KindThumb} {
				if d[k], err = files.Read(kind, row.ID, [3]media.Ref{row.Original, row.Screen, row.Thumb}[k], nil); err != nil {
					t.Fatal(err)
				}
			}
			want.photos[row.ID] = d
		}
	}
	if ms, _ := st.ListMedia(ctx, store.MediaOf{DraftID: "0193abcd-0000-7000-8000-0000000000d2"}); len(ms) != 1 {
		t.Fatalf("the draft's photo is missing: %d", len(ms))
	} else {
		row := ms[0]
		var d [3][]byte
		for k, kind := range []media.Kind{media.KindOriginal, media.KindScreen, media.KindThumb} {
			d[k], _ = files.Read(kind, row.ID, [3]media.Ref{row.Original, row.Screen, row.Thumb}[k], nil)
		}
		want.photos[row.ID] = d
	}
	if len(want.photos) != 5 {
		t.Fatalf("%d photos seeded, want 5", len(want.photos))
	}
	rel()
	want.summary = mustCheck(t, filepath.Join(cp, dbName), nil)
	if len(want.entries) != 5 || want.summary.Counts["mood_logs"] != 2 {
		t.Fatalf("the crashed journal lost data before any migration: %d entries, %+v", len(want.entries), want.summary.Counts)
	}
	m.Shutdown(t.Context())
	return dir, want
}

func copyDir(t *testing.T, from, to string) {
	t.Helper()
	for _, n := range names(t, from) {
		if fi, err := os.Stat(filepath.Join(from, n)); err == nil && fi.IsDir() {
			if err := os.MkdirAll(filepath.Join(to, n), 0o700); err != nil {
				t.Fatal(err)
			}
			copyDir(t, filepath.Join(from, n), filepath.Join(to, n))
			continue
		}
		if err := os.WriteFile(filepath.Join(to, n), read(t, from, n), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func TestCrashDuringEncrypt(t *testing.T) {
	for _, tc := range []crashCase{
		{"encrypt", "plain-closed", false},
		{"encrypt", "exported", false},
		{"encrypt", "media-file-written", false},
		{"encrypt", "media-copied", false},
		{"encrypt", "verified", false},
		{"encrypt", "vault-tmp-written", false},
		{"encrypt", "vault-committed", true},
		{"encrypt", "sidecars-removed", true},
		{"encrypt", "media-old-moved", true},
		{"encrypt", "media-new-moved", true},
		{"encrypt", "db-installed", true},
		{"encrypt", "leftover-removed", true},
		{"encrypt", "photo-leftover-removed", true},
	} {
		t.Run(tc.step, func(t *testing.T) {
			dir, want := seedDir(t)
			out := filepath.Join(t.TempDir(), "recovery-key")
			if killed, se := runChild(t, dir, "encrypt", tc.step, out); !killed {
				t.Fatalf("child was not killed at %s: %s", tc.step, se)
			}
			m, _ := newMgr(t, dir)
			if !tc.committed {
				// The complete old state: plain, open, every row there.
				wantState(t, m, StateOpen)
				if m.Status().Encrypted {
					t.Fatal("reports encrypted")
				}
				verifyData(t, m, want)
				for _, d := range []string{"media.new", "thumbs.new", "media.old", "thumbs.old"} {
					if exists(filepath.Join(dir, d)) {
						t.Errorf("%s kept", d)
					}
				}
				if exists(filepath.Join(dir, newDBName)) || exists(filepath.Join(dir, vaultName)) || exists(filepath.Join(dir, vaultTmpName)) {
					t.Errorf("leftovers kept: %v", names(t, dir))
				}
				// And the owner can simply try again.
				twoStep(t, m, true, testPass)
				verifyData(t, m, want)
				m.Lock(t.Context())
			} else {
				// The complete new state: locked, and both secrets open it.
				wantState(t, m, StateLocked)
				rec, _ := os.ReadFile(out)
				if err := unlock(t, m, testPass); err != nil {
					t.Fatalf("passphrase: %v", err)
				}
				verifyData(t, m, want)
				m.Lock(t.Context())
				if err := unlockRecovery(t, m, string(rec)); err != nil {
					t.Fatalf("recovery key: %v", err)
				}
				verifyData(t, m, want)
				m.Lock(t.Context())
			}
			// Either way the journal ends up encrypted with nothing readable.
			if found := scanFiles(t, dir, marker); len(found) != 0 {
				t.Errorf("readable data in %v", found)
			}
			for _, n := range names(t, dir) {
				if strings.HasPrefix(n, "journal.pre-v") || n == newDBName || n == vaultTmpName || strings.HasSuffix(n, ".old") || strings.HasSuffix(n, ".new") {
					t.Errorf("leftover %s", n)
				}
			}
			if found := scanPlainImages(t, dir); len(found) != 0 {
				t.Errorf("plain photo files in %v", found)
			}
		})
	}
}

func TestCrashDuringSetup(t *testing.T) {
	for _, tc := range []crashCase{
		{"setup", "new-db-ready", false},
		{"setup", "vault-tmp-written", false},
		{"setup", "vault-committed", true},
		{"setup", "sidecars-removed", true},
		{"setup", "db-installed", true},
	} {
		t.Run(tc.step, func(t *testing.T) {
			dir := t.TempDir()
			out := filepath.Join(t.TempDir(), "recovery-key")
			if killed, se := runChild(t, dir, "setup", tc.step, out); !killed {
				t.Fatalf("child was not killed at %s: %s", tc.step, se)
			}
			m, _ := newMgr(t, dir)
			if !tc.committed {
				wantState(t, m, StateNeedsSetup)
				if got := names(t, dir); len(got) != 0 {
					t.Errorf("leftovers kept: %v", got)
				}
				setupEncrypted(t, m, testPass) // and setup can simply be done again
				return
			}
			wantState(t, m, StateLocked)
			rec, _ := os.ReadFile(out)
			if err := unlock(t, m, testPass); err != nil {
				t.Fatal(err)
			}
			verifyEntryCount(t, m, 0)
			m.Lock(t.Context())
			if err := unlockRecovery(t, m, string(rec)); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestCrashDuringPlainSetup(t *testing.T) {
	for _, step := range []string{"new-db-ready", "db-installed"} {
		t.Run(step, func(t *testing.T) {
			dir := t.TempDir()
			cmd := exec.Command(os.Args[0])
			cmd.Env = append(os.Environ(), "AIJ_CHILD=plain", "AIJ_DIR="+dir, "AIJ_CRASH_AT="+step)
			err := cmd.Run()
			var ee *exec.ExitError
			if !errors.As(err, &ee) || ee.Sys().(syscall.WaitStatus).Signal() != syscall.SIGKILL {
				t.Fatalf("not killed: %v", err)
			}
			m, _ := newMgr(t, dir)
			if step == "new-db-ready" {
				wantState(t, m, StateNeedsSetup)
				if err := m.SetupPlain(t.Context()); err != nil {
					t.Fatal(err)
				}
			}
			wantState(t, m, StateOpen)
			verifyEntryCount(t, m, 0)
		})
	}
}

func TestCrashDuringPassphraseChange(t *testing.T) {
	for _, step := range []string{"vault-tmp-written", "vault-committed"} {
		t.Run(step, func(t *testing.T) {
			dir := t.TempDir()
			m, _ := newMgr(t, dir)
			rec := setupEncrypted(t, m, testPass)
			m.Shutdown(t.Context())

			if killed, se := runChild(t, dir, "passwd", step, ""); !killed {
				t.Fatalf("child was not killed: %s", se)
			}
			m2, _ := newMgr(t, dir)
			wantState(t, m2, StateLocked)
			// Exactly one of the two passphrases works, never neither.
			oldErr, newErr := unlock(t, m2, testPass), error(nil)
			if oldErr == nil {
				m2.Lock(t.Context())
			}
			newErr = unlock(t, m2, newPass)
			if (oldErr == nil) == (newErr == nil) {
				t.Fatalf("old: %v, new: %v; want exactly one to work", oldErr, newErr)
			}
			if (step == "vault-committed") != (newErr == nil) {
				t.Errorf("at %s: old %v, new %v", step, oldErr, newErr)
			}
			if newErr == nil {
				m2.Lock(t.Context())
			}
			if err := unlockRecovery(t, m2, rec); err != nil {
				t.Fatalf("recovery key: %v", err)
			}
		})
	}
}
