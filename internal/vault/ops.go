package vault

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/awnumar/memguard"
	"github.com/priyan-ssh/ai-journal/internal/media"
	"github.com/priyan-ssh/ai-journal/internal/sqlite"
	"github.com/priyan-ssh/ai-journal/internal/store"
)

func (m *Manager) kdf() KDFParams {
	if m.o.KDF != nil {
		return *m.o.KDF
	}
	return defaultKDF
}

func (m *Manager) path(name string) string { return filepath.Join(m.dir, name) }

// Credential is the passphrase or the recovery key, as typed. Exactly one is
// set. The bytes are wiped when the operation is done.
type Credential struct{ Passphrase, RecoveryKey []byte }

func (c Credential) wipe() { wipe(c.Passphrase); wipe(c.RecoveryKey) }

// throttleDelay is how long to refuse attempts after n wrong ones in a row:
// three free tries, then 1 s doubling to a cap of 30 s. It never becomes a
// lock-out, and a right answer resets it.
func throttleDelay(n int) time.Duration {
	if n <= 3 {
		return 0
	}
	return min(time.Second<<min(n-4, 5), 30*time.Second)
}

// unwrap returns the data key for the credential. opMu must be held: that is
// what keeps derivations one at a time. Typos in a recovery key are reported
// without counting as a wrong guess.
func (m *Manager) unwrap(c Credential, f *vaultFile) (*memguard.LockedBuffer, error) {
	var rec, pass []byte
	var err error
	switch {
	case c.RecoveryKey != nil:
		if rec, err = parseRecovery(c.RecoveryKey); err != nil {
			return nil, err
		}
		defer wipe(rec)
	case c.Passphrase != nil:
		if pass, err = normalizePassphrase(c.Passphrase); err != nil {
			return nil, err
		}
		defer wipe(pass)
	default:
		return nil, ErrBadCredentials
	}
	c.RecoveryKey, c.Passphrase = nil, nil

	if wait := m.notBefore.Sub(m.now()); wait > 0 {
		return nil, &ThrottledError{RetryAfter: wait}
	}
	var key *memguard.LockedBuffer
	if rec != nil {
		key, err = f.unwrapWithRecovery(rec)
	} else {
		key, err = f.unwrapWithPassphrase(pass)
	}
	switch {
	case err == nil:
		m.failures, m.notBefore = 0, time.Time{}
	case errors.Is(err, ErrBadCredentials):
		m.failures++
		if d := throttleDelay(m.failures); d > 0 {
			m.notBefore = m.now().Add(d)
		}
	}
	return key, err
}

// readVaultFor reads vault.json for an operation. If it is damaged or missing, a
// locked vault moves to the problem state, so the UI explains it. An open journal
// stays open, so that it can still be used and locked, and shows a notice.
func (m *Manager) readVaultFor() (*vaultFile, error) {
	f, err := readVault(m.dir)
	if err == nil {
		return f, nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	d := inspect(m.dir, m.o.step)
	if d.state == StateProblem {
		if m.state == StateOpen {
			m.notice = "Fix this before locking the journal, or it cannot be unlocked again: " + d.problem.Message
		} else {
			m.state, m.problem = StateProblem, d.problem
		}
		return nil, &ProblemError{*d.problem}
	}
	return nil, err
}

// Unlock opens an encrypted journal with the passphrase or the recovery key.
func (m *Manager) Unlock(ctx context.Context, c Credential) error {
	defer c.wipe()
	if !m.opMu.TryLock() {
		return ErrBusy
	}
	defer m.opMu.Unlock()
	if s := m.Status().State; s != StateLocked {
		if s == StateOpen {
			return &WrongStateError{s}
		}
		m.mu.Lock()
		defer m.mu.Unlock()
		return m.unavailableLocked()
	}
	f, err := m.readVaultFor()
	if err != nil {
		return err
	}
	key, err := m.unwrap(c, f)
	if err != nil {
		return err
	}
	st, err := store.Open(ctx, m.dir, key.Bytes())
	if err != nil {
		key.Destroy()
		if strings.Contains(err.Error(), "file is not a database") {
			return ErrKeyMismatch
		}
		return err
	}
	note := m.afterOpen(ctx, st)
	m.publish(st, key)
	m.addNotice(note)
	return nil
}

// ChangePassphrase replaces the passphrase, given the current passphrase or
// the recovery key. It works whether the journal is locked or open, so a
// forgotten passphrase can be reset with the recovery key. The data key and the
// recovery wrap do not change, so the database is not rewritten.
func (m *Manager) ChangePassphrase(ctx context.Context, c Credential, newPass []byte) error {
	defer c.wipe()
	newNorm, err := normalizePassphrase(newPass)
	if err != nil {
		return err
	}
	defer wipe(newNorm)
	if err := checkNewPassphrase(newNorm); err != nil {
		return err
	}
	if !m.opMu.TryLock() {
		return ErrBusy
	}
	defer m.opMu.Unlock()
	switch s := m.Status(); {
	case s.State == StateLocked, s.State == StateOpen && s.Encrypted:
	case s.State == StateOpen:
		return ErrNotEncrypted
	default:
		return &WrongStateError{s.State}
	}
	f, err := m.readVaultFor()
	if err != nil {
		return err
	}
	dataKey, err := m.unwrap(c, f)
	if err != nil {
		return err
	}
	defer dataKey.Destroy()

	nf := *f
	nf.KDF.KDFParams = m.kdf()
	if err := nf.setPassphrase(newNorm, dataKey.Bytes()); err != nil {
		return err
	}
	// Prove the new wrap opens before it replaces the old file.
	check, err := nf.unwrapWithPassphrase(newNorm)
	if err != nil {
		return errors.New("vault: new passphrase did not verify")
	}
	same := subtle.ConstantTimeCompare(check.Bytes(), dataKey.Bytes()) == 1
	check.Destroy()
	if !same {
		return errors.New("vault: new passphrase did not verify")
	}
	data, err := nf.marshal()
	if err != nil {
		return err
	}
	return replaceVault(m.dir, data, m.o.step)
}

// SetupPlain starts a new journal without encryption.
func (m *Manager) SetupPlain(ctx context.Context) error {
	if !m.opMu.TryLock() {
		return ErrBusy
	}
	defer m.opMu.Unlock()
	if err := m.requireForKind(false); err != nil {
		return err
	}
	m.setState(StateWorking)
	if err := m.createPlain(ctx); err != nil {
		m.refreshLocked(ctx)
		return err
	}
	return nil
}

func (m *Manager) createPlain(ctx context.Context) error {
	m.removeNew()
	if err := store.Create(ctx, m.path(newDBName), nil); err != nil {
		m.removeNew()
		return err
	}
	m.o.step("new-db-ready")
	if err := os.Rename(m.path(newDBName), m.path(dbName)); err != nil {
		return err
	}
	if err := syncDir(m.dir); err != nil {
		return err
	}
	m.o.step("db-installed")
	st, err := store.Open(ctx, m.dir, nil)
	if err != nil {
		return err
	}
	m.publish(st, nil)
	return nil
}

// removeNew deletes what an unfinished setup or encryption built. It is only
// called before vault.json is committed, when none of it is needed.
func (m *Manager) removeNew() {
	for _, n := range []string{newDBName, newDBName + "-wal", newDBName + "-shm", vaultTmpName} {
		os.Remove(m.path(n))
	}
	for _, d := range photoDirs {
		os.RemoveAll(m.path(d + newSuffix))
	}
}

func (m *Manager) setState(s State) {
	m.mu.Lock()
	m.state = s
	m.mu.Unlock()
}

// requireForKind checks that the journal is in the state the operation starts
// from: empty for a first-run setup, open and plain for an encryption.
func (m *Manager) requireForKind(encrypt bool) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	switch {
	case !encrypt && m.state == StateNeedsSetup, encrypt && m.state == StateOpen && !m.encrypted:
		return nil
	case encrypt && m.state == StateOpen:
		return ErrAlreadyEncrypted
	case m.state == StateProblem, m.state == StateWorking:
		return m.unavailableLocked()
	}
	return &WrongStateError{m.state}
}

// Pending is a setup or encryption waiting for the recovery key to be
// confirmed. Nothing has been written to disk.
type Pending struct {
	Token string
	// RecoveryKey is the key to show, as bytes so the caller can wipe it after
	// writing the response.
	RecoveryKey []byte
	// ConfirmGroups are the 1-based groups of the key the owner must retype.
	ConfirmGroups [2]int
	ExpiresIn     time.Duration
}

type pending struct {
	token    string
	encrypt  bool // false: first-run setup
	pass     *memguard.LockedBuffer
	rec      *memguard.LockedBuffer
	groups   [2]int // 0-based
	expires  time.Time
	attempts int
	timer    *time.Timer
}

func (p *pending) wipe() {
	p.timer.Stop()
	p.pass.Destroy()
	p.rec.Destroy()
}

const maxConfirmAttempts = 5

// Begin is the first step of encrypted setup (needs_setup) or of encrypting an
// existing plain journal (open, not encrypted). It checks the passphrase and
// makes a recovery key, and writes nothing. Starting again replaces the
// earlier attempt.
func (m *Manager) Begin(encrypt bool, passphrase []byte) (*Pending, error) {
	pass, err := normalizePassphrase(passphrase)
	if err != nil {
		return nil, err
	}
	defer wipe(pass)
	if err := checkNewPassphrase(pass); err != nil {
		return nil, err
	}
	if err := m.requireForKind(encrypt); err != nil {
		return nil, err
	}
	if encrypt {
		if err := m.checkSpace(); err != nil {
			return nil, err
		}
	}

	raw, err := newRecoveryKey()
	if err != nil {
		return nil, err
	}
	var tok [16]byte
	if _, err := rand.Read(tok[:]); err != nil {
		return nil, err
	}
	var idx [2]byte
	if _, err := rand.Read(idx[:]); err != nil {
		return nil, err
	}
	// Two different groups, chosen at random each time.
	g1 := int(idx[0]) % recoveryGroups
	g2 := (g1 + 1 + int(idx[1])%(recoveryGroups-1)) % recoveryGroups
	if g1 > g2 {
		g1, g2 = g2, g1
	}
	p := &pending{
		token:   hex.EncodeToString(tok[:]),
		encrypt: encrypt,
		pass:    memguard.NewBufferFromBytes(append([]byte(nil), pass...)),
		groups:  [2]int{g1, g2},
		expires: m.now().Add(m.o.PendingTTL),
	}
	shown := formatRecovery(raw)
	p.rec = memguard.NewBufferFromBytes(raw)
	p.timer = time.AfterFunc(m.o.PendingTTL, func() { m.expire(p) })

	m.mu.Lock()
	old := m.pending
	m.pending = p
	m.mu.Unlock()
	if old != nil {
		old.wipe()
	}
	return &Pending{Token: p.token, RecoveryKey: shown, ConfirmGroups: [2]int{g1 + 1, g2 + 1}, ExpiresIn: m.o.PendingTTL}, nil
}

func (m *Manager) expire(p *pending) {
	m.mu.Lock()
	if m.pending == p {
		m.pending = nil
	}
	m.mu.Unlock()
	p.wipe()
}

// checkSpace requires room for the new copy and its write-ahead log, and for
// an encrypted copy of every photo: the plain ones stay until the commit.
func (m *Manager) checkSpace() error {
	var size int64
	for _, n := range []string{dbName, dbName + "-wal"} {
		if fi, err := os.Stat(m.path(n)); err == nil {
			size += fi.Size()
		}
	}
	photos := media.DirBytes(m.dir)
	free, err := freeBytes(m.dir)
	if err != nil {
		return err
	}
	if free < uint64(2*size)+uint64(photos+photos/50)+64<<20 {
		return ErrNoSpace
	}
	return nil
}

// Result reports what an encryption did besides encrypting.
type Result struct {
	// Removed counts readable copies deleted; Failed names those that could
	// not be, which the next start retries.
	Removed int
	// Photos counts readable photo files deleted, which are not part of Removed.
	Photos int
	Failed []string
}

// Confirm is the second step: the owner retypes the groups asked for, and
// only then is anything written. It returns once the journal is open.
func (m *Manager) Confirm(ctx context.Context, encrypt bool, token string, groups [][]byte) (*Result, error) {
	defer func() {
		for _, g := range groups {
			wipe(g)
		}
	}()
	if !m.opMu.TryLock() {
		return nil, ErrBusy
	}
	defer m.opMu.Unlock()

	m.mu.Lock()
	p := m.pending
	if p == nil || p.encrypt != encrypt || subtle.ConstantTimeCompare([]byte(p.token), []byte(token)) != 1 || m.now().After(p.expires) {
		if p != nil && m.now().After(p.expires) {
			m.pending = nil
			defer p.wipe()
		}
		m.mu.Unlock()
		return nil, ErrNoPending
	}
	if len(groups) != 2 || !m.groupsMatch(p, groups) {
		p.attempts++
		err := ErrConfirmMismatch
		if p.attempts >= maxConfirmAttempts {
			m.pending = nil
			defer p.wipe()
			err = ErrTooManyConfirms
		}
		m.mu.Unlock()
		return nil, err
	}
	m.pending = nil
	m.mu.Unlock()
	defer p.wipe()

	if p.encrypt {
		return m.encryptExisting(ctx, p)
	}
	return m.setupEncrypted(ctx, p)
}

func (m *Manager) groupsMatch(p *pending, groups [][]byte) bool {
	ok := 1
	for i, g := range groups {
		clean, bad := cleanRecoveryInput(g)
		want := recoveryGroup(p.rec.Bytes(), p.groups[i])
		if bad != 0 {
			ok = 0
		}
		ok &= subtle.ConstantTimeCompare(clean, want)
		wipe(clean)
		wipe(want)
	}
	return ok == 1
}

// newKeyMaterial makes the data key and the vault file that wraps it, and
// proves that both wraps open to the same key before anything is written.
func (m *Manager) newKeyMaterial(p *pending) (key *memguard.LockedBuffer, data []byte, err error) {
	key = memguard.NewBufferRandom(KeyLen)
	vf, err := newVaultFile(p.pass.Bytes(), p.rec.Bytes(), key.Bytes(), m.kdf())
	if err == nil {
		err = verifyWraps(vf, p.pass.Bytes(), p.rec.Bytes(), key.Bytes())
	}
	if err == nil {
		data, err = vf.marshal()
	}
	if err != nil {
		key.Destroy()
		return nil, nil, err
	}
	return key, data, nil
}

func verifyWraps(vf *vaultFile, pass, rec, dataKey []byte) error {
	for _, open := range []func() (*memguard.LockedBuffer, error){
		func() (*memguard.LockedBuffer, error) { return vf.unwrapWithPassphrase(pass) },
		func() (*memguard.LockedBuffer, error) { return vf.unwrapWithRecovery(rec) },
	} {
		k, err := open()
		if err != nil {
			return errors.New("vault: a wrapped key did not verify")
		}
		same := subtle.ConstantTimeCompare(k.Bytes(), dataKey) == 1
		k.Destroy()
		if !same {
			return errors.New("vault: a wrapped key did not verify")
		}
	}
	return nil
}

// setupEncrypted creates a new encrypted journal. Order: the new database is
// built and synced under a temporary name, then vault.json is committed, then
// the database takes its name. A crash before the commit leaves an empty data
// folder (the leftovers are deleted at the next start); a crash after it is
// finished at the next start.
func (m *Manager) setupEncrypted(ctx context.Context, p *pending) (*Result, error) {
	if err := m.requireForKind(false); err != nil {
		return nil, err
	}
	key, data, err := m.newKeyMaterial(p)
	if err != nil {
		return nil, err
	}
	m.setState(StateWorking)
	m.removeNew()
	if err := store.Create(ctx, m.path(newDBName), key.Bytes()); err != nil {
		key.Destroy()
		m.removeNew()
		m.setState(StateNeedsSetup)
		return nil, err
	}
	if _, err := sqlite.Check(ctx, m.path(newDBName), key.Bytes()); err != nil {
		key.Destroy()
		m.removeNew()
		m.setState(StateNeedsSetup)
		return nil, err
	}
	syncDir(m.dir)
	m.o.step("new-db-ready")
	return m.commitAndOpen(ctx, key, data, func() { m.setState(StateNeedsSetup) })
}

// commitAndOpen is the end of both setup and encryption: commit vault.json,
// move the new database into place, and open it with the key. On failure
// before the commit, it undoes the temporary files and calls abort;
// after it, the next inspect finishes the job and the journal comes up locked.
func (m *Manager) commitAndOpen(ctx context.Context, key *memguard.LockedBuffer, vaultData []byte, abort func()) (*Result, error) {
	if err := replaceVault(m.dir, vaultData, m.o.step); err != nil && !exists(m.path(vaultName)) {
		key.Destroy()
		m.removeNew()
		abort()
		return nil, err
	}
	d, ok := rollForward(m.dir, m.o.step)
	if !ok {
		key.Destroy()
		m.mu.Lock()
		m.state, m.problem = StateProblem, d.problem
		m.mu.Unlock()
		return nil, &ProblemError{*d.problem}
	}
	removed, photos, failed := removePlainLeftovers(m.dir, m.o.step)
	st, err := store.Open(ctx, m.dir, key.Bytes())
	if err != nil {
		// The files are right; opening failed for another reason. Stay locked.
		key.Destroy()
		m.setState(StateLocked)
		m.mu.Lock()
		m.encrypted = true
		m.mu.Unlock()
		return nil, err
	}
	note := m.afterOpen(ctx, st)
	m.publish(st, key)
	m.mu.Lock()
	m.notice = noticeFor(disk{failed: failed})
	m.mu.Unlock()
	m.addNotice(note)
	return &Result{Removed: removed, Photos: photos, Failed: failed}, nil
}
