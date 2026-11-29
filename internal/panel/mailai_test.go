package panel

import (
	"context"
	"testing"

	"github.com/danielgtmn/ownpanel/internal/mail/config"
	"github.com/danielgtmn/ownpanel/internal/store"
)

// activity returns the entries of action, newest first.
func (w *mailWorld) activity(t *testing.T, action string) []store.Activity {
	t.Helper()
	list, err := w.svc.store.Activities(context.Background(), 500)
	if err != nil {
		t.Fatal(err)
	}
	var out []store.Activity
	for _, a := range list {
		if a.Action == action {
			out = append(out, a)
		}
	}
	return out
}

func TestMayUseAIPermissions(t *testing.T) {
	ctx := context.Background()
	actors := []struct {
		name string
		a    Actor
	}{
		{"admin", admin}, {"admin write token", rootWriteTok}, {"member", bob}, {"member read token", bobRead},
		{"member site token", bobLimited}, {"admin read token", rootRead}, {"admin site token", rootLimited},
		{"nobody", nobody},
	}
	F, N, U := Forbidden, NotFound, Unauthenticated
	ops := []struct {
		name string
		run  func(w *mailWorld, a Actor) error
		want []Kind
	}{
		{"member's mailbox", func(w *mailWorld, a Actor) error {
			_, err := w.svc.SetMailboxMayUseAI(ctx, a, w.bobBox, false)
			return err
		}, []Kind{ok, ok, ok, F, F, F, F, U}},
		{"admin's mailbox", func(w *mailWorld, a Actor) error {
			_, err := w.svc.SetMailboxMayUseAI(ctx, a, w.rootBox, false)
			return err
		}, []Kind{ok, ok, N, N, F, F, F, U}},
		{"member's domain", func(w *mailWorld, a Actor) error {
			_, err := w.svc.SetMailDomainMayUseAI(ctx, a, "bobsite.example.com", false)
			return err
		}, []Kind{ok, ok, ok, F, F, F, F, U}},
		{"admin's domain", func(w *mailWorld, a Actor) error {
			_, err := w.svc.SetMailDomainMayUseAI(ctx, a, "rootsite.example.com", false)
			return err
		}, []Kind{ok, ok, N, N, F, F, F, U}},
	}
	for _, op := range ops {
		for i, ac := range actors {
			w := newMailWorld(t)
			err := op.run(w, ac.a)
			got := ok
			if err != nil {
				got = KindOf(err)
			}
			if got != op.want[i] {
				t.Errorf("%s as %s: got %v (%v), want %v", op.name, ac.name, got, err, op.want[i])
			}
		}
	}
}

func TestMayUseAI(t *testing.T) {
	ctx := context.Background()
	w := newMailWorld(t)
	sid := w.mailboxStorageID(t, w.bobBox)
	lastDomain := func(name string) config.Domain {
		t.Helper()
		for _, d := range w.mail.last().Domains {
			if d.Name == name {
				return d
			}
		}
		t.Fatalf("domain %s not pushed", name)
		return config.Domain{}
	}

	// Allowed by default.
	m, err := w.svc.MailboxOf(ctx, bob, w.bobBox)
	if err != nil || !m.MayUseAI {
		t.Fatalf("default mailbox: %+v %v", m, err)
	}
	d, err := w.svc.MailDomainOf(ctx, bob, "bobsite.example.com")
	if err != nil || !d.MayUseAI {
		t.Fatalf("default domain: %+v %v", d, err)
	}

	// The mailbox: turned off, shown, pushed, recorded.
	m, err = w.svc.SetMailboxMayUseAI(ctx, bob, w.bobBox, false)
	if err != nil || m.MayUseAI || m.ID != w.bobBox {
		t.Fatalf("turn off mailbox: %+v %v", m, err)
	}
	if !w.lastMailbox(t, sid).NoMCP {
		t.Fatal("mailbox flag not pushed")
	}
	list, err := w.svc.Mailboxes(ctx, bob, "bobsite.example.com")
	if err != nil || len(list) != 1 || list[0].MayUseAI {
		t.Fatalf("list: %+v %v", list, err)
	}
	if a := w.activity(t, "mail.mailbox.may-use-ai"); len(a) != 1 || a[0].Target != "info@bobsite.example.com" || a[0].Detail != "turned off" {
		t.Fatalf("activity: %+v", a)
	}
	// The same again changes nothing and records nothing.
	if _, err := w.svc.SetMailboxMayUseAI(ctx, bob, w.bobBox, false); err != nil {
		t.Fatal(err)
	}
	if a := w.activity(t, "mail.mailbox.may-use-ai"); len(a) != 1 {
		t.Fatalf("recorded twice: %+v", a)
	}
	if m, err = w.svc.SetMailboxMayUseAI(ctx, bob, w.bobBox, true); err != nil || !m.MayUseAI {
		t.Fatalf("allow mailbox: %+v %v", m, err)
	}
	if w.lastMailbox(t, sid).NoMCP {
		t.Fatal("mailbox still off")
	}
	if a := w.activity(t, "mail.mailbox.may-use-ai"); len(a) != 2 || a[0].Detail != "allowed" {
		t.Fatalf("activity: %+v", a)
	}

	// The domain.
	d, err = w.svc.SetMailDomainMayUseAI(ctx, bob, "BobSite.example.com", false)
	if err != nil || d.MayUseAI || d.Domain != "bobsite.example.com" {
		t.Fatalf("turn off domain: %+v %v", d, err)
	}
	if !lastDomain("bobsite.example.com").NoMCP || lastDomain("rootsite.example.com").NoMCP {
		t.Fatal("domain flag not pushed (or pushed for the wrong domain)")
	}
	if d, _ := w.svc.MailDomainOf(ctx, bob, "bobsite.example.com"); d.MayUseAI {
		t.Fatal("domain still allowed")
	}
	if a := w.activity(t, "mail.domain.may-use-ai"); len(a) != 1 || a[0].Target != "bobsite.example.com" || a[0].Detail != "turned off" {
		t.Fatalf("activity: %+v", a)
	}
	if d, err = w.svc.SetMailDomainMayUseAI(ctx, bob, "bobsite.example.com", true); err != nil || !d.MayUseAI {
		t.Fatalf("allow domain: %+v %v", d, err)
	}
	if lastDomain("bobsite.example.com").NoMCP {
		t.Fatal("domain still off")
	}
	if _, err := w.svc.SetMailDomainMayUseAI(ctx, bob, "missing.example.com", false); KindOf(err) != NotFound {
		t.Fatalf("missing domain: %v", err)
	}
	if _, err := w.svc.SetMailboxMayUseAI(ctx, bob, "nope", false); KindOf(err) != NotFound {
		t.Fatalf("missing mailbox: %v", err)
	}
}
