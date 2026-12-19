package vault

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base32"
	"fmt"
)

// A recovery key is 256 random bits plus a 24-bit checksum, written as 56
// characters from the Crockford base32 alphabet (no I, L, O, U) in 14 groups
// of 4. 280 bits is exactly 56 base32 characters, so there is no padding.
const (
	recoveryRawLen    = 32
	recoveryChars     = 56
	recoveryGroupLen  = 4
	recoveryGroups    = recoveryChars / recoveryGroupLen
	recoveryAlphabet  = "0123456789ABCDEFGHJKMNPQRSTVWXYZ"
	recoveryChecksumN = 3
)

var recoveryEncoding = base32.NewEncoding(recoveryAlphabet).WithPadding(base32.NoPadding)

func recoveryChecksum(raw []byte) []byte {
	h := sha256.New()
	h.Write([]byte("ai-journal recovery key v1"))
	h.Write(raw)
	return h.Sum(nil)[:recoveryChecksumN]
}

// newRecoveryKey returns 32 fresh random bytes.
func newRecoveryKey() ([]byte, error) {
	raw := make([]byte, recoveryRawLen)
	if _, err := rand.Read(raw); err != nil {
		return nil, err
	}
	return raw, nil
}

// recoveryText returns the 56 characters without separators.
func recoveryText(raw []byte) []byte {
	buf := make([]byte, 0, recoveryRawLen+recoveryChecksumN)
	buf = append(buf, raw...)
	buf = append(buf, recoveryChecksum(raw)...)
	text := make([]byte, recoveryChars)
	recoveryEncoding.Encode(text, buf)
	wipe(buf)
	return text
}

// formatRecovery returns the text to show: groups of 4 joined by dashes.
func formatRecovery(raw []byte) []byte {
	text := recoveryText(raw)
	defer wipe(text)
	out := make([]byte, 0, recoveryChars+recoveryGroups-1)
	for i := 0; i < recoveryChars; i += recoveryGroupLen {
		if i > 0 {
			out = append(out, '-')
		}
		out = append(out, text[i:i+recoveryGroupLen]...)
	}
	return out
}

// recoveryGroup returns group i (0-based) of the key, for the confirm step.
func recoveryGroup(raw []byte, i int) []byte {
	text := recoveryText(raw)
	defer wipe(text)
	return append([]byte(nil), text[i*recoveryGroupLen:(i+1)*recoveryGroupLen]...)
}

// cleanRecoveryInput removes what people add or drop when copying a key by
// hand (spaces, dashes, case) and maps the look-alike letters Crockford
// treats as digits. It reports the 1-based position of the first character
// that cannot be part of a key, or 0.
func cleanRecoveryInput(in []byte) (out []byte, bad int) {
	out = make([]byte, 0, len(in))
	for _, c := range in {
		switch {
		case c == ' ' || c == '-' || c == '\t' || c == '\n' || c == '\r':
			continue
		case c >= 'a' && c <= 'z':
			c -= 'a' - 'A'
		}
		switch c {
		case 'O':
			c = '0'
		case 'I', 'L':
			c = '1'
		}
		valid := false
		for i := 0; i < len(recoveryAlphabet); i++ {
			if recoveryAlphabet[i] == c {
				valid = true
			}
		}
		if !valid && bad == 0 {
			bad = len(out) + 1
		}
		out = append(out, c)
	}
	return out, bad
}

// parseRecovery turns what the owner typed back into the 32 key bytes. A typo
// is reported as one, so it is not mistaken for a wrong key.
func parseRecovery(in []byte) ([]byte, error) {
	text, bad := cleanRecoveryInput(in)
	defer wipe(text)
	switch {
	case bad != 0:
		return nil, &RecoveryKeyError{fmt.Sprintf("Character %d of the recovery key is not one that recovery keys use. Recovery keys have digits and letters only, and never contain I, L, O or U.", bad)}
	case len(text) != recoveryChars:
		return nil, &RecoveryKeyError{fmt.Sprintf("That recovery key has %d characters; it should have %d (14 groups of 4). Check that nothing is missing.", len(text), recoveryChars)}
	}
	buf := make([]byte, recoveryRawLen+recoveryChecksumN)
	defer wipe(buf)
	if _, err := recoveryEncoding.Decode(buf, text); err != nil {
		return nil, &RecoveryKeyError{"That recovery key could not be read."}
	}
	raw, sum := buf[:recoveryRawLen], buf[recoveryRawLen:]
	if subtle.ConstantTimeCompare(sum, recoveryChecksum(raw)) != 1 {
		return nil, &RecoveryKeyError{"That recovery key has a typo somewhere: its built-in check failed. Compare it with your copy, group by group."}
	}
	return append([]byte(nil), raw...), nil
}
