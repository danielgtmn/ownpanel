package directory

import (
	"testing"

	"github.com/danielgtmn/ownpanel/internal/mail/config"
)

func TestAppPasswordOwnerAndMayUseAI(t *testing.T) {
	cfg := testConfig()
	cfg.Mailboxes[1].AppPasswords = []config.AppPassword{{ID: "aaaaaaaaaaaaaaaa"}}
	cfg.Mailboxes[2].NoMCP = true
	cfg.Domains[1].NoMCP = true
	d := New(cfg)
	if m, ok := d.AppPasswordOwner("aaaaaaaaaaaaaaaa"); !ok || m.Address != "second@a.test" {
		t.Fatalf("owner %v %v", m, ok)
	}
	if _, ok := d.AppPasswordOwner("bbbbbbbbbbbbbbbb"); ok {
		t.Fatal("unknown id found")
	}
	first, _ := d.Mailbox("first@a.test")
	only, _ := d.Mailbox("only@b.test")
	if !d.MayUseAI(first) || d.MayUseAI(only) || d.MayUseAI(nil) {
		t.Fatal("MayUseAI")
	}
	// The domain's switch alone is enough.
	cfg = testConfig()
	cfg.Domains[0].NoMCP = true
	d = New(cfg)
	first, _ = d.Mailbox("first@a.test")
	if d.MayUseAI(first) {
		t.Fatal("domain switch ignored")
	}
}
