package media

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sync"
)

// Folder names inside the data folder. Originals are in media; the screen-sized
// and thumbnail JPEGs are in thumbs.
const (
	MediaDir  = "media"
	ThumbsDir = "thumbs"
)

// File names are 32 random hex digits with no extension. A temporary file has
// ".tmp" added while it is being written. Only names of exactly these shapes
// are ever touched by clean-up.
var (
	namePattern = regexp.MustCompile(`^[0-9a-f]{32}$`)
	tmpPattern  = regexp.MustCompile(`^[0-9a-f]{32}\.tmp$`)
)

func ValidName(s string) bool { return namePattern.MatchString(s) }

// Ref is where a stored file is, and what it must be. Key is the wrapped file
// key; it is nil in a plain journal.
type Ref struct {
	Name   string
	Size   int64 // of the plain content
	SHA256 string
	Key    []byte
}

// Files keeps photo files under a data folder.
type Files struct {
	root   string
	mu     sync.Mutex
	active map[string]struct{} // names being written, which clean-up must leave alone
}

func NewFiles(root string) *Files { return &Files{root: root, active: map[string]struct{}{}} }

func dirName(kind Kind) string {
	if kind == KindOriginal {
		return MediaDir
	}
	return ThumbsDir
}

func (f *Files) dir(kind Kind) string { return filepath.Join(f.root, dirName(kind)) }

func randomName() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

// Reserve makes a new file name and protects it from clean-up until Forget.
func (f *Files) Reserve() (string, error) {
	name, err := randomName()
	if err != nil {
		return "", err
	}
	f.mu.Lock()
	f.active[name] = struct{}{}
	f.mu.Unlock()
	return name, nil
}

// Busy reports whether a name is reserved by an upload that is still running.
func (f *Files) Busy(name string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	_, ok := f.active[name]
	return ok
}

// Put stores data as a new file under a name from Reserve, durably: written to
// a temporary name, synced, and renamed. The folder itself is synced by
// SyncDirs, which the caller runs once for all the files of a photo, before
// recording them in the database.
func (f *Files) Put(kind Kind, id, name string, data []byte, w KeyWrapper) (Ref, error) {
	return writeFile(f.dir(kind), name, kind, id, bytes.NewReader(data), w)
}

// Forget ends a name's protection from clean-up: call it when the database row
// that refers to the file exists, or the file was removed.
func (f *Files) Forget(names ...string) {
	f.mu.Lock()
	for _, n := range names {
		delete(f.active, n)
	}
	f.mu.Unlock()
}

// writeFile creates dir/name from r, encrypting when w is set, and returns what
// the database must record. It hashes the plain content as it goes.
func writeFile(dir, name string, kind Kind, id string, r io.Reader, w KeyWrapper) (Ref, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return Ref{}, err
	}
	tmp, final := filepath.Join(dir, name+".tmp"), filepath.Join(dir, name)
	out, err := os.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return Ref{}, err
	}
	fail := func(err error) (Ref, error) {
		out.Close()
		os.Remove(tmp)
		return Ref{}, err
	}
	h := sha256.New()
	cr := &countReader{r: io.TeeReader(r, h)}
	ref := Ref{Name: name}
	if w == nil {
		_, err = io.Copy(out, cr)
	} else {
		var key []byte
		if key, err = newFileKey(); err == nil {
			defer wipe(key)
			if ref.Key, err = w.Wrap(key, id, kind); err == nil {
				err = encryptStream(out, cr, key, id, kind)
			}
		}
	}
	if err != nil {
		return fail(err)
	}
	if err := out.Sync(); err != nil {
		return fail(err)
	}
	if err := out.Close(); err != nil {
		os.Remove(tmp)
		return Ref{}, err
	}
	if err := os.Rename(tmp, final); err != nil {
		os.Remove(tmp)
		return Ref{}, err
	}
	ref.Size, ref.SHA256 = cr.n, hex.EncodeToString(h.Sum(nil))
	return ref, nil
}

type countReader struct {
	r io.Reader
	n int64
}

func (c *countReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	return n, err
}

func wipe(b []byte) {
	for i := range b {
		b[i] = 0
	}
}

// Wipe zeroes a buffer that held a key or a photo.
func Wipe(b []byte) { wipe(b) }

// SyncDirs makes new files, and removals, durable.
func (f *Files) SyncDirs() error {
	var errs []error
	for _, d := range []string{MediaDir, ThumbsDir} {
		errs = append(errs, syncDirIfExists(filepath.Join(f.root, d)))
	}
	return errors.Join(errs...)
}

func syncDirIfExists(dir string) error {
	d, err := os.Open(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

// Read returns the plain content of a stored file, after checking it: the size
// must match, and the file must authenticate (encrypted) or hash right (plain).
// The caller should have reserved memory for ref.Size bytes.
func (f *Files) Read(kind Kind, id string, ref Ref, w KeyWrapper) ([]byte, error) {
	return readFile(f.dir(kind), kind, id, ref, w)
}

func readFile(dir string, kind Kind, id string, ref Ref, w KeyWrapper) ([]byte, error) {
	if !ValidName(ref.Name) || ref.Size < 0 {
		return nil, ErrDamaged
	}
	// A journal that is encrypted never serves a file that is not, and the
	// other way round: either is a leftover or a swap.
	if (w == nil) != (ref.Key == nil) {
		return nil, ErrDamaged
	}
	file, err := os.Open(filepath.Join(dir, ref.Name))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, ErrMissing
	}
	if err != nil {
		return nil, err
	}
	defer file.Close()
	out := make([]byte, 0, ref.Size)
	if w == nil {
		// +1 to notice a file that is longer than it should be.
		out, err = io.ReadAll(io.LimitReader(file, ref.Size+1))
		if err != nil {
			return nil, err
		}
		if sum := sha256.Sum256(out); int64(len(out)) != ref.Size || hex.EncodeToString(sum[:]) != ref.SHA256 {
			return nil, ErrDamaged
		}
		return out, nil
	}
	key, err := w.Unwrap(ref.Key, id, kind)
	if err != nil {
		return nil, err
	}
	defer wipe(key)
	err = decryptStream(file, key, id, kind, func(p []byte) error {
		if int64(len(out)+len(p)) > ref.Size {
			return ErrDamaged
		}
		out = append(out, p...)
		return nil
	})
	if err == nil && int64(len(out)) != ref.Size {
		err = ErrDamaged
	}
	if err != nil {
		wipe(out)
		return nil, err
	}
	return out, nil
}

// Remove deletes one file by name, and what an interrupted write of it may have
// left; a missing file is fine. Only names of this app's own shape are accepted.
func (f *Files) Remove(dir, name string) error {
	if (dir != MediaDir && dir != ThumbsDir) || !ValidName(name) {
		return fmt.Errorf("media: refusing to remove %q", name)
	}
	var errs []error
	for _, n := range []string{name, name + ".tmp"} {
		if err := os.Remove(filepath.Join(f.root, dir, n)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// RemoveRefs removes the files a photo had, after the database no longer lists them.
func (f *Files) RemoveRefs(refs []NameRef) error {
	var errs []error
	for _, r := range refs {
		errs = append(errs, f.Remove(r.Dir, r.Name))
	}
	return errors.Join(errs...)
}

// NameRef is a file to remove: the folder and the name in it.
type NameRef struct{ Dir, Name string }

// Strays counts the files of this app's own shape that are not in known and not
// being written. They are never deleted: files that an upload left behind are
// removed from a list the database keeps, so anything else belongs to another
// state of the journal, such as photos newer than a database that was put back
// from a copy, and may be the only copy there is.
func (f *Files) Strays(known map[string]struct{}) (int, error) {
	n := 0
	for _, d := range []string{MediaDir, ThumbsDir} {
		entries, err := os.ReadDir(filepath.Join(f.root, d))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return 0, err
		}
		for _, e := range entries {
			name := e.Name()
			if !e.Type().IsRegular() || !(ValidName(name) || tmpPattern.MatchString(name)) {
				continue
			}
			if _, ok := known[name]; !ok && !f.Busy(name[:32]) {
				n++
			}
		}
	}
	return n, nil
}

// DirBytes is the size of the files in the photo folders under root.
func DirBytes(root string) int64 {
	var total int64
	for _, d := range []string{MediaDir, ThumbsDir} {
		entries, _ := os.ReadDir(filepath.Join(root, d))
		for _, e := range entries {
			if info, err := e.Info(); err == nil && info.Mode().IsRegular() {
				total += info.Size()
			}
		}
	}
	return total
}

// CopyEncrypted copies a plain photo file into dstDir as an encrypted one under
// a new name, then reads the copy back and compares its hash with the plain
// file's. The plain file must be wantSize bytes and hash to wantSHA, or the
// photo is already damaged and nothing is written.
func CopyEncrypted(srcPath, dstDir string, kind Kind, id string, wantSize int64, wantSHA string, w KeyWrapper) (Ref, error) {
	src, err := os.Open(srcPath)
	if errors.Is(err, fs.ErrNotExist) {
		return Ref{}, ErrMissing
	}
	if err != nil {
		return Ref{}, err
	}
	defer src.Close()
	name, err := randomName()
	if err != nil {
		return Ref{}, err
	}
	ref, err := writeFile(dstDir, name, kind, id, src, w)
	if err != nil {
		return Ref{}, err
	}
	fail := func(err error) (Ref, error) {
		os.Remove(filepath.Join(dstDir, name))
		return Ref{}, err
	}
	if ref.Size != wantSize || ref.SHA256 != wantSHA {
		return fail(ErrDamaged)
	}
	// Read back what was written, the way a reader will, and compare.
	got, err := os.Open(filepath.Join(dstDir, name))
	if err != nil {
		return fail(err)
	}
	defer got.Close()
	key, err := w.Unwrap(ref.Key, id, kind)
	if err != nil {
		return fail(err)
	}
	defer wipe(key)
	h := sha256.New()
	var n int64
	if err := decryptStream(got, key, id, kind, func(p []byte) error { n += int64(len(p)); h.Write(p); return nil }); err != nil {
		return fail(err)
	}
	if n != wantSize || hex.EncodeToString(h.Sum(nil)) != wantSHA {
		return fail(ErrDamaged)
	}
	return ref, nil
}
