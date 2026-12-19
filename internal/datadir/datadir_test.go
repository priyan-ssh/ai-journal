package datadir

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestOpenCreatesPrivateDirAndLockFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a", "data")
	d, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	if got := mode(t, path); got != 0o700 {
		t.Errorf("dir mode = %o, want 700", got)
	}
	if got := mode(t, filepath.Join(path, lockName)); got != 0o600 {
		t.Errorf("lock file mode = %o, want 600", got)
	}
}

func TestOpenTightensLooseDir(t *testing.T) {
	path := t.TempDir()
	if err := os.Chmod(path, 0o755); err != nil {
		t.Fatal(err)
	}
	d, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if got := mode(t, path); got != 0o700 {
		t.Errorf("dir mode = %o, want 700", got)
	}
}

func TestSecondOpenIsRefusedUntilClose(t *testing.T) {
	path := t.TempDir()
	first, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Open(path); !errors.Is(err, ErrLocked) {
		t.Fatalf("second Open error = %v, want ErrLocked", err)
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	again, err := Open(path)
	if err != nil {
		t.Fatalf("Open after Close: %v", err)
	}
	again.Close()
}

func TestOpenRejectsFile(t *testing.T) {
	f := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(f, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(f); err == nil {
		t.Fatal("expected an error for a regular file")
	}
}

func mode(t *testing.T, path string) os.FileMode {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return info.Mode().Perm()
}
