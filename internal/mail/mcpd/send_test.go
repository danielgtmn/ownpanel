package mcpd

import (
	"context"
	"encoding/base64"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/danielgtmn/ownpanel/internal/mail/client"
	"github.com/danielgtmn/ownpanel/internal/mail/config"
	"github.com/danielgtmn/ownpanel/internal/mail/mailtest"
	"github.com/danielgtmn/ownpanel/internal/mail/oauth"
	"github.com/danielgtmn/ownpanel/internal/mail/signin"
	"github.com/danielgtmn/ownpanel/internal/mail/storage"
	"github.com/danielgtmn/ownpanel/internal/mail/web"
)

var (
	idCarol  = mailtest.ID('f')
	idOffice = mailtest.ID('9')
)

// sendEnv is newEnv with a second organisation-mate, a shared mailbox
// alice may send on behalf of, and an alias forwarding outside.
func sendEnv(t *testing.T) *env {
	e := newEnv(t)
	cfg := *e.cfg
	cfg.Mailboxes = append(append([]config.Mailbox(nil), e.cfg.Mailboxes...),
		config.Mailbox{StorageID: idCarol, Address: "carol@example.org", PasswordHash: mailtest.CheapHash("carol-pw")},
		config.Mailbox{StorageID: idOffice, Address: "office@example.org", Kind: config.KindShared, Grants: []config.Grant{
			{StorageID: idAlice, Rights: []string{config.RightRead, config.RightSendOnBehalf}}}},
	)
	cfg.Aliases = append(cfg.Aliases, config.Alias{Address: "out@example.org", Targets: []string{"friend@remote.test"}})
	if err := e.srv.Load(context.Background(), &cfg); err != nil {
		t.Fatal(err)
	}
	e.cfg = &cfg
	return e
}

// connectAs connects as alice with the given rights, as an OAuth grant
// would (G7b), with a cap on outside recipients.
func (e *env) connectAs(rights oauth.Rights, outsideCap int) *sdk.ClientSession {
	e.t.Helper()
	return e.connectWith(rights, rights, outsideCap)
}

// connectWith lists the tools of listed but calls them with rights (the
// check on every call, should the two ever differ).
func (e *env) connectWith(listed, rights oauth.Rights, outsideCap int) *sdk.ClientSession {
	e.t.Helper()
	o := Options{Backend: e.srv, Version: "test", Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), Now: time.Now, OutsideCap: outsideCap}
	servers := newServers(o)
	sdkHandler := sdk.NewStreamableHTTPHandler(func(*http.Request) *sdk.Server { return servers.get(listed) },
		&sdk.StreamableHTTPOptions{Stateless: true, JSONResponse: true, DisableLocalhostProtection: true})
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		dir := e.srv.Directory()
		m, _ := dir.MailboxByStorageID(idAlice)
		c := call{c: client.New(e.srv, signin.Grant{Mailbox: *m}, client.Options{}), dir: dir, rights: rights, sid: idAlice,
			slot: func() (func(), bool) { return func() {}, true }}
		sdkHandler.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), callKey{}, c)))
	})
	srv := httptest.NewServer(web.Handler(web.Options{MCP: h}))
	e.t.Cleanup(srv.Close)
	cl := sdk.NewClient(&sdk.Implementation{Name: "test", Version: "1"}, nil)
	cs, err := cl.Connect(context.Background(), &sdk.StreamableClientTransport{Endpoint: srv.URL + Path, DisableStandaloneSSE: true}, nil)
	if err != nil {
		e.t.Fatal(err)
	}
	e.t.Cleanup(func() { cs.Close() })
	return cs
}

// folder returns the messages of a folder as text.
func (e *env) folder(sid, name string) []string {
	e.t.Helper()
	ctx := context.Background()
	if err := e.srv.Store().EnsureMailbox(ctx, sid); err != nil {
		e.t.Fatal(err)
	}
	_, msgs, err := e.srv.Store().Select(ctx, sid, name)
	if err != nil {
		e.t.Fatal(err)
	}
	var out []string
	for _, m := range msgs {
		f, err := e.srv.Store().Open(m)
		if err != nil {
			e.t.Fatal(err)
		}
		b, _ := io.ReadAll(f)
		f.Close()
		out = append(out, string(b))
	}
	return out
}

func (e *env) queued() int {
	n, err := e.srv.Queue().Len(context.Background())
	if err != nil {
		e.t.Fatal(err)
	}
	return n
}

func TestSendMessage(t *testing.T) {
	e := sendEnv(t)
	cs := e.connect(e.tokens["alice@example.org"])
	pdf := base64.StdEncoding.EncodeToString([]byte("%PDF-1.4 test"))
	var out sentOut
	ok(t, callTool(t, cs, "send_message", map[string]any{
		"to": []string{"Carol <carol@example.org>"}, "bcc": []string{"friend@remote.test"}, "subject": "Plan",
		"text": "Here it is.", "attachments": []map[string]any{{"filename": "plan.pdf", "content_type": "application/pdf", "data": pdf}},
	}), &out)
	if out.MessageID == "" || out.SentCopyID == "" || out.Warning != "" {
		t.Fatalf("sent %+v", out)
	}
	in := e.folder(idCarol, storage.Inbox)
	if len(in) != 1 {
		t.Fatalf("carol's inbox %d", len(in))
	}
	for _, want := range []string{"Received: from [192.0.2.10] (authenticated)", "with HTTPS (AI program)", "From: <alice@example.org>",
		"Subject: Plan", "filename=plan.pdf", "Content-Type: application/pdf"} {
		if !strings.Contains(in[0], want) {
			t.Errorf("message lacks %q:\n%s", want, in[0])
		}
	}
	if strings.Contains(in[0], "friend@remote.test") {
		t.Error("Bcc shown to recipients")
	}
	if e.queued() != 1 {
		t.Fatalf("queue %d", e.queued())
	}
	if sent := e.folder(idAlice, "Sent"); len(sent) != 1 || !strings.Contains(sent[0], "Subject: Plan") {
		t.Fatalf("Sent copy %d", len(sent))
	}

	// On behalf of a shared mailbox: From it, Sender alice.
	ok(t, callTool(t, cs, "send_message", map[string]any{"from": "office@example.org", "to": []string{"carol@example.org"},
		"subject": "From the office", "text": "Hi."}), &out)
	in = e.folder(idCarol, storage.Inbox)
	if len(in) != 2 || !strings.Contains(in[1], "From: <office@example.org>") || !strings.Contains(in[1], "Sender: <alice@example.org>") {
		t.Fatalf("on behalf:\n%s", in[len(in)-1])
	}
	// Addresses alice may not use, and too many recipients.
	fails(t, callTool(t, cs, "send_message", map[string]any{"from": "carol@example.org", "to": []string{"carol@example.org"}, "text": "x"}),
		"may not send as")
	fails(t, callTool(t, cs, "send_message", map[string]any{"subject": "x"}), "at least one recipient")
	many := make([]string, 0, 200)
	for range 200 {
		many = append(many, "carol@example.org")
	}
	fails(t, callTool(t, cs, "send_message", map[string]any{"to": many, "text": "x"}), "recipients")
	// An attachment taken from a message.
	fails(t, callTool(t, cs, "send_message", map[string]any{"to": []string{"carol@example.org"},
		"attachments": []map[string]any{{"message_id": "alice@example.org/SU5CT1g/1/99", "index": 1}}}), "Not found")
}

func TestSendDraftAndReplyAndForward(t *testing.T) {
	e := sendEnv(t)
	cs := e.connect(e.tokens["alice@example.org"])
	ctx := context.Background()

	// A saved draft is sent as it is and removed.
	var d draftOutT
	ok(t, callTool(t, cs, "save_draft", map[string]any{"to": []string{"carol@example.org"}, "subject": "Draft", "text": "Body"}), &d)
	var out sentOut
	ok(t, callTool(t, cs, "send_message", map[string]any{"draft_id": d.ID}), &out)
	if in := e.folder(idCarol, storage.Inbox); len(in) != 1 || !strings.Contains(in[0], "Subject: Draft") || !strings.Contains(in[0], "Body") {
		t.Fatalf("draft not sent: %v", in)
	}
	if drafts := e.folder(idAlice, "Drafts"); len(drafts) != 0 {
		t.Fatalf("draft kept: %d", len(drafts))
	}

	// Reply all to a message from carol to alice and bob.
	orig := "From: Carol <carol@example.org>\r\nTo: alice@example.org, bob@example.org\r\nCc: friend@remote.test\r\n" +
		"Subject: Lunch\r\nMessage-ID: <lunch@example.org>\r\nReferences: <start@example.org>\r\n\r\nShall we?\r\n"
	deliver(t, e, idAlice, storage.Inbox, orig)
	var page struct {
		Messages []summaryOut `json:"messages"`
	}
	ok(t, callTool(t, cs, "search_messages", map[string]any{"subject": "Lunch"}), &page)
	if len(page.Messages) != 1 {
		t.Fatalf("search %d", len(page.Messages))
	}
	id := page.Messages[0].ID
	ok(t, callTool(t, cs, "reply_message", map[string]any{"id": id, "reply_all": true, "text": "Yes!"}), &out)
	in := e.folder(idCarol, storage.Inbox)
	r := in[len(in)-1]
	for _, want := range []string{"Subject: Re: Lunch", "In-Reply-To: <lunch@example.org>", "References: <start@example.org> <lunch@example.org>",
		"To: \"Carol\" <carol@example.org>", "Cc: <bob@example.org>, <friend@remote.test>", "Yes!", "> Shall we?"} {
		if !strings.Contains(r, want) {
			t.Errorf("reply lacks %q:\n%s", want, r)
		}
	}
	if strings.Contains(strings.SplitN(r, "\r\n\r\n", 2)[0], "alice@example.org>,") {
		t.Error("reply all includes the own address")
	}
	if len(e.folder(idBob, storage.Inbox)) != 1 {
		t.Fatal("bob got no reply")
	}
	var msg struct {
		Answered bool `json:"answered"`
	}
	ok(t, callTool(t, cs, "get_message", map[string]any{"id": id}), &msg)
	if !msg.Answered {
		t.Fatal("original not marked answered")
	}

	// Forward: the original goes along whole.
	ok(t, callTool(t, cs, "forward_message", map[string]any{"id": id, "to": []string{"carol@example.org"}, "text": "FYI"}), &out)
	in = e.folder(idCarol, storage.Inbox)
	f := in[len(in)-1]
	for _, want := range []string{"Subject: Fwd: Lunch", "Content-Type: message/rfc822", "FYI", "Message-ID: <lunch@example.org>"} {
		if !strings.Contains(f, want) {
			t.Errorf("forward lacks %q:\n%s", want, f)
		}
	}
	_, msgs, _ := e.srv.Store().Select(ctx, idAlice, storage.Inbox)
	if !msgs[0].HasFlag("$Forwarded") {
		t.Fatalf("original not marked forwarded: %v", msgs[0].Flags)
	}
}

type draftOutT struct {
	ID string `json:"id"`
}

func TestSendRights(t *testing.T) {
	e := sendEnv(t)
	ctx := context.Background()
	names := func(cs *sdk.ClientSession) map[string]bool {
		lt, err := cs.ListTools(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		m := map[string]bool{}
		for _, tl := range lt.Tools {
			m[tl.Name] = true
		}
		return m
	}

	// Read only: no organising or sending tools are listed, and calling one
	// anyway is refused.
	ro := e.connectAs(oauth.RightRead, 0)
	n := names(ro)
	if !n["search_messages"] || n["set_flags"] || n["save_draft"] || n["send_message"] || len(n) != 7 {
		t.Fatalf("read-only tools %v", n)
	}
	for tool := range toolRights {
		if toolRights[tool] == oauth.RightRead {
			continue
		}
		res, err := ro.CallTool(ctx, &sdk.CallToolParams{Name: tool, Arguments: map[string]any{}})
		if err == nil && !res.IsError {
			t.Fatalf("%s allowed with read only", tool)
		}
	}
	// The right is checked on every call, not only when listing.
	mixed := e.connectWith(oauth.AllRights, oauth.RightRead, 0)
	fails(t, callTool(t, mixed, "set_flags", map[string]any{"ids": []string{"x"}, "flagged": true}), "not allowed to do this")
	fails(t, callTool(t, mixed, "send_message", map[string]any{"to": []string{"carol@example.org"}, "text": "x"}), "not allowed to do this")

	// Organise without sending.
	if n := names(e.connectAs(oauth.RightRead|oauth.RightOrganise, 0)); !n["set_flags"] || n["send_message"] || len(n) != 17 {
		t.Fatalf("organise tools %v", n)
	}

	// Sending inside the organisation: carol yes; outside addresses, other
	// organisations of this server and local aliases forwarding outside no.
	in := e.connectAs(oauth.RightRead|oauth.RightSendInside, 0)
	if n := names(in); !n["send_message"] || n["set_flags"] {
		t.Fatalf("send-inside tools %v", n)
	}
	var out sentOut
	ok(t, callTool(t, in, "send_message", map[string]any{"to": []string{"carol@example.org"}, "text": "inside"}), &out)
	for _, to := range []string{"friend@remote.test", "x@closed.example", "out@example.org"} {
		fails(t, callTool(t, in, "send_message", map[string]any{"to": []string{"carol@example.org", to}, "text": "x"}),
			"only within the organisation")
	}
	if len(e.folder(idCarol, storage.Inbox)) != 1 || e.queued() != 0 {
		t.Fatal("refused messages went out")
	}

	// Sending outside, up to the daily cap.
	outside := e.connectAs(oauth.AllRights, 3)
	ok(t, callTool(t, outside, "send_message", map[string]any{"to": []string{"a@remote.test", "b@remote.test"}, "cc": []string{"carol@example.org"}, "text": "1"}), &out)
	fails(t, callTool(t, outside, "send_message", map[string]any{"to": []string{"c@remote.test", "d@remote.test"}, "text": "2"}), "at most 3 recipients outside")
	ok(t, callTool(t, outside, "send_message", map[string]any{"to": []string{"c@remote.test"}, "text": "3"}), &out)
	fails(t, callTool(t, outside, "send_message", map[string]any{"to": []string{"d@remote.test"}, "text": "4"}), "at most 3")
	// Inside the organisation is not capped.
	ok(t, callTool(t, outside, "send_message", map[string]any{"to": []string{"carol@example.org"}, "text": "5"}), &out)
	// A refused send does not use up the cap.
	n2, _ := e.srv.Store().CountMarks(ctx, storage.KeyAIOutside+idAlice, time.Now().Add(-time.Hour))
	if n2 != 3 {
		t.Fatalf("cap entries %d", n2)
	}
}

func TestSendCapReleasedOnFailure(t *testing.T) {
	e := sendEnv(t)
	ctx := context.Background()
	cfg := *e.cfg
	cfg.Mailboxes = append([]config.Mailbox(nil), e.cfg.Mailboxes...)
	cfg.Mailboxes[0].SendPerHour = 1
	if err := e.srv.Load(ctx, &cfg); err != nil {
		t.Fatal(err)
	}
	cs := e.connectAs(oauth.AllRights, 10)
	var out sentOut
	ok(t, callTool(t, cs, "send_message", map[string]any{"to": []string{"a@remote.test"}, "text": "1"}), &out)
	// The mailbox's own limit refuses the next one, and its outside
	// recipient is not counted.
	fails(t, callTool(t, cs, "send_message", map[string]any{"to": []string{"b@remote.test"}, "text": "2"}), "Sending limit reached")
	if n, _ := e.srv.Store().CountMarks(ctx, storage.KeyAIOutside+idAlice, time.Now().Add(-time.Hour)); n != 1 {
		t.Fatalf("cap entries %d", n)
	}
}
