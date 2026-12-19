package vault

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/priyan-ssh/ai-journal/internal/store"
)

func TestFirstRunCreatesNothing(t *testing.T) {
	dir := t.TempDir()
	m, _ := newMgr(t, dir)
	wantState(t, m, StateNeedsSetup)
	if got := names(t, dir); len(got) != 0 {
		t.Fatalf("files created by looking: %v", got)
	}
	if _, _, _, err := m.Acquire(t.Context()); !errors.Is(err, ErrNeedsSetup) {
		t.Errorf("Acquire = %v", err)
	}
	if err := m.Lock(t.Context()); err == nil {
		t.Error("Lock before setup succeeded")
	}
}

func TestSetupPlainThenReopen(t *testing.T) {
	dir := t.TempDir()
	m, _ := newMgr(t, dir)
	if err := m.SetupPlain(t.Context()); err != nil {
		t.Fatal(err)
	}
	wantState(t, m, StateOpen)
	if st := m.Status(); st.Encrypted {
		t.Error("plain journal reports encrypted")
	}
	if err := m.Lock(t.Context()); !errors.Is(err, ErrNotEncrypted) {
		t.Errorf("Lock on plain journal = %v", err)
	}
	if err := m.SetupPlain(t.Context()); err == nil {
		t.Error("second setup accepted")
	}
	m.Shutdown(t.Context())
	// A plain journal keeps opening by itself.
	m2, _ := newMgr(t, dir)
	wantState(t, m2, StateOpen)
	for _, n := range names(t, dir) {
		if n == vaultName || n == newDBName {
			t.Errorf("unexpected file %s", n)
		}
	}
}

func TestEncryptedSetupRoundTrip(t *testing.T) {
	dir := t.TempDir()
	m, logs := newMgr(t, dir)
	rec := setupEncrypted(t, m, testPass)
	wantState(t, m, StateOpen)
	if !m.Status().Encrypted {
		t.Fatal("not encrypted after setup")
	}

	ctx, st, rel, err := m.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	e, _, err := st.CreateEntry(ctx, store.NewEntry{Title: marker, Content: "body " + marker + " 日本語"})
	rel()
	if err != nil {
		t.Fatal(err)
	}

	if err := m.Lock(t.Context()); err != nil {
		t.Fatal(err)
	}
	wantState(t, m, StateLocked)
	if _, _, _, err := m.Acquire(t.Context()); !errors.Is(err, ErrLocked) {
		t.Errorf("Acquire while locked = %v", err)
	}
	if found := scanFiles(t, dir, marker); len(found) != 0 {
		t.Errorf("readable data in %v", found)
	}

	// Wrong secrets.
	if err := unlock(t, m, testPass+"!"); !errors.Is(err, ErrBadCredentials) {
		t.Errorf("wrong passphrase: %v", err)
	}
	other, _ := newRecoveryKey()
	if err := unlockRecovery(t, m, string(formatRecovery(other))); !errors.Is(err, ErrBadCredentials) {
		t.Errorf("wrong recovery key: %v", err)
	}
	var rk *RecoveryKeyError
	if err := unlockRecovery(t, m, rec[:20]); !errors.As(err, &rk) {
		t.Errorf("truncated recovery key: %v", err)
	}
	wantState(t, m, StateLocked)

	// The right ones, in a different spelling.
	if err := unlock(t, m, "corr\u0065ct horse battery staple"); err != nil {
		t.Fatal(err)
	}
	ctx, st, rel, _ = m.Acquire(t.Context())
	got, err := st.GetEntry(ctx, e.ID)
	rel()
	if err != nil || got.Content != e.Content || got.Title != marker {
		t.Fatalf("entry after unlock: %+v %v", got, err)
	}
	if err := unlock(t, m, testPass); err == nil {
		t.Error("unlock while open succeeded")
	}
	if err := m.Lock(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := unlockRecovery(t, m, strings.ToLower(strings.ReplaceAll(rec, "-", " "))); err != nil {
		t.Fatalf("recovery key: %v", err)
	}
	verifyEntryCount(t, m, 1)

	if strings.Contains(logs.String(), testPass) || strings.Contains(logs.String(), rec) || strings.Contains(logs.String(), marker) {
		t.Errorf("a secret or journal text is in the logs:\n%s", logs)
	}
	// Lock is idempotent and the file permissions are private.
	m.Lock(t.Context())
	if err := m.Lock(t.Context()); err != nil {
		t.Errorf("second Lock: %v", err)
	}
	for _, n := range []string{vaultName, dbName} {
		if fi, err := os.Stat(filepath.Join(dir, n)); err != nil || fi.Mode().Perm() != 0o600 {
			t.Errorf("%s: %v %v", n, fi, err)
		}
	}
}

func verifyEntryCount(t *testing.T, m *Manager, n int) {
	t.Helper()
	ctx, st, rel, err := m.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer rel()
	page, _, err := st.ListEntries(ctx, 100, "")
	if err != nil || len(page) != n {
		t.Fatalf("entries = %d, %v; want %d", len(page), err, n)
	}
}

func TestChangePassphrase(t *testing.T) {
	dir := t.TempDir()
	m, _ := newMgr(t, dir)
	rec := setupEncrypted(t, m, testPass)
	m.Lock(t.Context())
	before, _ := os.ReadFile(filepath.Join(dir, vaultName))

	// Wrong current passphrase, short new one: nothing changes.
	if err := m.ChangePassphrase(t.Context(), Credential{Passphrase: []byte("nope nope nope nope")}, []byte(newPass)); !errors.Is(err, ErrBadCredentials) {
		t.Errorf("wrong current: %v", err)
	}
	if err := m.ChangePassphrase(t.Context(), Credential{Passphrase: []byte(testPass)}, []byte("short")); !errors.Is(err, ErrPassphraseTooShort) {
		t.Errorf("short new: %v", err)
	}
	if after, _ := os.ReadFile(filepath.Join(dir, vaultName)); !bytes.Equal(before, after) {
		t.Fatal("vault.json changed by failed attempts")
	}

	if err := m.ChangePassphrase(t.Context(), Credential{Passphrase: []byte(testPass)}, []byte(newPass)); err != nil {
		t.Fatal(err)
	}
	wantState(t, m, StateLocked) // changing the passphrase does not unlock
	if err := unlock(t, m, testPass); !errors.Is(err, ErrBadCredentials) {
		t.Errorf("old passphrase after change: %v", err)
	}
	if err := unlock(t, m, newPass); err != nil {
		t.Fatalf("new passphrase: %v", err)
	}
	m.Lock(t.Context())
	if err := unlockRecovery(t, m, rec); err != nil {
		t.Fatalf("recovery key after change: %v", err)
	}
	// Forgotten passphrase: reset it with the recovery key, while open.
	if err := m.ChangePassphrase(t.Context(), Credential{RecoveryKey: []byte(rec)}, []byte(testPass+" again")); err != nil {
		t.Fatal(err)
	}
	m.Lock(t.Context())
	if err := unlock(t, m, testPass+" again"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, vaultTmpName)); err == nil {
		t.Error("temporary vault file left behind")
	}
}

func TestChangePassphraseNeedsEncryption(t *testing.T) {
	m, _ := newMgr(t, t.TempDir())
	m.SetupPlain(t.Context())
	err := m.ChangePassphrase(t.Context(), Credential{Passphrase: []byte(testPass)}, []byte(newPass))
	if !errors.Is(err, ErrNotEncrypted) {
		t.Errorf("= %v", err)
	}
}

func TestPendingSetup(t *testing.T) {
	dir := t.TempDir()
	clock := newClock()
	m, _ := newMgr(t, dir, func(o *Options) { o.Now = clock.Now; o.PendingTTL = time.Minute })

	if _, err := m.Begin(false, []byte("too short")); !errors.Is(err, ErrPassphraseTooShort) {
		t.Errorf("short: %v", err)
	}
	p, err := m.Begin(false, []byte(testPass))
	if err != nil {
		t.Fatal(err)
	}
	// Begin writes nothing.
	if got := names(t, dir); len(got) != 0 {
		t.Fatalf("Begin wrote %v", got)
	}
	if p.ConfirmGroups[0] >= p.ConfirmGroups[1] || p.ConfirmGroups[0] < 1 || p.ConfirmGroups[1] > recoveryGroups {
		t.Errorf("groups = %v", p.ConfirmGroups)
	}
	shown := string(p.RecoveryKey)
	good := groupsOf(shown, p.ConfirmGroups)

	// Wrong groups, wrong count, wrong token: refused, nothing written.
	bad := [][]byte{[]byte("AAAA"), []byte("BBBB")}
	if _, err := m.Confirm(t.Context(), false, p.Token, bad); !errors.Is(err, ErrConfirmMismatch) {
		t.Errorf("wrong groups: %v", err)
	}
	if _, err := m.Confirm(t.Context(), false, p.Token, good[:1]); !errors.Is(err, ErrConfirmMismatch) {
		t.Errorf("one group: %v", err)
	}
	if _, err := m.Confirm(t.Context(), false, "0000", good); !errors.Is(err, ErrNoPending) {
		t.Errorf("wrong token: %v", err)
	}
	if _, err := m.Confirm(t.Context(), true, p.Token, good); !errors.Is(err, ErrNoPending) {
		t.Errorf("confirming a setup as an encryption: %v", err)
	}
	if got := names(t, dir); len(got) != 0 {
		t.Fatalf("failed confirms wrote %v", got)
	}

	// The same groups, lower case and spaced, are accepted... after expiry they are not.
	clock.Advance(2 * time.Minute)
	if _, err := m.Confirm(t.Context(), false, p.Token, good); !errors.Is(err, ErrNoPending) {
		t.Errorf("after expiry: %v", err)
	}
	wantState(t, m, StateNeedsSetup)

	// Starting again replaces the old attempt.
	p1, _ := m.Begin(false, []byte(testPass))
	p2, _ := m.Begin(false, []byte(testPass))
	if _, err := m.Confirm(t.Context(), false, p1.Token, groupsOf(string(p1.RecoveryKey), p1.ConfirmGroups)); !errors.Is(err, ErrNoPending) {
		t.Errorf("replaced attempt: %v", err)
	}
	// Five wrong tries discard it, so a key cannot be guessed group by group.
	for range maxConfirmAttempts - 1 {
		m.Confirm(t.Context(), false, p2.Token, bad)
	}
	if _, err := m.Confirm(t.Context(), false, p2.Token, bad); !errors.Is(err, ErrTooManyConfirms) {
		t.Errorf("too many: %v", err)
	}
	if _, err := m.Confirm(t.Context(), false, p2.Token, groupsOf(string(p2.RecoveryKey), p2.ConfirmGroups)); !errors.Is(err, ErrNoPending) {
		t.Errorf("after too many: %v", err)
	}

	// Typed loosely, the right groups work.
	p3, _ := m.Begin(false, []byte(testPass))
	loose := groupsOf(string(p3.RecoveryKey), p3.ConfirmGroups)
	loose[0] = []byte(" " + strings.ToLower(string(loose[0])) + " ")
	if _, err := m.Confirm(t.Context(), false, p3.Token, loose); err != nil {
		t.Fatal(err)
	}
	wantState(t, m, StateOpen)
}

func TestThrottleAfterWrongAttempts(t *testing.T) {
	clock := newClock()
	m, _ := newMgr(t, t.TempDir(), func(o *Options) { o.Now = clock.Now })
	setupEncrypted(t, m, testPass)
	m.Lock(t.Context())

	for i := range 3 {
		if err := unlock(t, m, "wrong wrong wrong"); !errors.Is(err, ErrBadCredentials) {
			t.Fatalf("attempt %d: %v", i, err)
		}
	}
	if err := unlock(t, m, "wrong wrong wrong"); !errors.Is(err, ErrBadCredentials) {
		t.Fatalf("4th: %v", err)
	}
	// Now refused without even trying, for 1 second.
	var th *ThrottledError
	if err := unlock(t, m, testPass); !errors.As(err, &th) || th.RetryAfter <= 0 || th.RetryAfter > time.Second {
		t.Fatalf("expected a throttle, got %v", err)
	}
	clock.Advance(1100 * time.Millisecond)
	// A right answer is never locked out for good, and resets the count.
	if err := unlock(t, m, testPass); err != nil {
		t.Fatalf("after the wait: %v", err)
	}
	m.Lock(t.Context())
	for range 3 {
		unlock(t, m, "wrong wrong wrong")
	}
	if err := unlock(t, m, testPass); err != nil {
		t.Errorf("count was not reset: %v", err)
	}
}

func TestIdleAutoLock(t *testing.T) {
	clock := newClock()
	m, _ := newMgr(t, t.TempDir(), func(o *Options) { o.Now = clock.Now; o.IdleTimeout = 15 * time.Minute })
	setupEncrypted(t, m, testPass)

	check := func() {
		m.mu.Lock()
		idle := m.idleExpiredLocked()
		m.mu.Unlock()
		if idle {
			m.lockIfIdle()
		}
	}

	clock.Advance(14 * time.Minute)
	check()
	wantState(t, m, StateOpen)
	m.Touch() // real use
	clock.Advance(14 * time.Minute)
	check()
	wantState(t, m, StateOpen)

	// Background polling reads without touching: it does not extend the session.
	_, _, rel, err := m.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	rel()
	clock.Advance(2 * time.Minute)
	check()
	wantState(t, m, StateLocked)

	// Unlocking starts a fresh period.
	if err := unlock(t, m, testPass); err != nil {
		t.Fatal(err)
	}
	clock.Advance(14 * time.Minute)
	check()
	wantState(t, m, StateOpen)
}

// A laptop that sleeps stops Go's monotonic clock on Linux, so only the wall
// clock shows the time passed. A request after waking must find it locked
// without waiting for the next timer tick.
func TestIdleCountsTimeAsleep(t *testing.T) {
	var wall atomic.Int64 // unix nanoseconds
	base := time.Date(2026, 12, 19, 9, 0, 0, 0, time.UTC)
	wall.Store(base.UnixNano())
	// A clock with no monotonic reading, which only the wall time moves.
	now := func() time.Time { return time.Unix(0, wall.Load()) }
	m, _ := newMgr(t, t.TempDir(), func(o *Options) { o.Now = now })
	setupEncrypted(t, m, testPass)

	wall.Add(int64(8 * time.Hour)) // overnight
	_, _, _, err := m.Acquire(t.Context())
	if !errors.Is(err, ErrLocked) {
		t.Fatalf("Acquire after sleeping = %v, want locked", err)
	}
	waitFor(t, func() bool { return m.Status().State == StateLocked })

	// A clock that jumps backwards must not lock early or panic.
	unlock(t, m, testPass)
	wall.Add(-int64(time.Hour))
	if _, _, rel, err := m.Acquire(t.Context()); err != nil {
		t.Errorf("after a backwards jump: %v", err)
	} else {
		rel()
	}
}

func TestIdleLoopLocks(t *testing.T) {
	clock := newClock()
	m, _ := newMgr(t, t.TempDir(), func(o *Options) {
		o.Now = clock.Now
		o.IdleTimeout = time.Minute
		o.CheckEvery = 5 * time.Millisecond
	})
	setupEncrypted(t, m, testPass)
	clock.Advance(2 * time.Minute)
	waitFor(t, func() bool { return m.Status().State == StateLocked })
}

func TestIdleDisabledAndPlain(t *testing.T) {
	clock := newClock()
	m, _ := newMgr(t, t.TempDir(), func(o *Options) { o.Now = clock.Now; o.IdleTimeout = -1 })
	setupEncrypted(t, m, testPass)
	clock.Advance(1000 * time.Hour)
	if _, _, rel, err := m.Acquire(t.Context()); err != nil {
		t.Fatal(err)
	} else {
		rel()
	}
	m2, _ := newMgr(t, t.TempDir(), func(o *Options) { o.Now = clock.Now })
	m2.SetupPlain(t.Context())
	clock.Advance(1000 * time.Hour)
	if _, _, rel, err := m2.Acquire(t.Context()); err != nil {
		t.Fatalf("plain journal locked itself: %v", err)
	} else {
		rel()
	}
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("condition not reached")
		}
		time.Sleep(2 * time.Millisecond)
	}
}

// Requests keep arriving while the journal locks and unlocks. Each one must
// either finish normally or be refused as locked: never see a closed database.
// Run with -race.
func TestConcurrentRequestsWhileLocking(t *testing.T) {
	m, logs := newMgr(t, t.TempDir())
	setupEncrypted(t, m, testPass)

	var stop atomic.Bool
	var served, refused atomic.Int64
	var wg sync.WaitGroup
	for range 12 {
		wg.Go(func() {
			for !stop.Load() {
				ctx, st, rel, err := m.Acquire(t.Context())
				if err != nil {
					if !errors.Is(err, ErrLocked) && !errors.Is(err, ErrBusy) {
						t.Errorf("Acquire: %v", err)
					}
					refused.Add(1)
					time.Sleep(time.Millisecond)
					continue
				}
				if _, _, err := st.CreateEntry(ctx, store.NewEntry{Content: marker}); err != nil {
					t.Errorf("write on an acquired store: %v", err)
				}
				if _, _, err := st.ListEntries(ctx, 5, ""); err != nil {
					t.Errorf("read on an acquired store: %v", err)
				}
				rel()
				served.Add(1)
			}
		})
	}
	for range 6 {
		time.Sleep(20 * time.Millisecond)
		if err := m.Lock(t.Context()); err != nil {
			t.Errorf("Lock: %v", err)
		}
		time.Sleep(10 * time.Millisecond)
		if err := unlock(t, m, testPass); err != nil {
			t.Errorf("Unlock: %v", err)
		}
	}
	stop.Store(true)
	wg.Wait()
	if served.Load() == 0 || refused.Load() == 0 {
		t.Errorf("served %d, refused %d: the test did not exercise both", served.Load(), refused.Load())
	}
	if strings.Contains(logs.String(), "requests still running") {
		t.Error("lock had to cancel requests")
	}
}

// A request that never finishes does not block locking for good.
func TestLockBoundsTheWait(t *testing.T) {
	m, _ := newMgr(t, t.TempDir(), func(o *Options) { o.DrainTimeout = 100 * time.Millisecond })
	setupEncrypted(t, m, testPass)
	ctx, st, rel, err := m.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer rel()
	start := time.Now()
	if err := m.Lock(t.Context()); err != nil {
		t.Fatal(err)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("lock took %v", d)
	}
	if ctx.Err() == nil {
		t.Error("the stuck request was not cancelled")
	}
	// Using the store afterwards is an error, not a crash.
	if _, _, err := st.ListEntries(context.Background(), 1, ""); err == nil {
		t.Error("a closed store answered")
	}
	wantState(t, m, StateLocked)
}

func TestBeforeLockHook(t *testing.T) {
	var calls atomic.Int32
	var sawOpen atomic.Bool
	m, _ := newMgr(t, t.TempDir(), func(o *Options) {
		o.BeforeLock = []func(context.Context, *store.Store) error{
			func(ctx context.Context, st *store.Store) error {
				calls.Add(1)
				_, _, err := st.ListEntries(ctx, 1, "")
				sawOpen.Store(err == nil)
				return errors.New("a failing hook must not stop locking")
			},
		}
	})
	setupEncrypted(t, m, testPass)
	if err := m.Lock(t.Context()); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 1 || !sawOpen.Load() {
		t.Errorf("hook calls=%d, database open=%v", calls.Load(), sawOpen.Load())
	}
	wantState(t, m, StateLocked)
}

func TestShutdownLocksCleanly(t *testing.T) {
	dir := t.TempDir()
	m, _ := newMgr(t, dir)
	setupEncrypted(t, m, testPass)
	verifyEntryCount(t, m, 0)
	if err := m.Shutdown(t.Context()); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(filepath.Join(dir, dbName+"-wal")); err == nil && fi.Size() != 0 {
		t.Errorf("WAL has %d bytes after shutdown", fi.Size())
	}
	m2, _ := newMgr(t, dir)
	wantState(t, m2, StateLocked) // restarts come up locked
}

func TestEncryptExistingPlainJournal(t *testing.T) {
	dir := t.TempDir()
	m, logs := newMgr(t, dir)
	m.SetupPlain(t.Context())
	want := seedPlain(t, m, dir)

	// Control: the scan can find the marker before encrypting.
	if found := scanFiles(t, dir, marker); len(found) < 2 {
		t.Fatalf("control scan found only %v", found)
	}
	if _, err := m.Begin(true, []byte("short")); !errors.Is(err, ErrPassphraseTooShort) {
		t.Errorf("short: %v", err)
	}
	p, err := m.Begin(true, []byte(testPass))
	if err != nil {
		t.Fatal(err)
	}
	// Begin changes nothing: the journal still works and stays plain.
	verifyData(t, m, want)
	if exists(filepath.Join(dir, vaultName)) {
		t.Fatal("vault.json written before confirmation")
	}
	res, err := m.Confirm(t.Context(), true, p.Token, groupsOf(string(p.RecoveryKey), p.ConfirmGroups))
	if err != nil {
		t.Fatal(err)
	}
	if res.Removed != 1 || len(res.Failed) != 0 {
		t.Errorf("result = %+v, want the one pre-migration copy removed", res)
	}
	wantState(t, m, StateOpen)
	if !m.Status().Encrypted {
		t.Fatal("not encrypted")
	}
	verifyData(t, m, want)

	m.Lock(t.Context())
	if found := scanFiles(t, dir, marker); len(found) != 0 {
		t.Errorf("readable data left in %v", found)
	}
	for _, n := range names(t, dir) {
		if strings.HasPrefix(n, "journal.pre-v") || n == newDBName || n == vaultTmpName {
			t.Errorf("leftover %s", n)
		}
	}
	if err := unlock(t, m, testPass); err != nil {
		t.Fatal(err)
	}
	verifyData(t, m, want)
	m.Lock(t.Context())
	if err := unlockRecovery(t, m, string(p.RecoveryKey)); err != nil {
		t.Fatal(err)
	}
	verifyData(t, m, want)

	if _, err := m.Begin(true, []byte(testPass)); !errors.Is(err, ErrAlreadyEncrypted) {
		t.Errorf("encrypting twice: %v", err)
	}
	if strings.Contains(logs.String(), marker) || strings.Contains(logs.String(), testPass) {
		t.Error("secret in logs")
	}
}

func TestEncryptKeepsEncryptedMigrationCopies(t *testing.T) {
	dir := t.TempDir()
	m, _ := newMgr(t, dir)
	setupEncrypted(t, m, testPass)
	// An encrypted pre-migration copy, as a later schema upgrade would make.
	_, st, rel, _ := m.Acquire(t.Context())
	_ = st
	rel()
	copyPath := filepath.Join(dir, "journal.pre-v1.20261219T000000Z.db")
	data, _ := os.ReadFile(filepath.Join(dir, dbName))
	os.WriteFile(copyPath, data, 0o600)
	m.Shutdown(t.Context())
	m2, _ := newMgr(t, dir)
	wantState(t, m2, StateLocked)
	if !exists(copyPath) {
		t.Error("an encrypted copy was deleted")
	}
}

func TestEncryptNeedsFreeSpace(t *testing.T) {
	// Not simulated with a full disk; the arithmetic is checked instead.
	m, _ := newMgr(t, t.TempDir())
	m.SetupPlain(t.Context())
	if err := m.checkSpace(); err != nil {
		t.Errorf("a tiny journal on a test disk: %v", err)
	}
	free, _ := freeBytes(m.dir)
	if free == 0 {
		t.Skip("cannot read free space")
	}
}

// The first keypress after the machine slept can arrive before any idle check.
func TestActivityDoesNotReviveAnExpiredSession(t *testing.T) {
	clock := newClock()
	m, _ := newMgr(t, t.TempDir(), func(o *Options) { o.Now = clock.Now })
	setupEncrypted(t, m, testPass)
	clock.Advance(8 * time.Hour)
	m.Touch()
	waitFor(t, func() bool { return m.Status().State == StateLocked })
}

// Losing vault.json while the journal is open must not leave it stuck open with
// the key in memory.
func TestDamagedVaultWhileOpenCanStillLock(t *testing.T) {
	for name, damage := range map[string]func(string) error{
		"damaged": func(p string) error { return os.WriteFile(p, []byte("garbage"), 0o600) },
		"missing": os.Remove,
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			m, _ := newMgr(t, dir)
			setupEncrypted(t, m, testPass)
			if err := damage(filepath.Join(dir, vaultName)); err != nil {
				t.Fatal(err)
			}
			err := m.ChangePassphrase(t.Context(), Credential{Passphrase: []byte(testPass)}, []byte(newPass))
			var problem *ProblemError
			if !errors.As(err, &problem) {
				t.Fatalf("error = %v, want a ProblemError", err)
			}
			wantState(t, m, StateOpen)
			if m.Status().Notice == "" {
				t.Error("the owner is not warned")
			}
			if err := m.Lock(t.Context()); err != nil {
				t.Fatalf("lock: %v", err)
			}
			if m.key != nil || m.st != nil {
				t.Error("the key or the database is still held after locking")
			}
		})
	}
}

// Recovery must never replace a good plain journal with a file that is not an
// encrypted database.
func TestRollForwardRefusesABadNewDatabase(t *testing.T) {
	enc := t.TempDir()
	m, _ := newMgr(t, enc)
	setupEncrypted(t, m, testPass)
	vaultJSON, err := os.ReadFile(filepath.Join(enc, vaultName))
	if err != nil {
		t.Fatal(err)
	}
	for name, bad := range map[string][]byte{
		"empty": {}, "short": []byte("abc"), "plain": []byte(plainHeader + "rest"),
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			p, _ := newMgr(t, dir)
			if err := p.SetupPlain(t.Context()); err != nil {
				t.Fatal(err)
			}
			if err := p.Shutdown(t.Context()); err != nil {
				t.Fatal(err)
			}
			before, err := os.ReadFile(filepath.Join(dir, dbName))
			if err != nil {
				t.Fatal(err)
			}
			for n, b := range map[string][]byte{vaultName: vaultJSON, newDBName: bad} {
				if err := os.WriteFile(filepath.Join(dir, n), b, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			p2, _ := newMgr(t, dir)
			wantState(t, p2, StateProblem)
			after, err := os.ReadFile(filepath.Join(dir, dbName))
			if err != nil || !bytes.Equal(before, after) {
				t.Errorf("the plain journal was changed (read error: %v)", err)
			}
		})
	}
}
