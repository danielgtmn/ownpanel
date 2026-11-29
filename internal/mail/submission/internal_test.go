package submission

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/danielgtmn/ownpanel/internal/mail/config"
	"github.com/danielgtmn/ownpanel/internal/mail/directory"
	"github.com/danielgtmn/ownpanel/internal/mail/storage"
)

// ReserveInternal (G5b): changes that deliver into calendars of the
// organisation count against the limits of the actor and the owner, not
// the domain, and are refused for a blocked mailbox.
func TestReserveInternal(t *testing.T) {
	ctx := context.Background()
	cl := &clock{}
	cl.t.Store(time.Now().UnixNano())
	st, err := storage.Open(t.TempDir(), storage.Options{Now: cl.Now})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	l := NewLimiter(st, cl.Now, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	d := directory.New(testConfig(t))
	actor := config.Mailbox{StorageID: idBob, Address: bob, SendPerHour: 5}
	owner := config.Mailbox{StorageID: idAlice, Address: alice, SendPerHour: 2}
	for i := 0; i < 2; i++ {
		if err := l.ReserveInternal(ctx, d, actor, owner); err != nil {
			t.Fatal(i, err)
		}
	}
	if err := l.ReserveInternal(ctx, d, actor, owner); !errors.Is(err, errRateLimited) {
		t.Fatalf("over the owner's limit: %v", err)
	}
	for _, c := range []struct {
		key  string
		want int
	}{{storage.KeySends + idBob, 2}, {storage.KeySends + idAlice, 2}, {storage.KeyDomainSends + "example.org", 0}} {
		n, err := st.CountMarks(ctx, c.key, cl.Now().Add(-time.Hour))
		if err != nil || n != c.want {
			t.Errorf("%s: %d, want %d (%v)", c.key, n, c.want, err)
		}
	}
	if err := st.SetBlocked(ctx, idBob, "test"); err != nil {
		t.Fatal(err)
	}
	if err := l.ReserveInternal(ctx, d, actor); !errors.Is(err, ErrBlocked) {
		t.Fatalf("blocked: %v", err)
	}
}
