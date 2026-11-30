package panel

import (
	"context"
	"testing"
)

// The way back in on the server (ownpaneld set-password): a new password,
// every session ends, and only the server's command line may do it.
func TestSetPasswordOnServer(t *testing.T) {
	svc, _, _ := newService(t)
	ctx := context.Background()
	if _, err := svc.CreateUser(ctx, admin, alice); err != nil {
		t.Fatal(err)
	}
	_, secret, err := svc.Login(ctx, Credentials{Name: "alice", Password: "alice-password-1", ClientIP: "192.0.2.1"})
	if err != nil {
		t.Fatal(err)
	}
	a, err := svc.SessionActor(ctx, secret)
	if err != nil {
		t.Fatal(err)
	}

	wantKind(t, svc.SetPasswordOnServer(ctx, admin, "alice", "alice-password-2"), Forbidden)
	wantKind(t, svc.SetPasswordOnServer(ctx, a, "alice", "alice-password-2"), Forbidden)
	wantKind(t, svc.SetPasswordOnServer(ctx, System, "alice", "short"), Invalid)
	wantKind(t, svc.SetPasswordOnServer(ctx, System, "nobody", "alice-password-2"), NotFound)

	if err := svc.SetPasswordOnServer(ctx, System, " alice ", "alice-password-2"); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SessionActor(ctx, secret); KindOf(err) != Unauthenticated {
		t.Fatalf("the old session still works: %v", err)
	}
	_, _, err = svc.Login(ctx, Credentials{Name: "alice", Password: "alice-password-1", ClientIP: "192.0.2.1"})
	wantKind(t, err, Unauthenticated)
	if _, _, err := svc.Login(ctx, Credentials{Name: "alice", Password: "alice-password-2", ClientIP: "192.0.2.1"}); err != nil {
		t.Fatal(err)
	}
	acts, _ := svc.store.Activities(ctx, 5)
	found := false
	for _, x := range acts {
		if x.Action == "user.update" && x.Target == "alice" && x.Detail == "password set on the server" && x.Actor == "system" {
			found = true
		}
	}
	if !found {
		t.Fatalf("no activity entry: %+v", acts)
	}
}
