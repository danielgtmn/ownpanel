package panel

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/danielgtmn/ownpanel/internal/mail/config"
)

// Rooms and equipment (G5b-2).

func TestResourceKindOfferedOnlyWhenKnown(t *testing.T) {
	ctx := context.Background()
	w := newMailWorld(t)
	svc := w.svc
	// An older mail service reports no kinds: not offered, not accepted.
	if k, _ := svc.MailboxKinds(ctx, bob); slices.Contains(k, config.KindResource) {
		t.Fatalf("kinds %v", k)
	}
	if _, err := svc.CreateMailbox(ctx, bob, "bobsite.example.com", MailboxInput{LocalPart: "room", Kind: "resource"}); KindOf(err) != Invalid ||
		!strings.Contains(err.Error(), "does not offer") {
		t.Fatalf("created without the service knowing the kind: %v", err)
	}
	if _, err := svc.SetMailboxKind(ctx, bob, w.bobBox, "resource", ""); KindOf(err) != Invalid {
		t.Fatalf("converted without the service knowing the kind: %v", err)
	}
	// The service reports it.
	w.mail.mu.Lock()
	w.mail.kinds = config.Kinds
	w.mail.mu.Unlock()
	if k, _ := svc.MailboxKinds(ctx, bob); !slices.Contains(k, config.KindResource) {
		t.Fatalf("kinds %v", k)
	}
	room, err := svc.CreateMailbox(ctx, bob, "bobsite.example.com", MailboxInput{LocalPart: "room", Kind: "resource", DisplayName: "Room A"})
	if err != nil || room.Kind != config.KindResource || room.Booking == nil || room.Booking.Type != "room" || room.Booking.MaxMinutes != 480 {
		t.Fatalf("create %+v %v", room, err)
	}
	if _, err := svc.CreateMailbox(ctx, bob, "bobsite.example.com", MailboxInput{LocalPart: "r2", Kind: "resource", Password: "mailbox-password-1"}); KindOf(err) != Invalid {
		t.Fatalf("resource with a password: %v", err)
	}
	pushed := pushedMailbox(t, w.mail.last(), "room@bobsite.example.com")
	if pushed.Kind != config.KindResource || pushed.PasswordHash != "" || pushed.Booking == nil || pushed.Booking.Type != config.ResourceRoom {
		t.Fatalf("pushed %+v", pushed)
	}
	// Nobody signs in to it.
	if err := svc.SetMailboxPassword(ctx, bob, room.ID, "mailbox-password-1"); KindOf(err) != Invalid {
		t.Fatalf("password: %v", err)
	}
	if _, err := svc.CreateAppPassword(ctx, bob, room.ID, "Phone"); KindOf(err) != Invalid {
		t.Fatalf("app password: %v", err)
	}
	yes := true
	if _, err := svc.SetMailboxAccount(ctx, bob, room.ID, MailboxAccount{AppPasswordsOnly: &yes}); KindOf(err) != Invalid {
		t.Fatalf("app passwords only: %v", err)
	}
	if _, err := svc.SetMailboxKeepSentCopy(ctx, bob, room.ID, true); KindOf(err) != Invalid {
		t.Fatalf("keep sent copy: %v", err)
	}
	// Approvers are Write holders, given like on a shared mailbox; a
	// resource never holds access itself.
	v, err := svc.SetMailboxGrant(ctx, bob, room.ID, "info@bobsite.example.com", []string{"write"})
	if err != nil || len(v.SharedWith) != 1 {
		t.Fatalf("grant %+v %v", v, err)
	}
	team, err := svc.CreateMailbox(ctx, bob, "bobsite.example.com", MailboxInput{LocalPart: "team", Kind: "shared"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SetMailboxGrant(ctx, bob, team.ID, "room@bobsite.example.com", []string{"read"}); KindOf(err) != Invalid {
		t.Fatalf("access given to a room: %v", err)
	}
}

func TestResourceBooking(t *testing.T) {
	ctx := context.Background()
	w := newMailWorld(t)
	svc := w.svc
	w.mail.kinds = config.Kinds
	room, err := svc.CreateMailbox(ctx, bob, "bobsite.example.com", MailboxInput{LocalPart: "beamer", Kind: "resource"})
	if err != nil {
		t.Fatal(err)
	}
	team, err := svc.CreateMailbox(ctx, bob, "bobsite.example.com", MailboxInput{LocalPart: "team", Kind: "shared"})
	if err != nil {
		t.Fatal(err)
	}
	in := BookingInput{Type: "equipment", Auto: "manual", Bookers: []string{" Info@BobSite.example.com", "team@bobsite.example.com", "info@bobsite.example.com"},
		WindowDays: 30, MaxMinutes: 120, Capacity: 0}
	v, err := svc.SetResourceBooking(ctx, bob, room.ID, in)
	if err != nil {
		t.Fatal(err)
	}
	b := v.Booking
	if b.Type != "equipment" || b.Auto != "manual" || b.WindowDays != 30 || b.MaxMinutes != 120 || b.MaxBookedMinutes != 2400 || len(b.Bookers) != 2 ||
		b.Bookers[0].Address != "info@bobsite.example.com" || b.Bookers[1].MailboxID != team.ID {
		t.Fatalf("booking %+v", b)
	}
	if act, target, detail, _ := lastActivity(t, w); act != "mail.mailbox.booking" || target != "beamer@bobsite.example.com" ||
		!strings.Contains(detail, "wait for approval") || !strings.Contains(detail, "team@bobsite.example.com") {
		t.Errorf("activity %s %s %q", act, target, detail)
	}
	pushed := pushedMailbox(t, w.mail.last(), "beamer@bobsite.example.com")
	info := pushedMailbox(t, w.mail.last(), "info@bobsite.example.com")
	teamP := pushedMailbox(t, w.mail.last(), "team@bobsite.example.com")
	if p := pushed.Booking; p == nil || p.Type != config.ResourceEquipment || p.Auto != config.BookManual ||
		!slices.Equal(p.Bookers, []string{info.StorageID, teamP.StorageID}) || p.WindowDays != 30 {
		t.Fatalf("pushed %+v", pushed.Booking)
	}
	// A booker made a room itself no longer books (view and push).
	if _, err := svc.SetMailboxKind(ctx, bob, team.ID, "resource", ""); err != nil {
		t.Fatal(err)
	}
	if v, _ := svc.MailboxOf(ctx, bob, room.ID); len(v.Booking.Bookers) != 1 {
		t.Fatalf("bookers after the team became a room: %+v", v.Booking.Bookers)
	}
	if p := pushedMailbox(t, w.mail.last(), "beamer@bobsite.example.com").Booking; !slices.Equal(p.Bookers, []string{info.StorageID}) {
		t.Fatalf("pushed bookers %+v", p.Bookers)
	}
	if _, err := svc.SetMailboxKind(ctx, bob, team.ID, "shared", ""); err != nil {
		t.Fatal(err)
	}
	// Bookers never come from outside the organisation, nor are rooms.
	for _, addr := range []string{"root@rootsite.example.com", "ghost@bobsite.example.com", "beamer@bobsite.example.com", "not an address"} {
		if _, err := svc.SetResourceBooking(ctx, bob, room.ID, BookingInput{Type: "room", Bookers: []string{addr}}); KindOf(err) != Invalid {
			t.Errorf("booker %s: %v", addr, err)
		}
	}
	for name, bad := range map[string]BookingInput{
		"type":     {Type: "car"},
		"auto":     {Type: "room", Auto: "maybe"},
		"window":   {Type: "room", WindowDays: 731},
		"minutes":  {Type: "room", MaxMinutes: -5},
		"capacity": {Type: "room", Capacity: -1},
	} {
		if _, err := svc.SetResourceBooking(ctx, bob, room.ID, bad); KindOf(err) != Invalid {
			t.Errorf("%s: %v", name, err)
		}
	}
	// Only rooms and equipment have booking rules; others' mailboxes are
	// not found; read-only actors may not change them.
	if _, err := svc.SetResourceBooking(ctx, bob, team.ID, BookingInput{Type: "room"}); KindOf(err) != Invalid {
		t.Errorf("on a shared mailbox: %v", err)
	}
	if _, err := svc.SetResourceBooking(ctx, bob, w.rootBox, BookingInput{Type: "room"}); KindOf(err) != NotFound {
		t.Errorf("someone else's mailbox: %v", err)
	}
	if _, err := svc.SetResourceBooking(ctx, admin, room.ID, BookingInput{Type: "room"}); err != nil {
		t.Errorf("admin: %v", err)
	}
	// The booker deleted: bookings wait for approval instead of opening up.
	if _, err := svc.SetResourceBooking(ctx, bob, room.ID, BookingInput{Type: "room", Bookers: []string{"info@bobsite.example.com"}}); err != nil {
		t.Fatal(err)
	}
	if err := svc.DeleteMailbox(ctx, bob, w.bobBox); err != nil {
		t.Fatal(err)
	}
	if p := pushedMailbox(t, w.mail.last(), "beamer@bobsite.example.com").Booking; len(p.Bookers) != 0 || p.Auto != config.BookManual {
		t.Fatalf("after deleting the booker %+v", p)
	}
	view, _ := svc.MailboxOf(ctx, bob, room.ID)
	if len(view.Booking.Bookers) != 0 {
		t.Fatalf("view %+v", view.Booking)
	}
	// Converting: resource -> shared drops the rules, shared -> resource is
	// allowed, resource -> personal needs a password.
	v, err = svc.SetMailboxKind(ctx, bob, room.ID, "shared", "")
	if err != nil || v.Kind != "shared" || v.Booking != nil {
		t.Fatalf("to shared %+v %v", v, err)
	}
	if p := pushedMailbox(t, w.mail.last(), "beamer@bobsite.example.com"); p.Booking != nil || p.Kind != config.KindShared {
		t.Fatalf("pushed %+v", p)
	}
	v, err = svc.SetMailboxKind(ctx, bob, room.ID, "resource", "")
	if err != nil || v.Kind != "resource" || v.Booking == nil || v.Booking.Auto != "accept" {
		t.Fatalf("to resource %+v %v", v, err)
	}
	if _, err := svc.SetMailboxKind(ctx, bob, room.ID, "personal", ""); KindOf(err) != Invalid {
		t.Fatalf("personal without password: %v", err)
	}
	v, err = svc.SetMailboxKind(ctx, bob, room.ID, "personal", "mailbox-password-9")
	if err != nil || v.Kind != "personal" || v.Booking != nil {
		t.Fatalf("to personal %+v %v", v, err)
	}
	// Personal -> resource drops the sign-in data.
	v, err = svc.SetMailboxKind(ctx, bob, room.ID, "resource", "")
	if err != nil || v.Kind != "resource" {
		t.Fatalf("personal to resource %+v %v", v, err)
	}
	if p := pushedMailbox(t, w.mail.last(), "beamer@bobsite.example.com"); p.PasswordHash != "" || p.Kind != config.KindResource {
		t.Fatalf("pushed %+v", p)
	}
	if _, _, detail, _ := lastActivity(t, w); !strings.Contains(detail, "signed out everywhere") {
		t.Errorf("activity %q", detail)
	}
}
