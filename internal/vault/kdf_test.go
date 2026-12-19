package vault

import (
	"testing"
	"time"
)

// TestKDFTiming records how long the default settings take here. It asserts
// only a wide bound: the point is the logged number, copied into the README.
func TestKDFTiming(t *testing.T) {
	salt := make([]byte, saltLen)
	for _, p := range []KDFParams{{64 * 1024, 3, 4}, {128 * 1024, 3, 4}, defaultKDF} {
		start := time.Now()
		derivePassphraseKey([]byte("a passphrase for timing"), salt, p).Destroy()
		t.Logf("argon2id m=%d MiB t=%d p=%d: %v", p.MemoryKiB/1024, p.Iterations, p.Parallelism, time.Since(start).Round(time.Millisecond))
	}
	start := time.Now()
	derivePassphraseKey([]byte("a passphrase for timing"), salt, defaultKDF).Destroy()
	if d := time.Since(start); d > 10*time.Second {
		t.Errorf("default KDF took %v", d)
	}
}
