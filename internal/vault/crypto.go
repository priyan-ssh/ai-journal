package vault

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"runtime"
	"runtime/debug"

	"github.com/awnumar/memguard"
	"golang.org/x/crypto/argon2"
)

// KeyLen is the length of the data key and of every wrapping key.
const KeyLen = 32

const fileVersion = 1

// KDFParams are the Argon2id settings. They are stored in vault.json, so they
// can be raised later without breaking old files.
type KDFParams struct {
	MemoryKiB   uint32 `json:"memory_kib"`
	Iterations  uint32 `json:"iterations"`
	Parallelism uint8  `json:"parallelism"`
}

// Argon2id settings for new vaults: 256 MiB, 3 passes, 4 lanes. That is RFC
// 9106's "second recommended option" with four times the memory; the time was
// measured on the target setup and is recorded in the README.
var defaultKDF = KDFParams{MemoryKiB: 256 * 1024, Iterations: 3, Parallelism: 4}

// Limits for parameters read from vault.json. A damaged or hostile file must
// not be able to ask for gigabytes of memory or hours of work, and must not
// weaken the KDF below what new vaults get.
const (
	minMemoryKiB   = 64 * 1024
	maxMemoryKiB   = 1024 * 1024
	maxIterations  = 16
	maxParallelism = 16
	saltLen        = 16
)

func (p KDFParams) valid() bool {
	return p.MemoryKiB >= minMemoryKiB && p.MemoryKiB <= maxMemoryKiB &&
		p.Iterations >= 1 && p.Iterations <= maxIterations &&
		p.Parallelism >= 1 && p.Parallelism <= maxParallelism
}

// vaultFile is the content of vault.json. Both wraps hold the same data key.
type vaultFile struct {
	Version    int      `json:"version"`
	KDF        kdfFile  `json:"kdf"`
	Passphrase wrapFile `json:"passphrase_wrap"`
	Recovery   wrapFile `json:"recovery_wrap"`
}

type kdfFile struct {
	Algorithm string `json:"algorithm"`
	KDFParams
	Salt []byte `json:"salt"`
}

// wrapFile is one AES-256-GCM encryption of the data key. Salt is used only by
// the recovery wrap, for HKDF.
type wrapFile struct {
	Salt       []byte `json:"salt,omitempty"`
	Nonce      []byte `json:"nonce"`
	Ciphertext []byte `json:"ciphertext"`
}

func (f *vaultFile) validate() error {
	switch {
	case f.Version != fileVersion:
		return fmt.Errorf("unsupported version %d", f.Version)
	case f.KDF.Algorithm != "argon2id":
		return errors.New("unknown key derivation")
	case !f.KDF.KDFParams.valid():
		return errors.New("key derivation settings are out of range")
	case len(f.KDF.Salt) != saltLen:
		return errors.New("bad salt")
	case !f.Passphrase.wellFormed(false), !f.Recovery.wellFormed(true):
		return errors.New("bad wrapped key")
	}
	return nil
}

func (w wrapFile) wellFormed(salted bool) bool {
	if len(w.Nonce) != 12 || len(w.Ciphertext) != KeyLen+16 {
		return false
	}
	return salted == (len(w.Salt) == saltLen)
}

func parseVaultFile(b []byte) (*vaultFile, error) {
	var f vaultFile
	if err := json.Unmarshal(b, &f); err != nil {
		return nil, errors.New("not valid JSON")
	}
	if err := f.validate(); err != nil {
		return nil, err
	}
	return &f, nil
}

// The additional data binds each wrap to its purpose, the file version and,
// for the passphrase, the exact KDF settings: editing any of them makes
// decryption fail instead of quietly using weaker settings.
func (f *vaultFile) passphraseAAD() []byte {
	return fmt.Appendf(nil, "ai-journal vault|v%d|passphrase|argon2id|m=%d|t=%d|p=%d|salt=%x",
		f.Version, f.KDF.MemoryKiB, f.KDF.Iterations, f.KDF.Parallelism, f.KDF.Salt)
}

func (f *vaultFile) recoveryAAD() []byte {
	return fmt.Appendf(nil, "ai-journal vault|v%d|recovery|hkdf-sha256|salt=%x", f.Version, f.Recovery.Salt)
}

// derivePassphraseKey runs Argon2id. The result is moved into a locked buffer.
//
// Go cannot promise to wipe everything this touches: Argon2 works in a large
// heap allocation that the garbage collector frees without clearing, and the
// AES key schedule made later is a copy too. The returned key is the only
// long-lived copy we control. debug.FreeOSMemory hands the big allocation
// back to the OS soon after, which narrows the window but does not erase it.
func derivePassphraseKey(pass []byte, salt []byte, p KDFParams) *memguard.LockedBuffer {
	k := argon2.IDKey(pass, salt, p.Iterations, p.MemoryKiB, p.Parallelism, KeyLen)
	buf := memguard.NewBufferFromBytes(k) // wipes k
	runtime.GC()
	debug.FreeOSMemory()
	return buf
}

// deriveRecoveryKey needs no slow KDF: a recovery key is 256 random bits.
func deriveRecoveryKey(raw, salt []byte) (*memguard.LockedBuffer, error) {
	k, err := hkdf.Key(sha256.New, raw, salt, "ai-journal vault recovery wrap v1", KeyLen)
	if err != nil {
		return nil, err
	}
	return memguard.NewBufferFromBytes(k), nil
}

func seal(wrapKey, dataKey, aad []byte) (nonce, ct []byte, err error) {
	gcm, err := newGCM(wrapKey)
	if err != nil {
		return nil, nil, err
	}
	nonce = make([]byte, gcm.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, nil, err
	}
	return nonce, gcm.Seal(nil, nonce, dataKey, aad), nil
}

func openWrap(wrapKey []byte, w wrapFile, aad []byte) (*memguard.LockedBuffer, error) {
	gcm, err := newGCM(wrapKey)
	if err != nil {
		return nil, err
	}
	pt, err := gcm.Open(nil, w.Nonce, w.Ciphertext, aad)
	if err != nil {
		return nil, ErrBadCredentials
	}
	return memguard.NewBufferFromBytes(pt), nil
}

func newGCM(key []byte) (cipher.AEAD, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

// newVaultFile wraps dataKey under the passphrase and the recovery key.
func newVaultFile(pass, recovery, dataKey []byte, p KDFParams) (*vaultFile, error) {
	f := &vaultFile{Version: fileVersion}
	f.KDF = kdfFile{Algorithm: "argon2id", KDFParams: p, Salt: make([]byte, saltLen)}
	f.Recovery.Salt = make([]byte, saltLen)
	if _, err := rand.Read(f.KDF.Salt); err != nil {
		return nil, err
	}
	if _, err := rand.Read(f.Recovery.Salt); err != nil {
		return nil, err
	}
	rk, err := deriveRecoveryKey(recovery, f.Recovery.Salt)
	if err != nil {
		return nil, err
	}
	defer rk.Destroy()
	if f.Recovery.Nonce, f.Recovery.Ciphertext, err = seal(rk.Bytes(), dataKey, f.recoveryAAD()); err != nil {
		return nil, err
	}
	if err := f.setPassphrase(pass, dataKey); err != nil {
		return nil, err
	}
	return f, nil
}

// setPassphrase replaces the passphrase wrap with a fresh salt and nonce.
func (f *vaultFile) setPassphrase(pass, dataKey []byte) error {
	f.KDF.Salt = make([]byte, saltLen)
	if _, err := rand.Read(f.KDF.Salt); err != nil {
		return err
	}
	pk := derivePassphraseKey(pass, f.KDF.Salt, f.KDF.KDFParams)
	defer pk.Destroy()
	var err error
	f.Passphrase.Nonce, f.Passphrase.Ciphertext, err = seal(pk.Bytes(), dataKey, f.passphraseAAD())
	return err
}

// unwrapWithPassphrase returns the data key, or ErrBadCredentials. The caller
// owns the buffer.
func (f *vaultFile) unwrapWithPassphrase(pass []byte) (*memguard.LockedBuffer, error) {
	pk := derivePassphraseKey(pass, f.KDF.Salt, f.KDF.KDFParams)
	defer pk.Destroy()
	return openWrap(pk.Bytes(), f.Passphrase, f.passphraseAAD())
}

func (f *vaultFile) unwrapWithRecovery(raw []byte) (*memguard.LockedBuffer, error) {
	rk, err := deriveRecoveryKey(raw, f.Recovery.Salt)
	if err != nil {
		return nil, err
	}
	defer rk.Destroy()
	return openWrap(rk.Bytes(), f.Recovery, f.recoveryAAD())
}

func (f *vaultFile) marshal() ([]byte, error) {
	return json.MarshalIndent(f, "", "  ")
}

func wipe(b []byte) { memguard.WipeBytes(b) }
