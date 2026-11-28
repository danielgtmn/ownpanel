package repo

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base32"
	"errors"
	"strings"
)

// RecoveryKey opens a backup target. It is random (not a password), shown to
// the admin once when the target is set up and needed to restore anywhere
// else. It never appears in logs or errors: String and GoString print a
// placeholder, only Reveal gives the printable form.
type RecoveryKey struct {
	k [32]byte
}

// ErrRecoveryKeyFormat means a recovery key was mistyped: wrong length,
// characters that are not part of the encoding, or a wrong check sum.
var ErrRecoveryKeyFormat = errors.New("backup: not a valid recovery key (check for typos)")

// recoveryEncoding is base32 (RFC 4648) without padding. The printed form is
// the 32 key bytes plus 2 check bytes (the start of their SHA-256), 55
// characters in groups of five separated by '-'.
var recoveryEncoding = base32.StdEncoding.WithPadding(base32.NoPadding)

const recoveryGroup = 5

// NewRecoveryKey returns a new random recovery key.
func NewRecoveryKey() RecoveryKey {
	var k RecoveryKey
	rand.Read(k.k[:])
	return k
}

// ParseRecoveryKey reads the printed form of a key. Case, spaces and dashes
// do not matter.
func ParseRecoveryKey(s string) (RecoveryKey, error) {
	var b strings.Builder
	for _, c := range strings.ToUpper(s) {
		switch c {
		case ' ', '-', '\t', '\n', '\r':
			continue
		}
		b.WriteRune(c)
	}
	raw, err := recoveryEncoding.DecodeString(b.String())
	if err != nil || len(raw) != 34 {
		return RecoveryKey{}, ErrRecoveryKeyFormat
	}
	var k RecoveryKey
	copy(k.k[:], raw[:32])
	sum := sha256.Sum256(k.k[:])
	if subtle.ConstantTimeCompare(sum[:2], raw[32:]) != 1 {
		return RecoveryKey{}, ErrRecoveryKeyFormat
	}
	return k, nil
}

// Reveal returns the printable form of the key, for showing it to the admin
// once. Never log it.
func (k RecoveryKey) Reveal() string {
	sum := sha256.Sum256(k.k[:])
	enc := recoveryEncoding.EncodeToString(append(k.k[:], sum[:2]...))
	var b strings.Builder
	for i := 0; i < len(enc); i += recoveryGroup {
		if i > 0 {
			b.WriteByte('-')
		}
		b.WriteString(enc[i:min(i+recoveryGroup, len(enc))])
	}
	return b.String()
}

// String keeps the key out of logs and error messages.
func (RecoveryKey) String() string { return "[recovery key]" }

// GoString keeps the key out of %#v.
func (RecoveryKey) GoString() string { return "repo.RecoveryKey{[redacted]}" }

func (k RecoveryKey) isZero() bool { return k.k == [32]byte{} }
