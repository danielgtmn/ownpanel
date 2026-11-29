package mcp

import (
	"context"
	"crypto/rand"
	"testing"

	"github.com/danielgtmn/panzerschrank"

	"github.com/danielgtmn/ownpanel/internal/panel"
)

// The tools of mailai.go and their annotations (see TestToolsAndAnnotations).
var _ = expectTools(map[string]toolWant{
	"set_mail_domain_ai_access": {idempotent: true},
	"set_mailbox_ai_access":     {idempotent: true},
})

func TestMailAIAccessTools(t *testing.T) {
	key := make([]byte, panzerschrank.KeySize)
	rand.Read(key)
	box, _ := panzerschrank.New(key)
	e := newEnvWith(t, "", func(c *panel.Config) {
		c.Secrets, c.MXResolver, c.MailHost = box, mxHere{}, "mail.example.net"
	})
	ctx := context.Background()
	cs := e.connect(t, e.write)
	var d mailDomainOutput
	ok(t, call_(t, cs, "enable_mail_domain", map[string]any{"domain": "example.com"}), &d)
	if !d.MailDomain.MayUseAI {
		t.Fatalf("allowed by default %+v", d.MailDomain)
	}
	mb, err := e.svc.CreateMailbox(ctx, e.admin, "example.com", panel.MailboxInput{LocalPart: "info", Password: "mailbox-password-1"})
	if err != nil {
		t.Fatal(err)
	}
	var boxes mailboxesOutput
	ok(t, call_(t, cs, "list_mailboxes", map[string]any{"domain": "example.com"}), &boxes)
	if len(boxes.Mailboxes) != 1 || !boxes.Mailboxes[0].MayUseAI {
		t.Fatalf("allowed by default %+v", boxes)
	}

	var m mailboxOutput
	ok(t, call_(t, cs, "set_mailbox_ai_access", map[string]any{"id": mb.ID, "allowed": false}), &m)
	if m.Mailbox.MayUseAI || m.Mailbox.ID != mb.ID {
		t.Fatalf("turned off %+v", m.Mailbox)
	}
	ok(t, call_(t, cs, "list_mailboxes", map[string]any{"domain": "example.com"}), &boxes)
	if boxes.Mailboxes[0].MayUseAI {
		t.Fatalf("listed %+v", boxes)
	}
	ok(t, call_(t, cs, "set_mail_domain_ai_access", map[string]any{"domain": "example.com", "allowed": false}), &d)
	if d.MailDomain.MayUseAI {
		t.Fatalf("domain turned off %+v", d.MailDomain)
	}
	var domains mailDomainsOutput
	ok(t, call_(t, cs, "list_mail_domains", nil), &domains)
	if len(domains.MailDomains) != 1 || domains.MailDomains[0].MayUseAI {
		t.Fatalf("domain listed %+v", domains)
	}
	ok(t, call_(t, cs, "set_mail_domain_ai_access", map[string]any{"domain": "example.com", "allowed": true}), &d)
	ok(t, call_(t, cs, "set_mailbox_ai_access", map[string]any{"id": mb.ID, "allowed": true}), &m)
	if !d.MailDomain.MayUseAI || !m.Mailbox.MayUseAI {
		t.Fatalf("allowed again %+v %+v", d.MailDomain, m.Mailbox)
	}

	// The same permission checks as the web.
	ro := e.connect(t, e.read)
	refused(t, call_(t, ro, "set_mailbox_ai_access", map[string]any{"id": mb.ID, "allowed": false}), "can only read")
	refused(t, call_(t, ro, "set_mail_domain_ai_access", map[string]any{"domain": "example.com", "allowed": false}), "can only read")
	refused(t, call_(t, cs, "set_mailbox_ai_access", map[string]any{"id": "nope", "allowed": false}), "not found")
	refused(t, call_(t, cs, "set_mail_domain_ai_access", map[string]any{"domain": "missing.example", "allowed": false}), "not")
}
