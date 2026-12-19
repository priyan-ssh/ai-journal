package vault

import (
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"
)

// MinPassphraseChars is the shortest passphrase accepted when one is chosen.
// There are no composition rules: a few random words beat "Tr0ub4dor&3".
const MinPassphraseChars = 12

const maxPassphraseBytes = 1024

// normalizePassphrase applies NFKC, so the same passphrase typed on another
// keyboard or device (composed or decomposed accents, full-width forms) gives
// the same key. Nothing is trimmed: a space at the end is part of the
// passphrase. The input is wiped.
func normalizePassphrase(raw []byte) ([]byte, error) {
	defer wipe(raw)
	if len(raw) > maxPassphraseBytes || !utf8.Valid(raw) {
		return nil, ErrBadPassphraseText
	}
	return norm.NFKC.Append(make([]byte, 0, len(raw)), raw...), nil
}

// checkNewPassphrase enforces the minimum length on a normalized passphrase.
func checkNewPassphrase(norm []byte) error {
	if utf8.RuneCount(norm) < MinPassphraseChars {
		return ErrPassphraseTooShort
	}
	return nil
}
