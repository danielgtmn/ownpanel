package client

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strings"
	"testing"

	"github.com/danielgtmn/ownpanel/internal/mail/config"
	"github.com/danielgtmn/ownpanel/internal/mail/mailtest"
	"github.com/danielgtmn/ownpanel/internal/mail/server"
	"github.com/danielgtmn/ownpanel/internal/mail/signin"
	"github.com/danielgtmn/ownpanel/internal/mail/storage"
)

var (
	idAlice = mailtest.ID('a')
	idBob   = mailtest.ID('b')
	idTeam  = mailtest.ID('c')
	idCarol = mailtest.ID('d')
)

type env struct {
	t   *testing.T
	srv *server.Server
	cfg *config.Config
}

// newEnv: alice and bob are personal mailboxes; team is shared (alice may
// write, bob may only read); carol delegates herself to alice (read and
// manage).
func newEnv(t *testing.T) *env {
	t.Helper()
	srv, err := server.New(server.Options{DataDir: t.TempDir(), Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		FreeBytes: func() (int64, error) { return 10 << 30, nil }})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { srv.Store().Close() })
	cfg := &config.Config{
		Hostname:     "mail.example.net",
		Certificates: []config.Certificate{mailtest.Cert(t, "mail.example.net", false)},
		Domains:      []config.Domain{{Name: "example.org"}},
		Mailboxes: []config.Mailbox{
			{StorageID: idAlice, Address: "alice@example.org", PasswordHash: mailtest.Hash},
			{StorageID: idBob, Address: "bob@example.org", PasswordHash: mailtest.Hash},
			{StorageID: idTeam, Address: "team@example.org", Kind: config.KindShared, Grants: []config.Grant{
				{StorageID: idAlice, Rights: []string{"write", "send-as"}}, {StorageID: idBob, Rights: []string{"read"}}}},
			{StorageID: idCarol, Address: "carol@example.org", PasswordHash: mailtest.Hash, Grants: []config.Grant{
				{StorageID: idAlice, Rights: []string{"read", "manage"}}}},
		},
		Aliases: []config.Alias{{Address: "sales@example.org", Targets: []string{"alice@example.org"}}},
	}
	if err := srv.Load(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}
	return &env{t: t, srv: srv, cfg: cfg}
}

func (e *env) client(addr string) *Client {
	m, ok := e.srv.Directory().Mailbox(addr)
	if !ok {
		e.t.Fatalf("no mailbox %s", addr)
	}
	return New(e.srv, signin.Grant{Mailbox: *m}, Options{})
}

// deliver stores a message and returns its id.
func (e *env) deliver(sid, addr, folder, msg string, flags ...string) string {
	e.t.Helper()
	res, err := e.srv.Store().Append(context.Background(), sid, folder, strings.NewReader(msg), storage.AppendOptions{Flags: flags})
	if err != nil {
		e.t.Fatal(err)
	}
	return ID{Mailbox: addr, Folder: folder, UIDValidity: res.UIDValidity, UID: res.UID}.String()
}

func plain(from, subject, body string) string {
	return "From: " + from + "\r\nTo: alice@example.org\r\nSubject: " + subject + "\r\nMessage-ID: <" +
		strings.ReplaceAll(subject, " ", ".") + "@example.net>\r\nDate: Mon, 02 Jan 2026 10:00:00 +0000\r\n\r\n" + body + "\r\n"
}

func TestMailboxesAndRights(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	boxes, err := e.client("alice@example.org").Mailboxes(ctx)
	if err != nil || len(boxes) != 3 {
		t.Fatalf("%+v %v", boxes, err)
	}
	if !boxes[0].Own || boxes[0].Address != "alice@example.org" || !slices.Contains(boxes[0].SendAs, "sales@example.org") {
		t.Fatalf("own %+v", boxes[0])
	}
	if boxes[1].Address != "carol@example.org" || boxes[1].Shared || !slices.Equal(boxes[1].Rights, []string{"read", "manage"}) {
		t.Fatalf("carol %+v", boxes[1])
	}
	if boxes[2].Address != "team@example.org" || !boxes[2].Shared || !slices.Contains(boxes[2].SendAs, "team@example.org") {
		t.Fatalf("team %+v", boxes[2])
	}
	// Reachable hides other mailboxes, never the own.
	c := New(e.srv, e.client("alice@example.org").g, Options{Reachable: func(m *config.Mailbox) bool { return m.Address != "team@example.org" }})
	boxes, _ = c.Mailboxes(ctx)
	if len(boxes) != 2 {
		t.Fatalf("reachable %+v", boxes)
	}
	if _, err := c.Folders(ctx, "team@example.org"); err != ErrNotFound {
		t.Fatalf("hidden mailbox: %v", err)
	}
	// A mailbox without a grant answers like one that does not exist.
	if _, err := e.client("bob@example.org").Folders(ctx, "alice@example.org"); err != ErrNotFound {
		t.Fatalf("alice for bob: %v", err)
	}
	if _, err := e.client("bob@example.org").Folders(ctx, "nobody@example.org"); err != ErrNotFound {
		t.Fatalf("unknown: %v", err)
	}
}

func TestIDs(t *testing.T) {
	id := ID{Mailbox: "a/b@example.org", Folder: "Projects/2026", UIDValidity: 7, UID: 42}
	got, err := ParseID(id.String())
	if err != nil || got != id {
		t.Fatalf("%v %v", got, err)
	}
	for _, bad := range []string{"", "x", "a@b/Zm9v/1", "a@b/!!/1/2", "a@b/Zm9v/1/0", "a@b/Zm9v/x/2", "/Zm9v/1/2"} {
		if _, err := ParseID(bad); err == nil {
			t.Fatalf("%q parsed", bad)
		}
	}
	// A folder deleted and created again makes old ids stale.
	e := newEnv(t)
	ctx := context.Background()
	c := e.client("alice@example.org")
	if err := c.CreateFolder(ctx, "", "Old"); err != nil {
		t.Fatal(err)
	}
	old := e.deliver(idAlice, "alice@example.org", "Old", plain("x@example.net", "hello", "body"))
	if _, err := c.Message(ctx, old, false); err != nil {
		t.Fatal(err)
	}
	if err := c.DeleteFolder(ctx, "", "Old"); err != nil {
		t.Fatal(err)
	}
	c.CreateFolder(ctx, "", "Old")
	e.deliver(idAlice, "alice@example.org", "Old", plain("x@example.net", "other", "body"))
	if _, err := c.Message(ctx, old, false); err != ErrNotFound {
		t.Fatalf("stale id: %v", err)
	}
}

func TestSearch(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	c := e.client("alice@example.org")
	e.deliver(idAlice, "alice@example.org", "INBOX", plain("Ann <ann@example.net>", "invoice march", "please pay"), storage.FlagSeen)
	e.deliver(idAlice, "alice@example.org", "INBOX", plain("bob@example.net", "lunch", "pizza at noon"))
	e.deliver(idAlice, "alice@example.org", "Archive", plain("ann@example.net", "old invoice", "paid already"))
	att := "From: ann@example.net\r\nSubject: with file\r\nMIME-Version: 1.0\r\nContent-Type: multipart/mixed; boundary=b\r\n\r\n" +
		"--b\r\nContent-Type: text/plain\r\n\r\nsee attached\r\n--b\r\nContent-Type: application/pdf\r\nContent-Disposition: attachment; filename=\"a.pdf\"\r\nContent-Transfer-Encoding: base64\r\n\r\nJVBERg==\r\n--b--\r\n"
	e.deliver(idAlice, "alice@example.org", "INBOX", att)

	subjects := func(p Page) []string {
		var out []string
		for _, m := range p.Messages {
			out = append(out, m.Subject)
		}
		slices.Sort(out)
		return out
	}
	cases := []struct {
		q    Query
		want []string
	}{
		{Query{From: "ANN"}, []string{"invoice march", "old invoice", "with file"}},
		{Query{From: "ann", Folder: "INBOX"}, []string{"invoice march", "with file"}},
		{Query{Subject: "invoice"}, []string{"invoice march", "old invoice"}},
		{Query{Text: "pizza"}, []string{"lunch"}},
		{Query{Unread: true, Folder: "INBOX"}, []string{"lunch", "with file"}},
		{Query{HasAttachment: true}, []string{"with file"}},
		{Query{To: "alice@"}, []string{"invoice march", "lunch", "old invoice"}},
	}
	for _, tc := range cases {
		p, err := c.Search(ctx, tc.q)
		if err != nil || !slices.Equal(subjects(p), tc.want) || p.Cursor != "" {
			t.Fatalf("%+v: %v %v %q", tc.q, subjects(p), err, p.Cursor)
		}
	}
	// Pages with a cursor.
	p, err := c.Search(ctx, Query{Limit: 3})
	if err != nil || len(p.Messages) != 3 || p.Cursor == "" {
		t.Fatalf("page 1: %+v %v", p, err)
	}
	p2, err := c.Search(ctx, Query{Limit: 3, Cursor: p.Cursor})
	if err != nil || len(p2.Messages) != 1 || p2.Cursor != "" {
		t.Fatalf("page 2: %+v %v", p2, err)
	}
	if _, err := c.Search(ctx, Query{Cursor: "%%%"}); err == nil {
		t.Fatal("bad cursor accepted")
	}
	// Summaries carry snippet and flags.
	p, _ = c.Search(ctx, Query{Subject: "lunch"})
	if s := p.Messages[0]; !s.Unread || s.Snippet != "pizza at noon" || len(s.From) != 1 || s.From[0].Email != "bob@example.net" {
		t.Fatalf("summary %+v", s)
	}
	// The cost cap stops a search and the cursor goes on: with a budget of
	// one byte every call looks at one message.
	small := New(e.srv, c.g, Options{SearchBytes: 1})
	var found []string
	cur := ""
	for i := 0; i < 10; i++ {
		p, err := small.Search(ctx, Query{Text: "invoice", Cursor: cur})
		if err != nil {
			t.Fatal(err)
		}
		found = append(found, subjects(p)...)
		if p.Cursor == "" {
			break
		}
		if !p.Stopped {
			t.Fatalf("not stopped: %+v", p)
		}
		cur = p.Cursor
	}
	slices.Sort(found)
	if !slices.Equal(found, []string{"invoice march", "old invoice"}) {
		t.Fatalf("capped search found %v", found)
	}
}

func TestMessageAndAttachment(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	c := e.client("alice@example.org")
	msg := "From: ann@example.net\r\nTo: alice@example.org\r\nSubject: =?utf-8?q?Gr=C3=BC=C3=9Fe?=\r\nMessage-ID: <m1@example.net>\r\n" +
		"References: <r0@example.net>\r\nMIME-Version: 1.0\r\nContent-Type: multipart/mixed; boundary=b\r\n\r\n" +
		"--b\r\nContent-Type: text/html; charset=utf-8\r\n\r\n<html><head><style>p{}</style></head><body><p>Hello <b>there</b></p><a href=\"https://example.com/x\">link</a><script>evil()</script></body></html>\r\n" +
		"--b\r\nContent-Type: text/plain; name=\"notes.txt\"\r\nContent-Disposition: attachment; filename=\"../../notes.txt\"\r\n\r\nsome notes\r\n--b--\r\n"
	id := e.deliver(idAlice, "alice@example.org", "INBOX", msg)
	m, err := c.Message(ctx, id, false)
	if err != nil {
		t.Fatal(err)
	}
	if m.Subject != "Grüße" || !m.FromHTML || !strings.Contains(m.Text, "Hello there") || !strings.Contains(m.Text, "(https://example.com/x)") ||
		strings.Contains(m.Text, "evil") || m.MessageID != "m1@example.net" || !slices.Equal(m.References, []string{"r0@example.net"}) {
		t.Fatalf("message %+v", m)
	}
	if len(m.Attachments) != 1 || m.Attachments[0].Filename != "notes.txt" || m.Attachments[0].Index != 1 || !m.Unread {
		t.Fatalf("attachments %+v", m.Attachments)
	}
	a, err := c.Attachment(ctx, id, 1)
	if err != nil || string(a.Data) != "some notes" || a.ContentType != "text/plain" {
		t.Fatalf("attachment %+v %v", a, err)
	}
	if _, err := c.Attachment(ctx, id, 2); err != ErrNotFound {
		t.Fatalf("missing attachment: %v", err)
	}
	// Reading marks read only when asked.
	if m, _ := c.Message(ctx, id, true); m.Unread {
		t.Fatal("not marked read")
	}
	if m, _ := c.Message(ctx, id, false); m.Unread {
		t.Fatal("read state lost")
	}
	// Long text is cut with a note.
	long := e.deliver(idAlice, "alice@example.org", "INBOX", plain("x@example.net", "long", strings.Repeat("a", MaxTextBytes+10)))
	if m, _ := c.Message(ctx, long, false); !m.TextCut || len(m.Text) != MaxTextBytes {
		t.Fatalf("cut %v %d", m.TextCut, len(m.Text))
	}
}

// In a shared mailbox each reader has its own read state; a reader with
// read only may set it but change nothing else.
func TestSharedMailbox(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	alice, bob := e.client("alice@example.org"), e.client("bob@example.org")
	id := e.deliver(idTeam, "team@example.org", "INBOX", plain("x@example.net", "team mail", "hi team"))
	if _, err := bob.Message(ctx, id, true); err != nil {
		t.Fatal(err)
	}
	if m, _ := bob.Message(ctx, id, false); m.Unread {
		t.Fatal("bob's read state not kept")
	}
	if m, _ := alice.Message(ctx, id, false); !m.Unread {
		t.Fatal("bob's read state shown to alice")
	}
	f, _ := alice.Folders(ctx, "team@example.org")
	if f[0].Name != "INBOX" || f[0].Unread != 1 || f[0].Total != 1 {
		t.Fatalf("alice's folders %+v", f[0])
	}
	no := false
	if _, err := bob.SetFlags(ctx, []string{id}, FlagChange{Read: &no}); err != nil {
		t.Fatalf("bob's own read state: %v", err)
	}
	yes := true
	if _, err := bob.SetFlags(ctx, []string{id}, FlagChange{Flagged: &yes}); err != ErrForbidden {
		t.Fatalf("bob flags: %v", err)
	}
	if _, err := bob.Delete(ctx, []string{id}, false); err != ErrForbidden {
		t.Fatalf("bob deletes: %v", err)
	}
	if _, err := bob.Move(ctx, []string{id}, "", "INBOX"); err != ErrForbidden {
		t.Fatalf("bob moves out: %v", err)
	}
	if err := bob.CreateFolder(ctx, "team@example.org", "X"); err != ErrForbidden {
		t.Fatalf("bob creates: %v", err)
	}
	// Copying out needs read only.
	res, err := bob.Copy(ctx, []string{id}, "", "INBOX")
	if err != nil || len(res.Done) != 1 {
		t.Fatalf("bob copies out: %+v %v", res, err)
	}
	if m, err := bob.Message(ctx, res.Moved[id], false); err != nil || m.Subject != "team mail" {
		t.Fatalf("copy %+v %v", m, err)
	}
	// alice may write: flag, move across into her own mailbox.
	if _, err := alice.SetFlags(ctx, []string{id}, FlagChange{Flagged: &yes}); err != nil {
		t.Fatal(err)
	}
	res, err = alice.Move(ctx, []string{id}, "", "Archive")
	if err != nil || len(res.Done) != 1 || !strings.HasPrefix(res.Moved[id], "alice@example.org/") {
		t.Fatalf("alice moves %+v %v", res, err)
	}
	if _, err := alice.Message(ctx, id, false); err != ErrNotFound {
		t.Fatalf("moved message still there: %v", err)
	}
	// The out-of-office of a mailbox needs manage: carol's yes, team's no.
	if _, err := alice.OutOfOfficeOf(ctx, "team@example.org"); err != ErrNotManage {
		t.Fatalf("team out-of-office: %v", err)
	}
}

func TestOrganise(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	c := e.client("alice@example.org")
	a := e.deliver(idAlice, "alice@example.org", "INBOX", plain("x@example.net", "one", "1"))
	b := e.deliver(idAlice, "alice@example.org", "INBOX", plain("x@example.net", "two", "2"))
	yes := true
	res, err := c.SetFlags(ctx, []string{a, b, "alice@example.org/SU5CT1g/1/999"}, FlagChange{Flagged: &yes, AddKeywords: []string{"$Work"}})
	if err != nil || len(res.Done) != 2 || len(res.NotFound) != 1 || !slices.Contains(res.Flags[a], "$Work") {
		t.Fatalf("flags %+v %v", res, err)
	}
	if _, err := c.SetFlags(ctx, []string{a}, FlagChange{AddKeywords: []string{`\Deleted`}}); err == nil {
		t.Fatal("system flag as keyword")
	}
	ids := make([]string, MaxIDs+1)
	for i := range ids {
		ids[i] = a
	}
	if _, err := c.SetFlags(ctx, ids, FlagChange{Flagged: &yes}); err == nil {
		t.Fatal("too many ids")
	}
	// Delete moves to Trash, deleting from Trash removes for good.
	res, err = c.Delete(ctx, []string{a}, false)
	if err != nil || !strings.Contains(res.Moved[a], "/"+FolderID("Trash")+"/") {
		t.Fatalf("delete %+v %v", res, err)
	}
	if _, err := c.Delete(ctx, []string{res.Moved[a]}, false); err != nil {
		t.Fatal(err)
	}
	if p, _ := c.Search(ctx, Query{Folder: "Trash"}); len(p.Messages) != 0 {
		t.Fatalf("trash %+v", p)
	}
	if res, err := c.Delete(ctx, []string{b}, true); err != nil || len(res.Done) != 1 {
		t.Fatalf("permanent %+v %v", res, err)
	}
	// Folders as IMAP, own names under Shared/ kept for shared mailboxes.
	if err := c.CreateFolder(ctx, "", "Projects/2026"); err != nil {
		t.Fatal(err)
	}
	if err := c.CreateFolder(ctx, "", "Projects/2026"); err != ErrExists {
		t.Fatalf("twice: %v", err)
	}
	if err := c.CreateFolder(ctx, "", "Shared/x@example.org/y"); err == nil {
		t.Fatal("reserved name created")
	}
	if err := c.RenameFolder(ctx, "", "Projects", "Shared/a@b.org"); err == nil {
		t.Fatal("renamed into reserved name")
	}
	if err := c.RenameFolder(ctx, "", "Projects/2026", "Done"); err != nil {
		t.Fatal(err)
	}
	if err := c.DeleteFolder(ctx, "", "INBOX"); err == nil {
		t.Fatal("INBOX deleted")
	}
	if err := c.DeleteFolder(ctx, "", "Done"); err != nil {
		t.Fatal(err)
	}
}

func TestDrafts(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	c := e.client("alice@example.org")
	id, err := c.SaveDraft(ctx, "", Draft{To: []string{"Bob <bob@example.org>"}, Subject: "plan\r\nBcc: evil@example.net", Text: "first"}, "")
	if err != nil {
		t.Fatal(err)
	}
	m, err := c.Message(ctx, id, false)
	if err != nil || m.Subject != "plan Bcc: evil@example.net" || len(m.Bcc) != 0 || !m.Draft || m.Text != "first" ||
		m.From[0].Email != "alice@example.org" {
		t.Fatalf("draft %+v %v", m, err)
	}
	id2, err := c.SaveDraft(ctx, "", Draft{To: []string{"bob@example.org"}, Subject: "plan", Text: "second", From: "sales@example.org"}, id)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Message(ctx, id, false); err != ErrNotFound {
		t.Fatalf("replaced draft still there: %v", err)
	}
	if m, _ := c.Message(ctx, id2, false); m.From[0].Email != "sales@example.org" {
		t.Fatalf("from %+v", m.From)
	}
	if _, err := c.SaveDraft(ctx, "", Draft{From: "bob@example.org"}, ""); err == nil {
		t.Fatal("draft as someone else")
	}
	if _, err := c.SaveDraft(ctx, "", Draft{To: []string{"not an address"}}, ""); err == nil {
		t.Fatal("bad address accepted")
	}
	// In the shared mailbox the draft is from the team (alice may send as it).
	tid, err := c.SaveDraft(ctx, "team@example.org", Draft{Subject: "team draft"}, "")
	if err != nil {
		t.Fatal(err)
	}
	if m, _ := c.Message(ctx, tid, false); m.From[0].Email != "team@example.org" {
		t.Fatalf("team draft from %+v", m.From)
	}
	inbox := e.deliver(idAlice, "alice@example.org", "INBOX", plain("x@example.net", "x", "y"))
	if err := c.DeleteDraft(ctx, inbox); err == nil {
		t.Fatal("deleted a non-draft as draft")
	}
	if err := c.DeleteDraft(ctx, id2); err != nil {
		t.Fatal(err)
	}
	if _, err := e.client("bob@example.org").SaveDraft(ctx, "team@example.org", Draft{}, ""); err != ErrForbidden {
		t.Fatalf("bob drafts in team: %v", err)
	}
}

func TestOutOfOffice(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	c := e.client("alice@example.org")
	o, err := c.SetOutOfOffice(ctx, "", OutOfOffice{Enabled: true, Subject: "Away", Text: "Back on Monday."})
	if err != nil || !o.Enabled || !o.On || o.Text != "Back on Monday." {
		t.Fatalf("%+v %v", o, err)
	}
	if o, err := c.OutOfOfficeOf(ctx, ""); err != nil || !o.Enabled || o.HandWritten {
		t.Fatalf("%+v %v", o, err)
	}
	if _, err := c.SetOutOfOffice(ctx, "", OutOfOffice{Enabled: true}); err == nil {
		t.Fatal("empty reply accepted")
	}
	// For carol (manage right), recorded as set by alice.
	if _, err := c.SetOutOfOffice(ctx, "carol@example.org", OutOfOffice{Enabled: true, Text: "Carol is away."}); err != nil {
		t.Fatal(err)
	}
	mr, _ := e.srv.MailRules(ctx, idCarol)
	if mr.OutOfOffice.SetBy != "alice@example.org" {
		t.Fatalf("set by %q", mr.OutOfOffice.SetBy)
	}
	if _, err := e.client("bob@example.org").OutOfOfficeOf(ctx, "carol@example.org"); err != ErrNotFound {
		t.Fatalf("bob: %v", err)
	}
}

func TestThread(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	c := e.client("alice@example.org")
	mk := func(id, refs, subject string, day int) string {
		return fmt.Sprintf("From: x@example.net\r\nSubject: %s\r\nMessage-ID: <%s>\r\nReferences: %s\r\nIn-Reply-To: %s\r\nDate: Mon, %02d Jan 2026 10:00:00 +0000\r\n\r\nbody\r\n",
			subject, id, refs, refs, day)
	}
	e.deliver(idAlice, "alice@example.org", "INBOX", mk("a@x", "", "start", 1))
	e.deliver(idAlice, "alice@example.org", "Sent", mk("b@x", "<a@x>", "re start", 2))
	last := e.deliver(idAlice, "alice@example.org", "INBOX", mk("c@x", "<b@x>", "re re start", 3))
	e.deliver(idAlice, "alice@example.org", "INBOX", mk("z@x", "", "other", 4))
	msgs, stopped, err := c.Thread(ctx, last)
	if err != nil || stopped || len(msgs) != 3 || msgs[0].Subject != "start" || msgs[2].Subject != "re re start" {
		var s []string
		for _, m := range msgs {
			s = append(s, m.Subject)
		}
		t.Fatalf("%v %v %v", s, stopped, err)
	}
}
