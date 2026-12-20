package vault

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"

	"github.com/priyan-ssh/ai-journal/internal/media"
	"github.com/priyan-ssh/ai-journal/internal/store"
)

// Files in the data folder that the vault cares about. journal.new.db and
// vault.json.tmp exist only while a setup, an encryption or a passphrase
// change is in progress.
const (
	dbName       = store.DBFile
	vaultName    = "vault.json"
	vaultTmpName = "vault.json.tmp"
	newDBName    = "journal.new.db"

	// While a journal is being encrypted, its photos are copied, encrypted, into
	// media.new and thumbs.new. After the commit they take the places of media
	// and thumbs, which become media.old and thumbs.old and are deleted.
	newSuffix = ".new"
	oldSuffix = ".old"
)

var photoDirs = [...]string{media.MediaDir, media.ThumbsDir}

const plainHeader = "SQLite format 3\x00"

// Problem is a state of the data folder that the server will not touch. The
// message tells the owner what to do.
type Problem struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

type dbKind int

const (
	dbAbsent dbKind = iota // missing or empty
	dbPlain
	dbOther // anything else: SQLCipher files look like random bytes
	dbTooShort
)

func headerKind(path string) (dbKind, error) {
	f, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return dbAbsent, nil
	}
	if err != nil {
		return 0, err
	}
	defer f.Close()
	head := make([]byte, len(plainHeader))
	n, err := io.ReadFull(f, head)
	switch {
	case n == 0 && (err == io.EOF):
		return dbAbsent, nil
	case err != nil && !errors.Is(err, io.ErrUnexpectedEOF):
		return 0, err
	case n < len(plainHeader):
		return dbTooShort, nil
	case bytes.Equal(head, []byte(plainHeader)):
		return dbPlain, nil
	}
	return dbOther, nil
}

// disk is what the files in the data folder say about the journal.
type disk struct {
	state   State // needsSetup, locked, open (plain) or problem
	problem *Problem
	vault   *vaultFile
	// removed and failed report plain leftovers deleted, or left, by this look.
	removed int
	photos  int // photo files deleted from media.old and thumbs.old
	failed  []string
}

var errVaultAbsent = errors.New("no vault.json")

// readVault returns errVaultAbsent, a *damagedError, or the parsed file.
type damagedError struct{ reason string }

func (e *damagedError) Error() string { return e.reason }

func readVault(dir string) (*vaultFile, error) {
	b, err := os.ReadFile(filepath.Join(dir, vaultName))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, errVaultAbsent
	}
	if err != nil {
		return nil, err
	}
	f, err := parseVaultFile(b)
	if err != nil {
		return nil, &damagedError{err.Error()}
	}
	return f, nil
}

// inspect decides the state from the files alone, strictly. It first finishes
// or undoes what an interrupted setup, encryption or passphrase change left
// behind, because those leftovers are expected after a crash and not a
// problem. Everything else that does not fit is reported as a Problem, and
// nothing is created, deleted or overwritten in that case.
func inspect(dir string, step func(string)) disk {
	p := func(code, msg string) disk {
		return disk{state: StateProblem, problem: &Problem{code, msg}}
	}
	path := func(name string) string { return filepath.Join(dir, name) }

	v, verr := readVault(dir)
	var dmg *damagedError
	switch {
	case errors.As(verr, &dmg):
		return p("vault_damaged", "vault.json is damaged ("+dmg.reason+"), so the journal cannot be unlocked. Nothing has been changed. "+
			"Restore vault.json from a backup, or copy it from another copy of this journal. If you have neither, the recovery key cannot help, because the wrapped key it opens is in this file.")
	case verr != nil && !errors.Is(verr, errVaultAbsent):
		return p("io", "Cannot read vault.json: "+fsReason(verr))
	}
	vaultAbsent := errors.Is(verr, errVaultAbsent)

	kind, err := headerKind(path(dbName))
	if err != nil {
		return p("io", "Cannot read journal.db: "+fsReason(err))
	}

	// 1. Leftovers of an interrupted setup, encryption or passphrase change.
	if exists(path(newDBName)) || exists(path(vaultTmpName)) || exists(path(media.MediaDir+newSuffix)) || exists(path(media.ThumbsDir+newSuffix)) {
		switch {
		case vaultAbsent:
			// The vault was never committed, so no key was ever stored: whatever
			// was being built is useless and the previous state is complete. The
			// encrypted photo copies are only ever referenced by that new
			// database, so they go with it; the plain photos are not touched.
			for _, n := range []string{newDBName, newDBName + "-wal", newDBName + "-shm", vaultTmpName} {
				if err := removeIfExists(path(n)); err != nil {
					return p("io", "Cannot remove the leftover "+n+": "+fsReason(err))
				}
			}
			for _, d := range photoDirs {
				if err := os.RemoveAll(path(d + newSuffix)); err != nil {
					return p("io", "Cannot remove the leftover "+d+newSuffix+": "+fsReason(err))
				}
			}
		default:
			if err := removeIfExists(path(vaultTmpName)); err != nil {
				return p("io", "Cannot remove the leftover "+vaultTmpName+": "+fsReason(err))
			}
			if exists(path(newDBName)) && (kind == dbAbsent || kind == dbPlain) {
				// The vault is committed, so the new database is the journal.
				if d, ok := rollForward(dir, step); !ok {
					return d
				}
				kind = dbOther
			}
		}
		syncDir(dir)
	}

	// 2. What is left must be one of the known good combinations.
	switch {
	case kind == dbTooShort:
		return p("db_damaged", "journal.db is too short to be a database. Nothing has been changed. Restore it from a backup.")
	case kind == dbAbsent && vaultAbsent:
		if hasData(path(dbName + "-wal")) {
			return p("stray_wal", "journal.db-wal is here without journal.db. It may hold journal entries, so a new journal has NOT been created. Nothing has been changed. "+
				"Restore journal.db from a backup, or keep these files for help recovering them.")
		}
		return disk{state: StateNeedsSetup}
	case kind == dbAbsent:
		return p("vault_without_database", "vault.json is here but journal.db is missing or empty. A new journal has NOT been created, so nothing is overwritten. "+
			"Restore journal.db from a backup (keep vault.json), or look for it in another folder. If this folder is meant to start fresh, move vault.json out of it.")
	case kind == dbPlain && vaultAbsent:
		return disk{state: StateOpen}
	case kind == dbPlain:
		return p("plain_database_with_vault", "journal.db is a plain (unencrypted) database, but vault.json is also here. This is not a state the app creates, so nothing has been changed. "+
			"If you restored an older plain copy of journal.db over the encrypted one, put the encrypted journal.db back. If you deliberately want to use the plain database, move vault.json out of this folder.")
	case vaultAbsent:
		return p("encrypted_without_vault", "journal.db is encrypted but vault.json is missing, so it cannot be opened. A new journal has NOT been created, so nothing is overwritten. "+
			"Restore vault.json from a backup of this journal (it is included in every backup). Without it only the original data key could open the database.")
	}
	d := disk{state: StateLocked, vault: v}
	d.removed, d.photos, d.failed = removePlainLeftovers(dir, step)
	return d
}

// rollForward completes an encryption or setup whose vault.json is already
// committed: the plain sidecar files go, and the new database takes the
// journal's place. Every step can be repeated after a crash.
func rollForward(dir string, step func(string)) (disk, bool) {
	path := func(name string) string { return filepath.Join(dir, name) }
	prob := func(code, msg string) (disk, bool) {
		return disk{state: StateProblem, problem: &Problem{code, msg}}, false
	}
	// It was verified before vault.json was committed. Look again anyway, because
	// the rename below replaces the only other copy of the journal.
	if kind, err := headerKind(path(newDBName)); err != nil {
		return prob("io", "Cannot read "+newDBName+": "+fsReason(err))
	} else if kind != dbOther {
		return prob("new_database_damaged", newDBName+" was left by an interrupted setup or encryption, but it is not an encrypted database, so it has NOT replaced journal.db. Nothing has been changed. "+
			"Keep all files in this folder and restore the journal from a backup, or ask for help recovering it.")
	}
	// A plain write-ahead log must never be applied to the new database, but
	// deleting one that holds data would lose it. The app always closes the
	// plain database cleanly first, so a non-empty one is not ours to judge.
	if hasData(path(dbName + "-wal")) {
		return prob("unexpected_wal", "journal.db-wal holds changes that were never merged into journal.db, and an interrupted setup or encryption needs to replace journal.db. Nothing has been changed. "+
			"Keep all files in this folder and do not delete anything.")
	}
	for _, n := range []string{dbName + "-wal", dbName + "-shm"} {
		if err := removeIfExists(path(n)); err != nil {
			return prob("io", "Cannot remove "+n+": "+fsReason(err))
		}
	}
	step("sidecars-removed")
	if err := swapPhotoDirs(dir, step); err != nil {
		return prob("io", "Cannot put the encrypted photos in place: "+fsReason(err))
	}
	if err := os.Rename(path(newDBName), path(dbName)); err != nil {
		return prob("io", "Cannot move the new database into place: "+fsReason(err))
	}
	if err := syncDir(dir); err != nil {
		return prob("io", "Cannot save the folder after moving the new database into place: "+fsReason(err))
	}
	step("db-installed")
	return disk{}, true
}

// removePlainLeftovers deletes readable copies that a journal which is now
// encrypted must not keep: the pre-migration copies made while it was plain.
// Encrypted copies (made by later migrations) are kept; the file header tells
// them apart. A failure is returned, not fatal: the next start tries again.
func removePlainLeftovers(dir string, step func(string)) (removed, photos int, failed []string) {
	matches, _ := filepath.Glob(filepath.Join(dir, "journal.pre-v*"))
	for _, m := range matches {
		kind, err := headerKind(m)
		if err != nil {
			failed = append(failed, filepath.Base(m))
			continue
		}
		if kind != dbPlain {
			continue
		}
		if err := removeFile(m); err != nil {
			failed = append(failed, filepath.Base(m))
			continue
		}
		removed++
		step("leftover-removed")
	}
	// The plain photos that an encryption replaced.
	for _, d := range photoDirs {
		old := filepath.Join(dir, d+oldSuffix)
		if !exists(old) {
			continue
		}
		n, err := removeTree(old, step)
		photos += n
		if err != nil {
			failed = append(failed, d+oldSuffix)
		}
	}
	if removed+photos > 0 {
		syncDir(dir)
	}
	return removed, photos, failed
}

// swapPhotoDirs puts the encrypted photo folders in the place of the plain
// ones. It only runs once vault.json is committed, and every step can be
// repeated: media becomes media.old, then media.new becomes media. A folder
// with no .new beside it has nothing to swap (the journal had no photos, or
// this was done before the crash).
func swapPhotoDirs(dir string, step func(string)) error {
	for _, d := range photoDirs {
		cur, nw, old := filepath.Join(dir, d), filepath.Join(dir, d+newSuffix), filepath.Join(dir, d+oldSuffix)
		if !exists(nw) {
			continue
		}
		if exists(cur) {
			if exists(old) {
				return fmt.Errorf("%s and %s are both there", d+oldSuffix, d)
			}
			if err := os.Rename(cur, old); err != nil {
				return err
			}
			step("media-old-moved")
		}
		if err := os.Rename(nw, cur); err != nil {
			return err
		}
		step("media-new-moved")
	}
	return syncDir(dir)
}

// removeTree deletes a folder of readable photos, file by file, so that one
// failure does not stop the rest. It counts the files removed and returns an
// error if anything is left.
func removeTree(root string, step func(string)) (int, error) {
	var removed int
	var first error
	entries, err := os.ReadDir(root)
	if err != nil {
		return 0, err
	}
	for _, e := range entries {
		if err := removeFile(filepath.Join(root, e.Name())); err != nil && !errors.Is(err, fs.ErrNotExist) {
			if first == nil {
				first = err
			}
			continue
		}
		removed++
		step("photo-leftover-removed")
	}
	if first == nil {
		first = os.Remove(root)
	}
	return removed, first
}

// hasData reports whether the file exists and is not empty.
func hasData(p string) bool {
	fi, err := os.Stat(p)
	return err == nil && fi.Size() > 0
}

// removeFile deletes a readable leftover. Tests replace it to make deletion fail.
var removeFile = os.Remove

func exists(p string) bool {
	_, err := os.Lstat(p)
	return err == nil
}

func removeIfExists(p string) error {
	if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// syncDir makes renames and deletions in dir durable.
func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

// writeSynced writes data to a new file with mode 0600 and syncs it.
func writeSynced(path string, data []byte) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// replaceVault durably replaces vault.json with data: temp file, fsync, rename,
// fsync of the folder. A crash leaves the old file or the new one.
func replaceVault(dir string, data []byte, step func(string)) error {
	tmp := filepath.Join(dir, vaultTmpName)
	if err := writeSynced(tmp, data); err != nil {
		return err
	}
	step("vault-tmp-written")
	if err := os.Rename(tmp, filepath.Join(dir, vaultName)); err != nil {
		return err
	}
	if err := syncDir(dir); err != nil {
		return err
	}
	step("vault-committed")
	return nil
}

func freeBytes(dir string) (uint64, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(dir, &st); err != nil {
		return 0, err
	}
	return st.Bavail * uint64(st.Bsize), nil
}

// fsReason shortens a file system error without the full path.
func fsReason(err error) string {
	var pe *fs.PathError
	if errors.As(err, &pe) {
		return fmt.Sprintf("%s %s: %v", pe.Op, filepath.Base(pe.Path), pe.Err)
	}
	return err.Error()
}
