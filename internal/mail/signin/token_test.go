package signin

import (
	"errors"
	"testing"
	"time"

	"github.com/danielgtmn/ownpanel/internal/mail/config"
)

// An app password alone signs in as a bearer token; the main password and
// anything else never does, and failures count like every other sign-in.
func TestCheckToken(t *testing.T) {
	t.Parallel()
	w := newAppWorld(t)
	clk := &clock{t: time.Unix(1_800_000_000, 0)}
	c := New(Options{Slots: slots, Now: clk.now})
	dir := w.dir(nil)

	g, err := c.CheckToken(dir, ip("192.0.2.10"), w.token)
	if err != nil || g.Address != "alice@example.org" || g.AppPassword != w.id || !Valid(dir, g) {
		t.Fatalf("token: %+v %v", g, err)
	}
	for _, bad := range []string{"pw", "", w.token + "x", "op_" + w.id} {
		if _, err := c.CheckToken(dir, ip("192.0.2.11"), bad); !errors.Is(err, ErrFailed) {
			t.Fatalf("%q: %v", bad, err)
		}
	}
	if c.hashes.Load() != 0 {
		t.Fatalf("%d hashes for bearer tokens", c.hashes.Load())
	}
	// A revoked app password fails at once (the directory no longer has it).
	revoked := w.dir(func(m *config.Mailbox) { m.AppPasswords = nil })
	if _, err := c.CheckToken(revoked, ip("192.0.2.10"), w.token); !errors.Is(err, ErrFailed) {
		t.Fatalf("revoked: %v", err)
	}
	if Valid(revoked, g) {
		t.Fatal("grant still valid after revoking")
	}
	// Guessed tokens from one network are throttled like guessed passwords.
	for i := 0; i < PairLimit; i++ {
		_, _, guess := config.NewAppPassword()
		c.CheckToken(dir, ip("198.51.100.1"), guess)
	}
	if _, _, guess := config.NewAppPassword(); true {
		if _, err := c.CheckToken(dir, ip("198.51.100.1"), guess); !errors.Is(err, ErrThrottled) {
			t.Fatalf("guesses: %v", err)
		}
	}
	// Wrong secrets for the mailbox's id stop its token from that network.
	wrong := w.token[:len(w.token)-1] + "a"
	if wrong == w.token {
		wrong = w.token[:len(w.token)-1] + "b"
	}
	for i := 0; i < PairLimit; i++ {
		c.CheckToken(dir, ip("198.51.100.2"), wrong)
	}
	if _, err := c.CheckToken(dir, ip("198.51.100.2"), w.token); !errors.Is(err, ErrThrottled) {
		t.Fatalf("throttle: %v", err)
	}
}
