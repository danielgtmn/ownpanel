package client

import (
	"context"
	"testing"
)

// Other mailboxes a call reaches are touched once per Client; a refusal
// stops the call. The own mailbox is never touched.
func TestTouch(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	g := e.client("alice@example.org").g
	var touched []string
	c := New(e.srv, g, Options{Touch: func(sid string) error { touched = append(touched, sid); return nil }})
	c.Folders(ctx, "")
	c.Folders(ctx, "team@example.org")
	c.Search(ctx, Query{Mailbox: "team@example.org"})
	if len(touched) != 1 || touched[0] != idTeam {
		t.Fatalf("touched %v", touched)
	}
	busy := New(e.srv, g, Options{Touch: func(string) error { return ErrBusy }})
	if _, err := busy.Folders(ctx, "team@example.org"); err != ErrBusy {
		t.Fatalf("busy: %v", err)
	}
	if _, err := busy.Folders(ctx, ""); err != nil {
		t.Fatalf("own mailbox: %v", err)
	}
}
