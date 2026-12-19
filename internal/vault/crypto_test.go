package vault

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func newTestFile(t *testing.T) (*vaultFile, []byte, []byte) {
	t.Helper()
	dataKey := bytes.Repeat([]byte{7}, KeyLen)
	rec, _ := newRecoveryKey()
	f, err := newVaultFile([]byte(testPass), rec, dataKey, *testKDF)
	if err != nil {
		t.Fatal(err)
	}
	return f, dataKey, rec
}

func TestVaultFileRoundTrip(t *testing.T) {
	f, dataKey, rec := newTestFile(t)
	b, err := f.marshal()
	if err != nil {
		t.Fatal(err)
	}
	g, err := parseVaultFile(b)
	if err != nil {
		t.Fatal(err)
	}
	k, err := g.unwrapWithPassphrase([]byte(testPass))
	if err != nil || !bytes.Equal(k.Bytes(), dataKey) {
		t.Fatalf("passphrase unwrap: %v", err)
	}
	k.Destroy()
	k, err = g.unwrapWithRecovery(rec)
	if err != nil || !bytes.Equal(k.Bytes(), dataKey) {
		t.Fatalf("recovery unwrap: %v", err)
	}
	k.Destroy()
	if _, err := g.unwrapWithPassphrase([]byte(testPass + "x")); !errors.Is(err, ErrBadCredentials) {
		t.Errorf("wrong passphrase: %v", err)
	}
	other, _ := newRecoveryKey()
	if _, err := g.unwrapWithRecovery(other); !errors.Is(err, ErrBadCredentials) {
		t.Errorf("wrong recovery key: %v", err)
	}
	if strings.Contains(string(b), testPass) || strings.Contains(string(b), string(dataKey)) {
		t.Error("vault.json contains a secret")
	}
}

// Changing any stored parameter, or swapping the two wraps, must fail to
// decrypt: the parameters are bound as additional data.
func TestVaultFileIsBoundToItsParameters(t *testing.T) {
	f, _, rec := newTestFile(t)
	mutate := map[string]func(*vaultFile){
		"memory":     func(g *vaultFile) { g.KDF.MemoryKiB *= 2 },
		"iterations": func(g *vaultFile) { g.KDF.Iterations++ },
		"lanes":      func(g *vaultFile) { g.KDF.Parallelism++ },
		"version":    func(g *vaultFile) { g.Version = 2 },
		"swap wraps": func(g *vaultFile) {
			g.Passphrase.Ciphertext, g.Recovery.Ciphertext = g.Recovery.Ciphertext, g.Passphrase.Ciphertext
		},
	}
	for name, mut := range mutate {
		g := *f
		mut(&g)
		if _, err := g.unwrapWithPassphrase([]byte(testPass)); err == nil && name != "swap wraps" {
			t.Errorf("%s: passphrase wrap still opens", name)
		}
		if name == "swap wraps" {
			if _, err := g.unwrapWithRecovery(rec); err == nil {
				t.Errorf("%s: recovery wrap still opens", name)
			}
		}
	}
	g := *f
	g.Recovery.Salt = bytes.Repeat([]byte{1}, saltLen)
	if _, err := g.unwrapWithRecovery(rec); err == nil {
		t.Error("changed recovery salt still opens")
	}
}

func TestVaultFileValidation(t *testing.T) {
	f, _, _ := newTestFile(t)
	good, _ := f.marshal()
	if _, err := parseVaultFile(good); err != nil {
		t.Fatal(err)
	}
	cases := map[string]func(*vaultFile){
		"memory bomb":      func(g *vaultFile) { g.KDF.MemoryKiB = 1 << 31 },
		"memory too small": func(g *vaultFile) { g.KDF.MemoryKiB = 1024 },
		"zero iterations":  func(g *vaultFile) { g.KDF.Iterations = 0 },
		"endless":          func(g *vaultFile) { g.KDF.Iterations = 1 << 30 },
		"many lanes":       func(g *vaultFile) { g.KDF.Parallelism = 255 },
		"short salt":       func(g *vaultFile) { g.KDF.Salt = g.KDF.Salt[:4] },
		"future version":   func(g *vaultFile) { g.Version = 9 },
		"other algorithm":  func(g *vaultFile) { g.KDF.Algorithm = "scrypt" },
		"short nonce":      func(g *vaultFile) { g.Passphrase.Nonce = nil },
		"short ciphertext": func(g *vaultFile) { g.Recovery.Ciphertext = g.Recovery.Ciphertext[:5] },
	}
	for name, mut := range cases {
		g := *f
		mut(&g)
		b, _ := json.Marshal(&g)
		if _, err := parseVaultFile(b); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	for _, bad := range []string{"", "{", "null", "[]", `{"version":1}`} {
		if _, err := parseVaultFile([]byte(bad)); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestThrottleDelay(t *testing.T) {
	want := []string{"0s", "0s", "0s", "1s", "2s", "4s", "8s", "16s", "30s", "30s", "30s"}
	for n := 1; n <= len(want); n++ {
		if got := throttleDelay(n).String(); got != want[n-1] {
			t.Errorf("after %d failures: %s, want %s", n, got, want[n-1])
		}
	}
	if throttleDelay(1000000) != throttleDelay(10) {
		t.Error("delay grows without bound")
	}
}
