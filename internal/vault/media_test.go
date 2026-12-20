package vault

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/priyan-ssh/ai-journal/internal/media"
	"github.com/priyan-ssh/ai-journal/internal/store"
)

func plainWithPhotos(t *testing.T) (*Manager, string, journalData) {
	t.Helper()
	dir := t.TempDir()
	m, _ := newMgr(t, dir)
	if err := m.SetupPlain(t.Context()); err != nil {
		t.Fatal(err)
	}
	return m, dir, seedPlain(t, m, dir)
}

func TestEncryptWithPhotos(t *testing.T) {
	m, dir, want := plainWithPhotos(t)
	if len(want.photos) != 5 {
		t.Fatalf("%d photos", len(want.photos))
	}
	// Control: the scan does see the plain photos.
	if found := scanPlainImages(t, dir); len(found) != 15 {
		t.Fatalf("control found %d plain image files, want 15", len(found))
	}
	twoStep(t, m, true, testPass)
	verifyData(t, m, want)
	// Every photo file got a new name, and nothing plain is left.
	if found := scanPlainImages(t, dir); len(found) != 0 {
		t.Errorf("plain images: %v", found)
	}
	for _, n := range []string{"media.new", "thumbs.new", "media.old", "thumbs.old"} {
		if exists(filepath.Join(dir, n)) {
			t.Errorf("%s left", n)
		}
	}
	m.Lock(t.Context())
	if found := scanFiles(t, dir, marker); len(found) != 0 {
		t.Errorf("readable data in %v", found)
	}
	for _, d := range []string{media.MediaDir, media.ThumbsDir} {
		fi, err := os.Stat(filepath.Join(dir, d))
		if err != nil || fi.Mode().Perm() != 0o700 {
			t.Errorf("%s: %v %v", d, fi, err)
		}
		es, _ := os.ReadDir(filepath.Join(dir, d))
		for _, e := range es {
			if info, _ := e.Info(); info.Mode().Perm() != 0o600 {
				t.Errorf("%s/%s mode %v", d, e.Name(), info.Mode())
			}
		}
	}
	// A restart reads them again through the passphrase.
	m2, _ := newMgr(t, dir)
	if err := unlock(t, m2, testPass); err != nil {
		t.Fatal(err)
	}
	verifyPhotos(t, m2, want)
}

func TestEncryptRefusesWhatItCannotCarryOver(t *testing.T) {
	for name, damage := range map[string]func(t *testing.T, dir string, want journalData){
		"missing file": func(t *testing.T, dir string, _ journalData) {
			es, _ := os.ReadDir(filepath.Join(dir, media.ThumbsDir))
			os.Remove(filepath.Join(dir, media.ThumbsDir, es[0].Name()))
		},
		"changed file": func(t *testing.T, dir string, _ journalData) {
			es, _ := os.ReadDir(filepath.Join(dir, media.MediaDir))
			p := filepath.Join(dir, media.MediaDir, es[0].Name())
			b, _ := os.ReadFile(p)
			b[len(b)-1] ^= 1
			os.WriteFile(p, b, 0o600)
		},
		"stray file": func(t *testing.T, dir string, _ journalData) {
			os.WriteFile(filepath.Join(dir, media.MediaDir, strings.Repeat("ab", 16)), []byte("\xFF\xD8\xFF stray"), 0o600)
		},
	} {
		t.Run(name, func(t *testing.T) {
			m, dir, want := plainWithPhotos(t)
			damage(t, dir, want)
			p, err := m.Begin(true, []byte(testPass))
			if err != nil {
				t.Fatal(err)
			}
			_, err = m.Confirm(t.Context(), true, p.Token, groupsOf(string(p.RecoveryKey), p.ConfirmGroups))
			if !errors.Is(err, ErrPhotosDamaged) && !errors.Is(err, ErrStrayPhotos) {
				t.Fatalf("err = %v", err)
			}
			// Nothing changed: still plain, nothing half-built.
			if m.Status().Encrypted || exists(filepath.Join(dir, vaultName)) {
				t.Error("encrypted anyway")
			}
			for _, n := range names(t, dir) {
				if strings.HasSuffix(n, ".new") || n == newDBName {
					t.Errorf("leftover %s", n)
				}
			}
			if _, st, rel, err := m.Acquire(t.Context()); err != nil {
				t.Fatalf("journal unusable: %v", err)
			} else {
				_ = st
				rel()
			}
		})
	}
}

// Photos that cannot be deleted after the commit are reported and retried, like journal.pre-v*.
func TestPlainPhotoDeletionFailureIsReportedAndRetried(t *testing.T) {
	m, dir, want := plainWithPhotos(t)
	real := removeFile
	removeFile = func(p string) error {
		if strings.Contains(p, "media.old") {
			return errors.New("simulated: busy")
		}
		return real(p)
	}
	p, err := m.Begin(true, []byte(testPass))
	if err != nil {
		t.Fatal(err)
	}
	res, err := m.Confirm(t.Context(), true, p.Token, groupsOf(string(p.RecoveryKey), p.ConfirmGroups))
	removeFile = real
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Failed) != 1 || res.Failed[0] != "media.old" {
		t.Fatalf("failed = %v", res.Failed)
	}
	if !strings.Contains(m.Status().Notice, "media.old") {
		t.Errorf("notice %q", m.Status().Notice)
	}
	if res.Photos == 0 {
		t.Error("the thumbs were deleted but none counted")
	}
	verifyData(t, m, want)
	m.Shutdown(t.Context())
	m2, _ := newMgr(t, dir)
	if exists(filepath.Join(dir, "media.old")) || exists(filepath.Join(dir, "thumbs.old")) {
		t.Error("not finished at the next start")
	}
	if !strings.Contains(m2.Status().Notice, "photos") {
		t.Errorf("not announced: %q", m2.Status().Notice)
	}
}

func TestEncryptWithoutPhotosStillWorks(t *testing.T) {
	dir := t.TempDir()
	m, _ := newMgr(t, dir)
	m.SetupPlain(t.Context())
	twoStep(t, m, true, testPass)
	for _, n := range names(t, dir) {
		if strings.HasSuffix(n, ".new") || strings.HasSuffix(n, ".old") {
			t.Errorf("leftover %s", n)
		}
	}
}

// A request that is still running when the journal locks loses the means to open photos.
func TestWrapperStopsWorkingOnLock(t *testing.T) {
	m, _ := newMgr(t, t.TempDir(), func(o *Options) { o.DrainTimeout = 50 * time.Millisecond })
	setupEncrypted(t, m, testPass)
	ctx, _, w, rel, err := m.AcquireFiles(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer rel()
	if w == nil {
		t.Fatal("no wrapper for an encrypted journal")
	}
	id := "0193abcd-0000-7000-8000-0000000000a1"
	wrapped, err := w.Wrap(make([]byte, 32), id, media.KindOriginal)
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Lock(t.Context()); err != nil {
		t.Fatal(err)
	}
	if ctx.Err() == nil {
		t.Error("request not cancelled")
	}
	if _, err := w.Unwrap(wrapped, id, media.KindOriginal); err == nil {
		t.Error("unwrapped after lock")
	}
	if _, err := w.Wrap(make([]byte, 32), id, media.KindOriginal); err == nil {
		t.Error("wrapped after lock")
	}
	if _, _, _, _, err := m.AcquireFiles(t.Context()); err == nil {
		t.Error("acquired while locked")
	}
}

func TestPlainJournalHasNoWrapper(t *testing.T) {
	m, _ := newMgr(t, t.TempDir())
	m.SetupPlain(t.Context())
	_, _, w, rel, err := m.AcquireFiles(t.Context())
	if err != nil || w != nil {
		t.Fatalf("%v %v", w, err)
	}
	rel()
}

// Wrapped keys only open with the same journal's key, and only for the file they were made for.
func TestWrapKeysDifferBetweenJournals(t *testing.T) {
	get := func() ([]byte, *media.Wrapper) {
		m, _ := newMgr(t, t.TempDir())
		setupEncrypted(t, m, testPass)
		_, _, w, rel, _ := m.AcquireFiles(t.Context())
		t.Cleanup(rel)
		wrapped, err := w.Wrap(make([]byte, 32), "0193abcd-0000-7000-8000-0000000000a1", media.KindThumb)
		if err != nil {
			t.Fatal(err)
		}
		return wrapped, w.(*media.Wrapper)
	}
	a, _ := get()
	_, wb := get()
	if _, err := wb.Unwrap(a, "0193abcd-0000-7000-8000-0000000000a1", media.KindThumb); err == nil {
		t.Error("another journal's key opened it")
	}
}

func TestAfterOpenRunsBeforeRequestsAndOnlyWhenOpen(t *testing.T) {
	var calls, sawGate atomic.Int32
	var m *Manager
	dir := t.TempDir()
	m, _ = newMgr(t, dir, func(o *Options) {
		o.AfterOpen = func(ctx context.Context, st *store.Store) string {
			calls.Add(1)
			if _, _, _, _, err := m.acquire(ctx, false); err == nil { // the gate is closed: a request cannot start
				sawGate.Add(1)
			}
			if _, _, err := st.ListEntries(ctx, 1, ""); err != nil {
				t.Errorf("store not usable in the hook: %v", err)
			}
			return "hook note"
		}
	})
	setupEncrypted(t, m, testPass)
	if calls.Load() != 1 || sawGate.Load() != 0 {
		t.Errorf("after setup: calls %d, gate open %d", calls.Load(), sawGate.Load())
	}
	m.Lock(t.Context())
	if calls.Load() != 1 {
		t.Errorf("a hook ran while locked")
	}
	if err := unlock(t, m, testPass); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 2 || !strings.Contains(m.Status().Notice, "hook note") {
		t.Errorf("after unlock: calls %d, notice %q", calls.Load(), m.Status().Notice)
	}
}
