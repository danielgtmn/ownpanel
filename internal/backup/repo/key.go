package repo

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base32"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
)

// RecoveryKey opens a backup target. It is random (not a password), shown to
// the admin once when the target is set up and needed to restore anywhere
// else. It never appears in logs or errors: every fmt verb and slog print
// a placeholder, only Reveal gives the printable form. Compare keys by
// their Reveal, not with ==.
type RecoveryKey struct {
	// k returns the bytes. Where fmt cannot call the methods below (the
	// key as an unexported field of another struct) it prints what the
	// field holds: an array, a slice or a struct, also behind a pointer
	// (%s of a pointer prints what it points to), would show the key; a
	// func is always printed as an address.
	k func() *[32]byte
}

func keyOfBytes(b *[32]byte) RecoveryKey { return RecoveryKey{k: func() *[32]byte { return b }} }

// bytes returns the key; an empty RecoveryKey gives 32 zero bytes (which no
// target accepts: Init refuses them and Open checks isZero first).
func (k RecoveryKey) bytes() []byte {
	if k.k == nil {
		return make([]byte, 32)
	}
	return k.k()[:]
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
	b := new([32]byte)
	rand.Read(b[:])
	return keyOfBytes(b)
}

// ParseRecoveryKey reads the printed form of a key. Case, spaces and dashes
// do not matter; the digits 0, 1 and 8 (which the key never contains) are
// read as the letters O, I and B they are easily mistaken for.
func ParseRecoveryKey(s string) (RecoveryKey, error) {
	var b strings.Builder
	for _, c := range strings.ToUpper(s) {
		switch c {
		case ' ', '-', '\t', '\n', '\r':
			continue
		case '0':
			c = 'O'
		case '1':
			c = 'I'
		case '8':
			c = 'B'
		}
		b.WriteRune(c)
	}
	raw, err := recoveryEncoding.DecodeString(b.String())
	if err != nil || len(raw) != 34 {
		return RecoveryKey{}, ErrRecoveryKeyFormat
	}
	kb := new([32]byte)
	copy(kb[:], raw[:32])
	sum := sha256.Sum256(kb[:])
	if subtle.ConstantTimeCompare(sum[:2], raw[32:]) != 1 {
		return RecoveryKey{}, ErrRecoveryKeyFormat
	}
	return keyOfBytes(kb), nil
}

// Reveal returns the printable form of the key, for showing it to the admin
// once. Never log it.
func (k RecoveryKey) Reveal() string {
	if k.isZero() {
		return ""
	}
	sum := sha256.Sum256(k.bytes())
	enc := recoveryEncoding.EncodeToString(append(k.bytes(), sum[:2]...))
	var b strings.Builder
	for i := 0; i < len(enc); i += recoveryGroup {
		if i > 0 {
			b.WriteByte('-')
		}
		b.WriteString(enc[i:min(i+recoveryGroup, len(enc))])
	}
	return b.String()
}

const redactedKey = "[recovery key]"

// String keeps the key out of logs and error messages.
func (RecoveryKey) String() string { return redactedKey }

// GoString keeps the key out of %#v.
func (RecoveryKey) GoString() string { return "repo.RecoveryKey{[redacted]}" }

// Format keeps the key out of every fmt verb (%d or %x would otherwise
// print its bytes).
func (k RecoveryKey) Format(f fmt.State, verb rune) {
	if verb == 'v' && f.Flag('#') {
		io.WriteString(f, k.GoString())
		return
	}
	io.WriteString(f, redactedKey)
}

// LogValue keeps the key out of slog.
func (RecoveryKey) LogValue() slog.Value { return slog.StringValue(redactedKey) }

func (k RecoveryKey) isZero() bool { return k.k == nil || *k.k() == [32]byte{} }
