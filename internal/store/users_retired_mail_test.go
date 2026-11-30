package store

import (
	"errors"
	"testing"

	"github.com/danielgtmn/ablage"
)

// Mail domains are left from versions with e-mail (moved to OwnMail).
// Deleting their owner hands them (and organisations) to the admin who deletes the user, or to
// another admin; their rows and everything below them stay.
func TestDeleteUserHandsOverRetiredMailDomains(t *testing.T) {
	eachStore(t, func(t *testing.T, s *Store) {
		root, err := s.CreateUser(ctx, "root", "", RoleAdmin, true)
		if err != nil {
			t.Fatal(err)
		}
		other, err := s.CreateUser(ctx, "other", "", RoleAdmin, false)
		if err != nil {
			t.Fatal(err)
		}
		bob, err := s.CreateUser(ctx, "bob", "", RoleMember, false)
		if err != nil {
			t.Fatal(err)
		}
		carol, err := s.CreateUser(ctx, "carol", "", RoleMember, false)
		if err != nil {
			t.Fatal(err)
		}
		org := "org-bob"
		if err := s.r.orgs.Create(ctx, &organisationRow{ID: org, OwnerID: bob.ID, Name: "Bob & Co", CreatedAt: s.now()}); err != nil {
			t.Fatal(err)
		}
		for _, d := range []mailDomainRow{
			{ID: "bob.example.com", OwnerID: bob.ID, CreatedAt: s.now(), OrganisationID: &org},
			{ID: "carol.example.com", OwnerID: carol.ID, CreatedAt: s.now()},
		} {
			if err := s.r.mailDomains.Create(ctx, &d); err != nil {
				t.Fatal(err)
			}
		}
		if err := s.r.mailboxes.Create(ctx, &mailboxRow{StorageID: "box1", Domain: "bob.example.com", LocalPart: "info", CreatedAt: s.now()}); err != nil {
			t.Fatal(err)
		}

		if err := s.DeleteUser(ctx, bob.ID, root.ID); err != nil {
			t.Fatal(err)
		}
		if d, err := s.r.mailDomains.Get(ctx, "bob.example.com"); err != nil || d.OwnerID != root.ID || d.OrganisationID == nil || *d.OrganisationID != org {
			t.Fatalf("bob's mail domain: %+v %v", d, err)
		}
		if o, err := s.r.orgs.Get(ctx, org); err != nil || o.OwnerID != root.ID {
			t.Fatalf("bob's organisation: %+v %v", o, err)
		}
		if n, err := s.r.mailboxes.Count(ctx, ablage.Eq("domain", "bob.example.com")); err != nil || n != 1 {
			t.Fatalf("mailboxes kept: %d %v", n, err)
		}
		// Without an heir (or the user itself) another admin takes them.
		if err := s.DeleteUser(ctx, carol.ID, ""); err != nil {
			t.Fatal(err)
		}
		if d, err := s.r.mailDomains.Get(ctx, "carol.example.com"); err != nil || (d.OwnerID != root.ID && d.OwnerID != other.ID) {
			t.Fatalf("carol's mail domain: %+v %v", d, err)
		}
		// An admin who owns them can be deleted while another admin is left.
		if err := s.DeleteUser(ctx, root.ID, root.ID); err != nil {
			t.Fatal(err)
		}
		if d, _ := s.r.mailDomains.Get(ctx, "bob.example.com"); d.OwnerID != other.ID {
			t.Fatalf("after deleting root: %+v", d)
		}
		if err := s.DeleteUser(ctx, other.ID, ""); !errors.Is(err, ErrConflict) {
			t.Fatalf("last admin: %v", err)
		}
	})
}
