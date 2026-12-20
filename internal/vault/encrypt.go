package vault

import (
	"context"
	"errors"
	"fmt"

	"github.com/priyan-ssh/ai-journal/internal/sqlite"
	"github.com/priyan-ssh/ai-journal/internal/store"
)

// encryptExisting turns the open plain journal into an encrypted one.
//
// Order on disk, and why a crash at any point is safe (the same code,
// rollForward, finishes it at the next start):
//
//  1. Requests are stopped and the plain database is checkpointed and closed,
//     so journal.db has no -wal and nothing can change under the export.
//  2. journal.new.db is written from journal.db, which is only read, then
//     reopened with the key and compared table by table, and synced.
//     Crash here: no vault.json exists, so the next start deletes the new
//     file and the plain journal is exactly as it was.
//     2b. Every photo file is copied, encrypted under a new random name, into
//     media.new and thumbs.new (the plain media and thumbs are not touched),
//     read back and compared by hash, and its new name and wrapped key are
//     written into journal.new.db only; then that database is checked again.
//     Crash here: as above, and the next start also deletes media.new and
//     thumbs.new, which nothing but the new database refers to. This works
//     while the journal is still locked, without reading any database.
//  3. vault.json is written as a temporary file, synced, and renamed into
//     place; the folder is synced. This rename is the commit point. Crash
//     before it: as above. Crash after it: vault.json and journal.new.db are
//     both complete, and the next start finishes with step 4.
//  4. The plain -wal and -shm files are removed, so an old log can never be
//     applied to the new database; media becomes media.old and media.new
//     becomes media, the same for thumbs; then journal.new.db is renamed over
//     journal.db. The old plain file disappears in that same atomic step.
//     Every rename can be repeated, so a crash between them is finished at
//     the next start. Until journal.db is replaced, the plain database exists
//     but is never opened again, because vault.json is committed.
//  5. Plain pre-migration copies (journal.pre-v*), media.old and thumbs.old
//     are deleted, file by file. If that is cut short, or a deletion fails,
//     the next start deletes the rest and the owner is told until it is done.
//
// vault.json is in place before the encrypted file takes the name, never
// after: the reverse order would leave an encrypted journal with no key.
func (m *Manager) encryptExisting(ctx context.Context, p *pending) (*Result, error) {
	if err := m.requireForKind(true); err != nil {
		return nil, err
	}
	if err := m.checkSpace(); err != nil {
		return nil, err
	}
	// The slow key derivation comes first, while the journal still serves requests.
	key, data, err := m.newKeyMaterial(p)
	if err != nil {
		return nil, err
	}

	m.mu.Lock()
	m.gateOpen = false
	m.state = StateWorking
	st := m.st
	m.mu.Unlock()
	m.drain()
	reopen := func() {
		if st2, err := store.Open(context.Background(), m.dir, nil); err != nil {
			m.log.Error("reopening the plain journal", "type", errType(err))
			m.mu.Lock()
			m.st = nil
			m.state = StateLocked
			m.mu.Unlock()
		} else {
			m.publish(st2, nil)
		}
	}
	fail := func(err error) (*Result, error) {
		key.Destroy()
		m.removeNew()
		reopen()
		return nil, err
	}

	if err := st.Close(); err != nil { // checkpoint, then close
		return fail(err)
	}
	if hasData(m.path(dbName + "-wal")) {
		return fail(errors.New("vault: journal.db-wal is not empty after closing the journal"))
	}
	m.removeNew()
	m.o.step("plain-closed")

	want, err := sqlite.ExportEncrypted(ctx, m.path(dbName), m.path(newDBName), key.Bytes())
	if err != nil {
		return fail(fmt.Errorf("vault: exporting: %w", err))
	}
	m.o.step("exported")
	got, err := sqlite.Check(ctx, m.path(newDBName), key.Bytes())
	if err == nil {
		err = want.Equal(got)
	}
	if err != nil {
		return fail(fmt.Errorf("vault: verifying the encrypted copy: %w", err))
	}
	if hasData(m.path(newDBName + "-wal")) {
		return fail(errors.New("vault: the new database was left with a write-ahead log"))
	}
	if err := m.encryptMedia(ctx, key); err != nil {
		return fail(err)
	}
	m.o.step("media-copied")
	// The database was changed by the photo step: look at it again.
	got, err = sqlite.Check(ctx, m.path(newDBName), key.Bytes())
	if err == nil {
		want.Counts["media_gc"] = 0 // emptied on purpose: those files were in the plain folders
		err = want.Equal(got)
	}
	if err != nil {
		return fail(fmt.Errorf("vault: verifying the encrypted copy with its photos: %w", err))
	}
	if hasData(m.path(newDBName + "-wal")) {
		return fail(errors.New("vault: the new database was left with a write-ahead log"))
	}
	if err := syncDir(m.dir); err != nil {
		return fail(err)
	}
	if err := ctx.Err(); err != nil {
		return fail(err)
	}
	m.o.step("verified")
	return m.commitAndOpen(ctx, key, data, reopen)
}
