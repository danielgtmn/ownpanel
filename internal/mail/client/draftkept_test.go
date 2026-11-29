package client

import (
	"context"
	"errors"
	"testing"
)

// When only removing the replaced draft fails, the new draft's id comes
// back (with DraftKept), so the caller does not save it again.
func TestSaveDraftKeepsNewWhenOldStays(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	c := e.client("alice@example.org")
	old, err := c.SaveDraft(ctx, "", Draft{Subject: "v1"}, "")
	if err != nil {
		t.Fatal(err)
	}
	broken := errors.New("disk trouble")
	c.expungeFn = func(context.Context, *group) ([]uint32, error) { return nil, broken }
	id, err := c.SaveDraft(ctx, "", Draft{Subject: "v2"}, old)
	var kept *DraftKept
	if !errors.As(err, &kept) || !errors.Is(err, broken) || id == "" || id == old {
		t.Fatalf("%q %v", id, err)
	}
	if m, err := c.Message(ctx, id, false); err != nil || m.Subject != "v2" {
		t.Fatalf("new draft %+v %v", m, err)
	}
	if _, err := c.Message(ctx, old, false); err != nil {
		t.Fatalf("old draft gone: %v", err)
	}
}
