package media

import (
	"bufio"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"io"
	"sync/atomic"
)

// Kind says which of a photo's three files is meant. It is part of every
// authenticated string, so a file cannot be moved from one role to another.
type Kind string

const (
	KindOriginal Kind = "original"
	KindScreen   Kind = "screen"
	KindThumb    Kind = "thumb"
)

// On-disk format of an encrypted photo file (version 1):
//
//	"AIJM" 0x01 0x00 0x00 0x00                        8-byte header
//	chunk 0, chunk 1, ...                             each up to 64 KiB of data + 16-byte tag
//
// Each chunk is AES-256-GCM under the file's own random key. The 12-byte nonce
// is the chunk number (64 bits, in the middle) and one flag byte that is 1 only on the last chunk,
// so reordering, dropping the end, or extending the file all fail to
// authenticate. The additional data is the header, the photo id and the kind.
// The file key is stored in the database, wrapped by Wrapper.
//
// Chunks, not one big GCM message: a 40 MP photo is 20-30 MB, and whole-file
// GCM would need the entire ciphertext and plaintext in memory at once to
// encrypt or to check the tag. Chunks let the encrypt-existing migration run
// in constant memory, and the server still authenticates every chunk before it
// sends a byte, because it decrypts into memory first.
const (
	chunkSize = 64 << 10
	tagSize   = 16
	headerLen = 8
)

var fileMagic = []byte{'A', 'I', 'J', 'M', 1, 0, 0, 0}

// KeyWrapper turns per-file keys into something that can be stored, and back.
// A nil KeyWrapper means a plain journal: files are stored as they are.
type KeyWrapper interface {
	Wrap(fileKey []byte, id string, kind Kind) ([]byte, error)
	Unwrap(wrapped []byte, id string, kind Kind) ([]byte, error)
}

// DeriveWrapKey makes the key that wraps file keys from the vault's data key.
// The data key itself keys the database; this one is separate (HKDF with its own label).
func DeriveWrapKey(dataKey []byte) ([]byte, error) {
	return hkdf.Key(sha256.New, dataKey, nil, "ai-journal media key wrap v1", 32)
}

// Wrapper is the KeyWrapper for an unlocked journal. Close makes every later
// call fail, which is how a request that outlives a lock loses its keys.
type Wrapper struct {
	gcm    cipher.AEAD
	closed atomic.Bool
}

var errWrapperClosed = errors.New("media: the journal was locked")

func NewKeyWrapper(wrapKey []byte) (*Wrapper, error) {
	block, err := aes.NewCipher(wrapKey)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	return &Wrapper{gcm: gcm}, nil
}

func (w *Wrapper) Close() { w.closed.Store(true) }

func wrapAAD(id string, kind Kind) []byte {
	return []byte("ai-journal media v1|wrap|" + id + "|" + string(kind))
}

func (w *Wrapper) Wrap(fileKey []byte, id string, kind Kind) ([]byte, error) {
	if w.closed.Load() {
		return nil, errWrapperClosed
	}
	nonce := make([]byte, w.gcm.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	return w.gcm.Seal(nonce, nonce, fileKey, wrapAAD(id, kind)), nil
}

func (w *Wrapper) Unwrap(wrapped []byte, id string, kind Kind) ([]byte, error) {
	if w.closed.Load() {
		return nil, errWrapperClosed
	}
	n := w.gcm.NonceSize()
	if len(wrapped) != n+32+tagSize {
		return nil, ErrDamaged
	}
	k, err := w.gcm.Open(nil, wrapped[:n], wrapped[n:], wrapAAD(id, kind))
	if err != nil {
		return nil, ErrDamaged
	}
	return k, nil
}

type chunker struct {
	aead cipher.AEAD
	aad  []byte
}

func newChunker(fileKey []byte, id string, kind Kind) (*chunker, error) {
	block, err := aes.NewCipher(fileKey)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	aad := append(append([]byte{}, fileMagic...), id+"|"+string(kind)...)
	return &chunker{gcm, aad}, nil
}

func chunkNonce(n uint64, final bool) []byte {
	var nonce [12]byte
	binary.BigEndian.PutUint64(nonce[3:], n)
	if final {
		nonce[11] = 1
	}
	return nonce[:]
}

// encryptStream writes the header and the chunks of r to w.
func encryptStream(w io.Writer, r io.Reader, fileKey []byte, id string, kind Kind) error {
	c, err := newChunker(fileKey, id, kind)
	if err != nil {
		return err
	}
	if _, err := w.Write(fileMagic); err != nil {
		return err
	}
	cur, next := make([]byte, chunkSize), make([]byte, chunkSize)
	out := make([]byte, 0, chunkSize+tagSize)
	n, err := io.ReadFull(r, cur)
	for i := uint64(0); ; i++ {
		if err == io.EOF || err == io.ErrUnexpectedEOF { // a short or empty last chunk
			_, werr := w.Write(c.aead.Seal(out[:0], chunkNonce(i, true), cur[:n], c.aad))
			return werr
		}
		if err != nil {
			return err
		}
		n2, err2 := io.ReadFull(r, next)
		last := n2 == 0 && err2 == io.EOF // the data ended exactly at a chunk boundary
		if _, err := w.Write(c.aead.Seal(out[:0], chunkNonce(i, last), cur[:n], c.aad)); err != nil {
			return err
		}
		if last {
			return nil
		}
		cur, next, n, err = next, cur, n2, err2
	}
}

// decryptStream authenticates every chunk and passes the plaintext on, in
// order. A file without its last chunk, with chunks swapped, added or changed,
// or built for another id or kind, gives ErrDamaged.
func decryptStream(r io.Reader, fileKey []byte, id string, kind Kind, emit func([]byte) error) error {
	c, err := newChunker(fileKey, id, kind)
	if err != nil {
		return err
	}
	br := bufio.NewReaderSize(r, chunkSize+tagSize)
	head := make([]byte, headerLen)
	if _, err := io.ReadFull(br, head); err != nil || string(head) != string(fileMagic) {
		return ErrDamaged
	}
	buf := make([]byte, chunkSize+tagSize)
	plain := make([]byte, 0, chunkSize)
	for i := uint64(0); ; i++ {
		n, err := io.ReadFull(br, buf)
		if err != nil && err != io.ErrUnexpectedEOF {
			return ErrDamaged // no last chunk at all
		}
		_, perr := br.Peek(1)
		last := perr == io.EOF
		if !last && n != len(buf) {
			return ErrDamaged
		}
		pt, err := c.aead.Open(plain[:0], chunkNonce(i, last), buf[:n], c.aad)
		if err != nil {
			return ErrDamaged
		}
		if err := emit(pt); err != nil {
			return err
		}
		if last {
			return nil
		}
	}
}

func newFileKey() ([]byte, error) {
	k := make([]byte, 32)
	_, err := rand.Read(k)
	return k, err
}
