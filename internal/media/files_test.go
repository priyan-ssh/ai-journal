package media

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func testWrapper(t testing.TB) *Wrapper {
	t.Helper()
	dk := make([]byte, 32)
	rand.Read(dk)
	wk, err := DeriveWrapKey(dk)
	if err != nil {
		t.Fatal(err)
	}
	w, err := NewKeyWrapper(wk)
	if err != nil {
		t.Fatal(err)
	}
	return w
}

func randBytes(n int) []byte {
	b := make([]byte, n)
	rand.Read(b)
	return b
}

const id1 = "01930000-0000-7000-8000-000000000001"
const id2 = "01930000-0000-7000-8000-000000000002"

func TestStreamRoundTripAtEveryBoundary(t *testing.T) {
	key := randBytes(32)
	for _, n := range []int{0, 1, 15, 16, chunkSize - 1, chunkSize, chunkSize + 1, 2 * chunkSize, 2*chunkSize + 7, 5*chunkSize + 1} {
		plain := randBytes(n)
		var enc bytes.Buffer
		if err := encryptStream(&enc, bytes.NewReader(plain), key, id1, KindOriginal); err != nil {
			t.Fatal(err)
		}
		chunks := (n + chunkSize - 1) / chunkSize
		if n == 0 {
			chunks = 1
		}
		if want := headerLen + n + chunks*tagSize; enc.Len() != want {
			t.Errorf("n=%d: %d bytes, want %d", n, enc.Len(), want)
		}
		var got []byte
		if err := decryptStream(bytes.NewReader(enc.Bytes()), key, id1, KindOriginal, func(p []byte) error { got = append(got, p...); return nil }); err != nil {
			t.Fatalf("n=%d: %v", n, err)
		}
		if !bytes.Equal(got, plain) {
			t.Fatalf("n=%d: content differs", n)
		}
	}
}

func decryptAll(enc, key []byte, id string, kind Kind) ([]byte, error) {
	var got []byte
	err := decryptStream(bytes.NewReader(enc), key, id, kind, func(p []byte) error { got = append(got, p...); return nil })
	return got, err
}

func TestStreamRefusesEveryChange(t *testing.T) {
	key := randBytes(32)
	plain := randBytes(3*chunkSize + 100)
	var buf bytes.Buffer
	encryptStream(&buf, bytes.NewReader(plain), key, id1, KindOriginal)
	enc := buf.Bytes()
	full := chunkSize + tagSize

	try := func(name string, b []byte, k []byte, id string, kind Kind) {
		t.Helper()
		got, err := decryptAll(b, k, id, kind)
		if !errors.Is(err, ErrDamaged) {
			t.Errorf("%s: err = %v (got %d bytes)", name, err, len(got))
		}
	}
	// Dropping the end, at a chunk boundary and inside a chunk.
	for _, cut := range []int{0, 7, headerLen, headerLen + full, headerLen + 2*full, headerLen + 3*full, len(enc) - 1, len(enc) - tagSize, headerLen + 10} {
		try("cut at "+string(rune('0'+cut%10)), enc[:cut], key, id1, KindOriginal)
	}
	// One flipped bit anywhere that matters.
	for _, at := range []int{0, 4, headerLen, headerLen + 100, headerLen + full - 1, headerLen + full, len(enc) - 1} {
		b := bytes.Clone(enc)
		b[at] ^= 1
		try("flip", b, key, id1, KindOriginal)
	}
	// Extra bytes, a repeated chunk, chunks swapped.
	try("appended", append(bytes.Clone(enc), 0), key, id1, KindOriginal)
	try("appended chunk", append(bytes.Clone(enc), enc[headerLen:headerLen+full]...), key, id1, KindOriginal)
	sw := bytes.Clone(enc)
	copy(sw[headerLen:], enc[headerLen+full:headerLen+2*full])
	copy(sw[headerLen+full:], enc[headerLen:headerLen+full])
	try("swapped chunks", sw, key, id1, KindOriginal)
	dup := append(bytes.Clone(enc[:headerLen+full]), enc[headerLen:headerLen+full]...)
	try("duplicated first chunk", append(dup, enc[headerLen+2*full:]...), key, id1, KindOriginal)
	// Another photo's identity, another role, another key.
	try("other id", enc, key, id2, KindOriginal)
	try("other kind", enc, key, id1, KindScreen)
	try("other key", enc, randBytes(32), id1, KindOriginal)
}

func newFiles(t *testing.T) (*Files, string) {
	dir := t.TempDir()
	return NewFiles(dir), dir
}

func TestPlainFileLifecycle(t *testing.T) {
	f, dir := newFiles(t)
	data := randBytes(100_000)
	ref, err := f.Put(KindOriginal, id1, newName(t, f), data, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !ValidName(ref.Name) || ref.Key != nil || ref.Size != int64(len(data)) {
		t.Errorf("ref %+v", ref)
	}
	sum := sha256.Sum256(data)
	if ref.SHA256 != hex.EncodeToString(sum[:]) {
		t.Error("hash")
	}
	if err := f.SyncDirs(); err != nil {
		t.Fatal(err)
	}
	checkModes(t, dir)
	got, err := f.Read(KindOriginal, id1, ref, nil)
	if err != nil || !bytes.Equal(got, data) {
		t.Fatalf("read: %v", err)
	}
	// Tamper, truncate, extend, remove: each is a clean error.
	path := filepath.Join(dir, MediaDir, ref.Name)
	orig, _ := os.ReadFile(path)
	for name, mod := range map[string][]byte{
		"flipped":   append([]byte{orig[0] ^ 1}, orig[1:]...),
		"truncated": orig[:len(orig)-1],
		"extended":  append(bytes.Clone(orig), 0),
	} {
		os.WriteFile(path, mod, 0o600)
		if _, err := f.Read(KindOriginal, id1, ref, nil); !errors.Is(err, ErrDamaged) {
			t.Errorf("%s: %v", name, err)
		}
	}
	os.Remove(path)
	if _, err := f.Read(KindOriginal, id1, ref, nil); !errors.Is(err, ErrMissing) {
		t.Errorf("missing: %v", err)
	}
	// A name from a damaged database must not reach outside the folder.
	if _, err := f.Read(KindOriginal, id1, Ref{Name: "../journal.db"}, nil); !errors.Is(err, ErrDamaged) {
		t.Errorf("traversal: %v", err)
	}
	if err := f.Remove(MediaDir, "../journal.db"); err == nil {
		t.Error("removed a path outside")
	}
}

func checkModes(t *testing.T, root string) {
	t.Helper()
	for _, d := range []string{MediaDir, ThumbsDir} {
		fi, err := os.Stat(filepath.Join(root, d))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil || fi.Mode().Perm() != 0o700 {
			t.Errorf("%s: %v %v", d, err, fi.Mode())
		}
		entries, _ := os.ReadDir(filepath.Join(root, d))
		for _, e := range entries {
			info, _ := e.Info()
			if info.Mode().Perm() != 0o600 || !ValidName(e.Name()) || strings.Contains(e.Name(), ".") {
				t.Errorf("%s/%s: mode %v", d, e.Name(), info.Mode())
			}
		}
	}
}

func TestEncryptedFileLifecycle(t *testing.T) {
	f, dir := newFiles(t)
	w := testWrapper(t)
	marker := bytes.Repeat([]byte("JFIF-plain-marker-"), 5000)
	ref, err := f.Put(KindScreen, id1, newName(t, f), marker, w)
	if err != nil {
		t.Fatal(err)
	}
	if ref.Key == nil || ref.Size != int64(len(marker)) {
		t.Fatalf("ref %+v", ref)
	}
	f.SyncDirs()
	checkModes(t, dir)
	disk, _ := os.ReadFile(filepath.Join(dir, ThumbsDir, ref.Name))
	if bytes.Contains(disk, []byte("plain-marker")) {
		t.Fatal("plaintext on disk")
	}
	got, err := f.Read(KindScreen, id1, ref, w)
	if err != nil || !bytes.Equal(got, marker) {
		t.Fatalf("read: %v", err)
	}
	// The row says encrypted, or it does not: a mismatch is never served.
	if _, err := f.Read(KindScreen, id1, ref, nil); !errors.Is(err, ErrDamaged) {
		t.Errorf("encrypted file read as plain: %v", err)
	}
	if _, err := f.Read(KindScreen, id1, Ref{Name: ref.Name, Size: ref.Size, SHA256: ref.SHA256}, w); !errors.Is(err, ErrDamaged) {
		t.Errorf("plain ref in an encrypted journal: %v", err)
	}
	// Moved to another photo or another role: the wrapped key does not open.
	if _, err := f.Read(KindScreen, id2, ref, w); !errors.Is(err, ErrDamaged) {
		t.Errorf("other id: %v", err)
	}
	if _, err := f.Read(KindThumb, id1, ref, w); !errors.Is(err, ErrDamaged) {
		t.Errorf("other kind: %v", err)
	}
	// Two files swapped between rows, keys swapped with them: still refused, because the id is authenticated.
	ref2, _ := f.Put(KindScreen, id2, newName(t, f), []byte("another photo"), w)
	swapped := Ref{Name: ref2.Name, Size: ref2.Size, SHA256: ref2.SHA256, Key: ref2.Key}
	if _, err := f.Read(KindScreen, id1, swapped, w); !errors.Is(err, ErrDamaged) {
		t.Errorf("swap: %v", err)
	}
	// A wrong size in the row, a closed wrapper, a different journal's key.
	bad := ref
	bad.Size++
	if _, err := f.Read(KindScreen, id1, bad, w); !errors.Is(err, ErrDamaged) {
		t.Errorf("size: %v", err)
	}
	if _, err := f.Read(KindScreen, id1, ref, testWrapper(t)); !errors.Is(err, ErrDamaged) {
		t.Errorf("other journal: %v", err)
	}
	w.Close()
	if _, err := f.Read(KindScreen, id1, ref, w); err == nil {
		t.Error("a closed wrapper still opens files")
	}
	// Tampered on disk.
	disk[len(disk)/2] ^= 1
	os.WriteFile(filepath.Join(dir, ThumbsDir, ref.Name), disk, 0o600)
	if _, err := f.Read(KindScreen, id1, ref, testWrapper(t)); err == nil {
		t.Error("tampered file read")
	}
}

func TestPutLeavesNothingBehindOnFailure(t *testing.T) {
	f, dir := newFiles(t)
	os.MkdirAll(filepath.Join(dir, MediaDir), 0o700)
	os.Chmod(filepath.Join(dir, MediaDir), 0o500)
	defer os.Chmod(filepath.Join(dir, MediaDir), 0o700)
	if os.Getuid() == 0 {
		t.Skip("root ignores directory modes")
	}
	if _, err := f.Put(KindOriginal, id1, newName(t, f), []byte("x"), nil); err == nil {
		t.Fatal("wrote into a read-only folder")
	}
	f.mu.Lock()
	n := len(f.active)
	f.mu.Unlock()
	if n != 0 {
		t.Errorf("%d names still protected after a failure", n)
	}
}

func TestStraysAreCountedNotDeleted(t *testing.T) {
	f, dir := newFiles(t)
	mk := func(d, name string) {
		os.MkdirAll(filepath.Join(dir, d), 0o700)
		if err := os.WriteFile(filepath.Join(dir, d, name), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	keep, busy := strings.Repeat("a", 32), newName(t, f)
	mk(MediaDir, keep)
	mk(MediaDir, strings.Repeat("b", 32))         // stray
	mk(ThumbsDir, strings.Repeat("c", 32)+".tmp") // stray
	mk(ThumbsDir, busy+".tmp")
	for _, n := range []string{"notes.txt", strings.Repeat("A", 32), strings.Repeat("e", 31), strings.Repeat("e", 32) + ".jpg"} {
		mk(MediaDir, n) // not this app's
	}
	if n, err := f.Strays(map[string]struct{}{keep: {}}); err != nil || n != 2 {
		t.Errorf("strays = %d, %v", n, err)
	}
	media, _ := os.ReadDir(filepath.Join(dir, MediaDir))
	thumbs, _ := os.ReadDir(filepath.Join(dir, ThumbsDir))
	if len(media) != 6 || len(thumbs) != 2 {
		t.Errorf("files were removed: %d and %d left", len(media), len(thumbs))
	}
	if err := f.Remove(MediaDir, "../journal.db"); err == nil {
		t.Error("a path was accepted as a name")
	}
}

func TestCopyEncrypted(t *testing.T) {
	root := t.TempDir()
	src := filepath.Join(root, "plain")
	data := randBytes(300_000)
	os.WriteFile(src, data, 0o600)
	sum := sha256.Sum256(data)
	want := hex.EncodeToString(sum[:])
	w := testWrapper(t)
	dst := filepath.Join(root, "new")
	ref, err := CopyEncrypted(src, dst, KindOriginal, id1, int64(len(data)), want, w)
	if err != nil {
		t.Fatal(err)
	}
	got, err := readFile(dst, KindOriginal, id1, ref, w)
	if err != nil || !bytes.Equal(got, data) {
		t.Fatalf("read back: %v", err)
	}
	// The source is wrong in size, in content, or gone: nothing is left in the new folder.
	for name, args := range map[string][3]any{
		"size": {src, int64(len(data)) + 1, want},
		"hash": {src, int64(len(data)), strings.Repeat("0", 64)},
		"gone": {filepath.Join(root, "nope"), int64(1), want},
	} {
		before, _ := os.ReadDir(dst)
		_, err := CopyEncrypted(args[0].(string), dst, KindOriginal, id1, args[1].(int64), args[2].(string), w)
		if err == nil {
			t.Errorf("%s: accepted", name)
		}
		after, _ := os.ReadDir(dst)
		if len(after) != len(before) {
			t.Errorf("%s: left a file behind", name)
		}
	}
}

func newName(t testing.TB, f *Files) string {
	t.Helper()
	name, err := f.Reserve()
	if err != nil {
		t.Fatal(err)
	}
	return name
}
