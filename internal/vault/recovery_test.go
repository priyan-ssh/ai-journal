package vault

import (
	"bytes"
	"errors"
	"strings"
	"testing"
)

func TestRecoveryKeyRoundTrip(t *testing.T) {
	raw, err := newRecoveryKey()
	if err != nil {
		t.Fatal(err)
	}
	shown := string(formatRecovery(raw))
	if len(shown) != 56+13 || strings.Count(shown, "-") != 13 {
		t.Fatalf("format: %q", shown)
	}
	for _, c := range strings.ReplaceAll(shown, "-", "") {
		if !strings.ContainsRune(recoveryAlphabet, c) {
			t.Fatalf("character %q is not in the alphabet", c)
		}
	}
	variants := []string{
		shown,
		strings.ToLower(shown),
		strings.ReplaceAll(shown, "-", ""),
		strings.ReplaceAll(shown, "-", " "),
		"  " + strings.ToLower(strings.ReplaceAll(shown, "-", "")) + "\n",
		strings.ReplaceAll(strings.ReplaceAll(strings.ReplaceAll(shown, "0", "O"), "1", "l"), "-", " - "),
	}
	for _, v := range variants {
		got, err := parseRecovery([]byte(v))
		if err != nil || !bytes.Equal(got, raw) {
			t.Errorf("%q: %v", v, err)
		}
	}
}

func TestRecoveryKeyTypos(t *testing.T) {
	raw, _ := newRecoveryKey()
	shown := formatRecovery(raw)
	flip := func(i int) []byte {
		b := bytes.Clone(shown)
		if b[i] == 'A' {
			b[i] = 'B'
		} else {
			b[i] = 'A'
		}
		return b
	}
	for _, tc := range []struct {
		name string
		in   []byte
		want string
	}{
		{"one character changed", flip(5), "typo"},
		{"last character changed", flip(len(shown) - 1), "typo"},
		{"too short", shown[:40], "characters"},
		{"too long", append(bytes.Clone(shown), 'A'), "characters"},
		{"empty", nil, "characters"},
		{"letter U", append([]byte("U"), shown[1:]...), "Character 1"},
		{"symbol", append(bytes.Clone(shown[:10]), '!'), "Character"},
	} {
		_, err := parseRecovery(tc.in)
		var rk *RecoveryKeyError
		if !errors.As(err, &rk) || !strings.Contains(rk.Message, tc.want) {
			t.Errorf("%s: error %v", tc.name, err)
		}
		if err != nil && strings.Contains(err.Error(), string(shown[:8])) {
			t.Errorf("%s: error echoes the key", tc.name)
		}
	}
}

func TestPassphraseNormalization(t *testing.T) {
	// "é" composed and decomposed, and a full-width form, are one passphrase.
	forms := []string{"caf\u00e9 au lait 123", "cafe\u0301 au lait 123", "ｃａｆé au lait 123"}
	var first []byte
	for _, f := range forms {
		n, err := normalizePassphrase([]byte(f))
		if err != nil {
			t.Fatal(err)
		}
		if first == nil {
			first = n
		} else if !bytes.Equal(first, n) {
			t.Errorf("%q normalizes differently", f)
		}
	}
	// Nothing is trimmed.
	n, _ := normalizePassphrase([]byte("  spaced out  "))
	if string(n) != "  spaced out  " {
		t.Errorf("trimmed: %q", n)
	}
	if _, err := normalizePassphrase([]byte{0xff, 0xfe}); !errors.Is(err, ErrBadPassphraseText) {
		t.Errorf("invalid UTF-8: %v", err)
	}
	if err := checkNewPassphrase([]byte("short one")); !errors.Is(err, ErrPassphraseTooShort) {
		t.Errorf("short: %v", err)
	}
	// Length counts characters, not bytes.
	if err := checkNewPassphrase([]byte("日本語日本語日本語日本語")); err != nil {
		t.Errorf("12 characters of 3 bytes each: %v", err)
	}
	if err := checkNewPassphrase([]byte("aaaaaaaaaaaa")); err != nil {
		t.Errorf("no composition rules: %v", err)
	}
}
