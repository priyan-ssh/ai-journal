// Package vault holds the journal's keys and decides whether the journal is
// open. It owns the database handle: nothing else opens journal.db.
//
// The state comes from the files in the data folder (see inspect), never from
// a flag. Files that do not fit a known state are reported, not "fixed".
package vault

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/awnumar/memguard"
	"github.com/priyan-ssh/ai-journal/internal/media"
	"github.com/priyan-ssh/ai-journal/internal/sqlite"
	"github.com/priyan-ssh/ai-journal/internal/store"
)

// State is what the journal is doing, as the UI sees it.
type State string

const (
	StateNeedsSetup State = "needs_setup" // empty data folder
	StateLocked     State = "locked"      // encrypted, no key in memory
	StateOpen       State = "open"        // plain, or encrypted and unlocked
	StateProblem    State = "problem"     // files that need the owner's attention
	StateWorking    State = "working"     // locking, encrypting or setting up
)

// DefaultIdleTimeout is how long an unlocked encrypted journal may sit unused.
const DefaultIdleTimeout = 15 * time.Minute

// Options configure a Manager. Zero values pick the defaults.
type Options struct {
	Logger *slog.Logger
	// IdleTimeout locks an encrypted journal after this long without activity;
	// negative disables it.
	IdleTimeout time.Duration
	// Now is the clock. It is the wall clock on purpose; see idleExpired.
	Now func() time.Time
	// CheckEvery is how often the idle check runs.
	CheckEvery time.Duration
	// DrainTimeout bounds how long Lock waits for requests in progress, once
	// before and once after cancelling them.
	DrainTimeout time.Duration
	// PendingTTL is how long a recovery key waits to be confirmed.
	PendingTTL time.Duration
	// BeforeLock functions run while locking, once no request is in progress
	// and while the database is still open. The editor uses this to save the
	// open draft. They are best effort: errors are logged and locking goes on.
	BeforeLock []func(context.Context, *store.Store) error
	// AfterOpen runs when a journal has been opened or unlocked and before the
	// first request is let in, so nothing else is using it. The photo clean-up
	// uses this. It returns a notice for the owner, or "". It is best effort.
	AfterOpen func(context.Context, *store.Store) string
	// KDF overrides the Argon2id settings for new vaults. Tests only.
	KDF *KDFParams

	step func(string) // crash tests
}

// Manager is the vault. All methods are safe for concurrent use.
type Manager struct {
	dir string
	o   Options
	log *slog.Logger
	now func() time.Time

	// opMu admits one vault operation at a time. Derivations and the on-disk
	// steps all happen under it, so parallel requests cannot pile up memory.
	opMu sync.Mutex

	// Wrong-key throttling, guarded by opMu like every derivation.
	failures  int
	notBefore time.Time

	mu         sync.Mutex // everything below
	state      State
	problem    *Problem
	encrypted  bool
	notice     string
	st         *store.Store
	key        *memguard.LockedBuffer
	mediaKey   *memguard.LockedBuffer // wraps photo file keys; derived from key, never the key itself
	gateOpen   bool                   // requests may start
	inflight   int
	drained    chan struct{}
	leases     map[*lease]struct{}
	lastActive time.Time
	pending    *pending

	closed atomic.Bool
	done   chan struct{}
	wg     sync.WaitGroup
}

type lease struct {
	cancel  context.CancelFunc
	wrapper *media.Wrapper // nil for a plain journal or a request that asked for no keys
}

// New inspects the data folder, which the caller has locked with datadir, and
// opens a plain journal if that is what is there. It never creates a journal.
func New(ctx context.Context, dir string, o Options) (*Manager, error) {
	if o.Logger == nil {
		o.Logger = slog.New(slog.DiscardHandler)
	}
	if o.IdleTimeout == 0 {
		o.IdleTimeout = DefaultIdleTimeout
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.CheckEvery <= 0 {
		o.CheckEvery = 10 * time.Second
	}
	if o.DrainTimeout <= 0 {
		o.DrainTimeout = 5 * time.Second
	}
	if o.PendingTTL <= 0 {
		o.PendingTTL = 10 * time.Minute
	}
	if o.step == nil {
		o.step = func(string) {}
	}
	m := &Manager{dir: dir, o: o, log: o.Logger, now: o.Now, leases: map[*lease]struct{}{}, done: make(chan struct{})}
	m.opMu.Lock()
	err := m.refreshLocked(ctx)
	m.opMu.Unlock()
	if err != nil {
		return nil, err
	}
	m.wg.Add(1)
	go m.idleLoop()
	return m, nil
}

// refreshLocked re-reads the files and moves to the state they describe. opMu
// must be held, and the journal must not be open.
func (m *Manager) refreshLocked(ctx context.Context) error {
	d := inspect(m.dir, m.o.step)
	m.mu.Lock()
	m.problem, m.notice = d.problem, noticeFor(d)
	m.encrypted = d.state == StateLocked
	m.state = d.state
	m.mu.Unlock()
	switch d.state {
	case StateProblem:
		m.log.Error("data folder needs attention", "code", d.problem.Code)
	case StateOpen:
		st, err := store.Open(ctx, m.dir, nil)
		if err != nil {
			return err
		}
		note := m.afterOpen(ctx, st)
		m.publish(st, nil)
		m.addNotice(note)
	}
	for _, f := range d.failed {
		m.log.Warn("could not remove a readable leftover; will retry at the next start", "file", f)
	}
	if d.removed+d.photos > 0 {
		m.log.Info("removed readable leftovers from before encryption", "count", d.removed, "photos", d.photos)
	}
	return nil
}

func noticeFor(d disk) string {
	switch {
	case len(d.failed) > 0:
		return "Some unencrypted copies of the journal or its photos from before encryption could not be deleted (" +
			strings.Join(d.failed, ", ") + "). They are still readable. The app will try again the next time it starts."
	case d.removed+d.photos > 0:
		return "Finished removing unencrypted copies of the journal and its photos that an earlier encryption left behind."
	}
	return ""
}

func (m *Manager) afterOpen(ctx context.Context, st *store.Store) string {
	if m.o.AfterOpen == nil {
		return ""
	}
	return m.o.AfterOpen(ctx, st)
}

func (m *Manager) addNotice(n string) {
	if n == "" {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.notice != "" {
		m.notice += " "
	}
	m.notice += n
}

// publish makes st the open journal and lets requests in.
func (m *Manager) publish(st *store.Store, key *memguard.LockedBuffer) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.st, m.key = st, key
	m.mediaKey = nil
	if key != nil {
		if wk, err := media.DeriveWrapKey(key.Bytes()); err == nil {
			m.mediaKey = memguard.NewBufferFromBytes(wk) // wipes wk
		}
	}
	m.encrypted = key != nil
	m.state = StateOpen
	m.gateOpen = true
	m.lastActive = m.now()
}

// Status is a snapshot for the UI.
type Status struct {
	State       State    `json:"state"`
	Encrypted   bool     `json:"encrypted"`
	Problem     *Problem `json:"problem,omitempty"`
	Notice      string   `json:"notice,omitempty"`
	IdleSeconds int      `json:"idle_timeout_seconds"`
	MinChars    int      `json:"min_passphrase_chars"`
}

func (m *Manager) Status() Status {
	m.mu.Lock()
	defer m.mu.Unlock()
	return Status{State: m.state, Encrypted: m.encrypted, Problem: m.problem, Notice: m.notice,
		IdleSeconds: int(max(m.o.IdleTimeout, 0) / time.Second), MinChars: MinPassphraseChars}
}

// Refresh looks at the files again if the journal is not set up or has a
// problem, so fixing the folder by hand needs no restart. It never touches an
// open or locked journal.
func (m *Manager) Refresh(ctx context.Context) error {
	st := m.Status().State
	if st != StateProblem && st != StateNeedsSetup {
		return nil
	}
	if !m.opMu.TryLock() {
		return nil
	}
	defer m.opMu.Unlock()
	if s := m.Status().State; s != StateProblem && s != StateNeedsSetup {
		return nil
	}
	return m.refreshLocked(ctx)
}

// unavailableLocked says why there is no open journal. mu must be held.
func (m *Manager) unavailableLocked() error {
	switch m.state {
	case StateNeedsSetup:
		return ErrNeedsSetup
	case StateProblem:
		return &ProblemError{*m.problem}
	case StateWorking:
		return ErrBusy
	}
	return ErrLocked
}

// Acquire admits a request to the journal. Lock waits for every lease to be
// released, so the returned store stays usable until then. The context given
// back is cancelled if Lock runs out of patience. Call release exactly when
// done; it is safe to call twice.
func (m *Manager) Acquire(ctx context.Context) (context.Context, *store.Store, func(), error) {
	lctx, st, _, release, err := m.acquire(ctx, false)
	return lctx, st, release, err
}

// AcquireFiles is Acquire for a request that reads or writes photo files. It
// also returns the means to wrap and unwrap file keys, or nil for a plain
// journal. The wrapper stops working when the journal locks, even if the
// request is still running by then.
func (m *Manager) AcquireFiles(ctx context.Context) (context.Context, *store.Store, media.KeyWrapper, func(), error) {
	return m.acquire(ctx, true)
}

func (m *Manager) acquire(ctx context.Context, files bool) (context.Context, *store.Store, media.KeyWrapper, func(), error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.gateOpen {
		return nil, nil, nil, nil, m.unavailableLocked()
	}
	if m.idleExpiredLocked() {
		// A suspended laptop wakes up here before the next timer tick.
		go m.lockIfIdle()
		return nil, nil, nil, nil, ErrLocked
	}
	l := &lease{}
	var kw media.KeyWrapper
	if files && m.mediaKey != nil {
		w, err := media.NewKeyWrapper(m.mediaKey.Bytes())
		if err != nil {
			return nil, nil, nil, nil, err
		}
		l.wrapper, kw = w, w
	}
	m.inflight++
	lctx, cancel := context.WithCancel(ctx)
	l.cancel = cancel
	m.leases[l] = struct{}{}
	var once sync.Once
	release := func() {
		once.Do(func() {
			cancel()
			m.mu.Lock()
			defer m.mu.Unlock()
			delete(m.leases, l)
			if m.inflight--; m.inflight == 0 && m.drained != nil {
				close(m.drained)
				m.drained = nil
			}
		})
	}
	return lctx, m.st, kw, release, nil
}

// Dir is the data folder, where photo files live next to the database.
func (m *Manager) Dir() string { return m.dir }

// Touch records real use. Background polling must not call it. It cannot revive
// a session that already ran out: the first keypress after the machine slept
// may arrive before the idle check does.
func (m *Manager) Touch() {
	m.mu.Lock()
	defer m.mu.Unlock()
	switch {
	case m.idleExpiredLocked():
		go m.lockIfIdle()
	case m.gateOpen:
		m.lastActive = m.now()
	}
}

// idleExpiredLocked is true when an unlocked encrypted journal has been idle
// too long. Go's monotonic clock may stop while the machine sleeps, which
// would make a laptop closed overnight look busy, so the wall clock counts
// too and the larger of the two elapsed times wins.
func (m *Manager) idleExpiredLocked() bool {
	if m.o.IdleTimeout < 0 || !m.encrypted || !m.gateOpen {
		return false
	}
	now := m.now()
	mono := now.Sub(m.lastActive)
	wall := now.Round(0).Sub(m.lastActive.Round(0))
	return max(mono, wall) >= m.o.IdleTimeout
}

func (m *Manager) lockIfIdle() {
	m.opMu.Lock()
	defer m.opMu.Unlock()
	m.mu.Lock()
	idle := m.idleExpiredLocked()
	m.mu.Unlock()
	if idle {
		m.log.Info("locking after idle timeout")
		m.lockLocked(context.Background())
	}
}

func (m *Manager) idleLoop() {
	defer m.wg.Done()
	t := time.NewTicker(m.o.CheckEvery)
	defer t.Stop()
	for {
		select {
		case <-m.done:
			return
		case <-t.C:
			m.mu.Lock()
			idle := m.idleExpiredLocked()
			m.mu.Unlock()
			if idle {
				m.lockIfIdle()
			}
		}
	}
}

// Lock closes the journal and wipes its key. It stops new requests, waits for
// those in progress, runs the BeforeLock hooks, checkpoints and closes the
// database, and only then wipes the key.
func (m *Manager) Lock(ctx context.Context) error {
	// Locking matters more than the other operations, so it waits a little for
	// an unlock or an idle lock to finish instead of failing at once.
	deadline := time.Now().Add(2 * m.o.DrainTimeout)
	for !m.opMu.TryLock() {
		if time.Now().After(deadline) || ctx.Err() != nil {
			return ErrBusy
		}
		time.Sleep(5 * time.Millisecond)
	}
	defer m.opMu.Unlock()
	m.mu.Lock()
	switch {
	case m.state == StateLocked:
		m.mu.Unlock()
		return nil // already locked
	case m.state != StateOpen:
		err := m.unavailableLocked()
		m.mu.Unlock()
		return err
	case !m.encrypted:
		m.mu.Unlock()
		return ErrNotEncrypted
	}
	m.mu.Unlock()
	return m.lockLocked(ctx)
}

// lockLocked is Lock with opMu held and the state already checked.
func (m *Manager) lockLocked(ctx context.Context) error {
	m.mu.Lock()
	if m.state != StateOpen || !m.encrypted {
		m.mu.Unlock()
		return nil
	}
	m.gateOpen = false // no new request starts from here on
	m.state = StateWorking
	st, key := m.st, m.key
	m.mu.Unlock()

	m.drain()
	for _, hook := range m.o.BeforeLock {
		hctx, cancel := context.WithTimeout(ctx, m.o.DrainTimeout)
		if err := hook(hctx, st); err != nil {
			m.log.Error("saving before lock failed", "type", errType(err))
		}
		cancel()
	}
	// A request that is still running after the drain has had its chance: it
	// loses the means to open photo files before the keys go.
	m.mu.Lock()
	for l := range m.leases {
		if l.wrapper != nil {
			l.wrapper.Close()
		}
	}
	m.mu.Unlock()
	// Close checkpoints the WAL and waits for any query still running.
	err := st.Close()
	key.Destroy() // only after the database is closed: the pool reads this key
	m.mu.Lock()
	if m.mediaKey != nil {
		m.mediaKey.Destroy()
	}
	m.st, m.key, m.mediaKey = nil, nil, nil
	m.state = StateLocked
	m.mu.Unlock()
	if err != nil {
		m.log.Error("closing the journal", "type", errType(err), "sqlite_code", sqliteCode(err))
	}
	return err
}

// drain waits for requests in progress, then cancels the ones that remain. A
// handler that ignores cancellation is not waited for beyond that: database/sql
// answers it with an error once the database is closed, never with a crash.
func (m *Manager) drain() {
	for range 2 {
		m.mu.Lock()
		if m.inflight == 0 {
			m.mu.Unlock()
			return
		}
		ch := make(chan struct{})
		m.drained = ch
		m.mu.Unlock()
		select {
		case <-ch:
			return
		case <-time.After(m.o.DrainTimeout):
		}
		m.mu.Lock()
		for l := range m.leases {
			l.cancel()
		}
		m.mu.Unlock()
	}
	m.log.Warn("requests still running while locking")
}

// Shutdown locks an encrypted journal, or just closes a plain one, and stops
// the background work. Call it once, after the HTTP server has stopped.
func (m *Manager) Shutdown(ctx context.Context) error {
	if !m.closed.CompareAndSwap(false, true) {
		return nil
	}
	close(m.done)
	m.wg.Wait()
	m.opMu.Lock()
	defer m.opMu.Unlock()
	m.mu.Lock()
	if m.pending != nil {
		m.pending.wipe()
		m.pending = nil
	}
	st, enc := m.state, m.encrypted
	m.mu.Unlock()
	if st != StateOpen {
		return nil
	}
	if enc {
		return m.lockLocked(ctx)
	}
	m.mu.Lock()
	m.gateOpen = false
	s := m.st
	m.st = nil
	m.state = StateLocked
	m.mu.Unlock()
	m.drain()
	return s.Close()
}

// errType names an error's type: the text of an error may quote journal data.
func errType(err error) string { return fmt.Sprintf("%T", err) }

func sqliteCode(err error) int {
	c, _ := sqlite.ErrorCode(err)
	return c
}

// CheckMemoryLock reports, before anything else is set up, whether this
// process may lock memory. memguard panics on first use when it cannot, which
// would otherwise surface as a crash on the first unlock. Rootless Podman caps
// locked memory at 8 MiB, which is plenty: keys are a few pages.
func CheckMemoryLock() (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = errors.New("this process cannot lock memory (mlock failed), so keys could be written to swap; " +
				"raise the memory-lock limit (compose.yaml sets ulimits.memlock) or run with enough privilege")
		}
	}()
	memguard.NewBuffer(KeyLen).Destroy()
	return nil
}
