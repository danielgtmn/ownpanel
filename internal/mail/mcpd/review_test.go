package mcpd

import (
	"context"
	"encoding/base64"
	"strings"
	"testing"

	"github.com/danielgtmn/ownpanel/internal/mail/config"
	"github.com/danielgtmn/ownpanel/internal/mail/mailtest"
	"github.com/danielgtmn/ownpanel/internal/mail/oauth"
	"github.com/danielgtmn/ownpanel/internal/mail/storage"
)

var idQuiet = mailtest.ID('8')

// reviewEnv is sendEnv with a shared mailbox kept from AI programs that
// alice may send as (and that keeps sent copies), and an alias of alice's
// organisation that delivers to another organisation's mailbox.
func reviewEnv(t *testing.T) *env {
	e := sendEnv(t)
	cfg := *e.cfg
	cfg.Mailboxes = append(append([]config.Mailbox(nil), e.cfg.Mailboxes...),
		config.Mailbox{StorageID: idQuiet, Address: "quiet@example.org", Kind: config.KindShared, NoMCP: true, KeepSentCopy: true,
			Grants: []config.Grant{{StorageID: idAlice, Rights: []string{config.RightRead, config.RightSendAs}}}},
	)
	cfg.Aliases = append(append([]config.Alias(nil), e.cfg.Aliases...), config.Alias{Address: "cross@example.org", Targets: []string{"x@closed.example"}})
	if err := e.srv.Load(context.Background(), &cfg); err != nil {
		t.Fatal(err)
	}
	e.cfg = &cfg
	return e
}

// Sending as (or saving a draft from) a mailbox kept from AI programs is
// "not found", and nothing is sent or stored for it.
func TestSendAsUnreachableMailbox(t *testing.T) {
	e := reviewEnv(t)
	cs := e.connect(e.tokens["alice@example.org"])
	fails(t, callTool(t, cs, "send_message", map[string]any{"from": "quiet@example.org", "to": []string{"carol@example.org"},
		"subject": "Hi", "text": "x"}), "Not found")
	fails(t, callTool(t, cs, "save_draft", map[string]any{"from": "quiet@example.org", "to": []string{"carol@example.org"}}), "Not found")
	if n := len(e.folder(idCarol, storage.Inbox)); n != 0 {
		t.Fatalf("carol got %d", n)
	}
	if n := len(e.folder(idQuiet, "Sent")); n != 0 {
		t.Fatalf("sent copy for an unreachable mailbox: %d", n)
	}
}

// An alias that delivers to another organisation's mailbox is outside.
func TestAliasToOtherOrganisationIsOutside(t *testing.T) {
	e := reviewEnv(t)
	inside := e.connectAs(oauth.RightRead|oauth.RightSendInside, 100)
	fails(t, callTool(t, inside, "send_message", map[string]any{"to": []string{"cross@example.org"}, "subject": "Hi", "text": "x"}),
		"only within the organisation")
	if n := len(e.folder(idOther, storage.Inbox)); n != 0 {
		t.Fatalf("x got %d", n)
	}
}

// Without organise, sending a draft keeps it and a reply does not mark the
// original; the result says so.
func TestSendWithoutOrganise(t *testing.T) {
	e := reviewEnv(t)
	cs := e.connect(e.tokens["alice@example.org"])
	inside := e.connectAs(oauth.RightRead|oauth.RightSendInside, 100)
	var d draftOutT
	ok(t, callTool(t, cs, "save_draft", map[string]any{"to": []string{"carol@example.org"}, "subject": "Draft", "text": "Body"}), &d)
	var out sentOut
	ok(t, callTool(t, inside, "send_message", map[string]any{"draft_id": d.ID}), &out)
	if !strings.Contains(out.Warning, "draft was kept") || len(e.folder(idAlice, "Drafts")) != 1 {
		t.Fatalf("draft: %q, %d drafts", out.Warning, len(e.folder(idAlice, "Drafts")))
	}
	deliver(t, e, idAlice, storage.Inbox, "From: carol@example.org\r\nTo: alice@example.org\r\nSubject: Question\r\nMessage-ID: <q@example.org>\r\n\r\n?\r\n")
	var page struct {
		Messages []summaryOut `json:"messages"`
	}
	ok(t, callTool(t, cs, "search_messages", map[string]any{"subject": "Question"}), &page)
	ok(t, callTool(t, inside, "reply_message", map[string]any{"id": page.Messages[0].ID, "text": "!"}), &out)
	if !strings.Contains(out.Warning, "not marked") {
		t.Fatalf("reply warning %q", out.Warning)
	}
	ok(t, callTool(t, cs, "search_messages", map[string]any{"subject": "Question"}), &page)
	if page.Messages[0].Answered {
		t.Fatal("original marked answered without organise")
	}
}

// A message/rfc822 attachment handed in goes as a base64 file; only the
// server's own forward is attached as a message.
func TestMessageAttachmentFromCaller(t *testing.T) {
	e := reviewEnv(t)
	cs := e.connect(e.tokens["alice@example.org"])
	eml := base64.StdEncoding.EncodeToString([]byte("Subject: inner\r\n\r\nbody\r\n"))
	var out sentOut
	ok(t, callTool(t, cs, "send_message", map[string]any{"to": []string{"carol@example.org"}, "subject": "Att", "text": "x",
		"attachments": []map[string]any{{"filename": "m.eml", "content_type": "message/rfc822", "data": eml}}}), &out)
	in := e.folder(idCarol, storage.Inbox)
	last := in[len(in)-1]
	if strings.Contains(last, "message/rfc822") || !strings.Contains(last, "Content-Transfer-Encoding: base64") || strings.Contains(last, "Subject: inner") {
		t.Fatalf("attachment not a base64 file:\n%s", last)
	}
}
