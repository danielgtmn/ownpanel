package submission

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/emersion/go-msgauth/dkim"

	"github.com/danielgtmn/ownpanel/internal/mail/auth"
	"github.com/danielgtmn/ownpanel/internal/mail/config"
	"github.com/danielgtmn/ownpanel/internal/mail/directory"
)

// The pipeline that senders other than SMTP use runs the same checks and
// steps as the SMTP session: these tests send the same things both ways.

func (e *env) pipeline() *Pipeline {
	return NewPipeline(PipelineOptions{
		Store: e.store, Directory: e.dir.Load, Limits: e.limits, Queue: e.q, Signer: auth.NewSigner(),
		FreeBytes: func() (int64, error) { return 10 << 30, nil }, Now: e.clock.Now,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
}

func (e *env) mailbox(id string) config.Mailbox {
	m, ok := e.dir.Load().MailboxByStorageID(id)
	if !ok {
		e.t.Fatalf("no mailbox %s", id)
	}
	return *m
}

var viaTest = Via{From: "[192.0.2.10]", With: "HTTPS (AI program)"}

func TestPipelineDelivers(t *testing.T) {
	e := start(t)
	p := e.pipeline()
	body := "From: Alice <alice@example.org>\nTo: team@example.org, friend@remote.test\nSubject: Hello\n\nLine one.\n"
	err := p.Send(context.Background(), e.mailbox(idAlice), Envelope{From: alice,
		To: []string{"team@example.org", bob, "friend@remote.test", "fwd@example.org"}}, strings.NewReader(body), viaTest)
	if err != nil {
		t.Fatal(err)
	}
	inA, inB := e.inbox(idAlice), e.inbox(idBob)
	if len(inA) != 1 || len(inB) != 1 {
		t.Fatalf("local %d %d", len(inA), len(inB))
	}
	for _, want := range []string{"Return-Path: <alice@example.org>\r\n", "Received: from [192.0.2.10] (authenticated)\r\n\tby mail.example.net (ownpanel) with HTTPS (AI program)",
		"Message-ID: <", "Date: ", "DKIM-Signature: ", "Line one.\r\n"} {
		if !strings.Contains(inB[0], want) {
			t.Errorf("local copy lacks %q:\n%s", want, inB[0])
		}
	}
	e.q.Flush()
	got := e.sink.Messages()
	if len(got) != 1 || len(got[0].To) != 1 || got[0].From != alice {
		t.Fatalf("sink %+v", got)
	}
	_, txt := dkimKey(t)
	v, err := dkim.VerifyWithOptions(strings.NewReader(string(got[0].Data)), &dkim.VerifyOptions{
		LookupTXT: func(domain string) ([]string, error) {
			if domain != "s1._domainkey.example.org" {
				return nil, fmt.Errorf("unexpected lookup %s", domain)
			}
			return []string{txt}, nil
		},
	})
	if err != nil || len(v) != 1 || v[0].Err != nil || v[0].Domain != "example.org" {
		t.Fatalf("signature: %v %+v", err, v)
	}
}

func TestPipelineRefusesLikeSMTP(t *testing.T) {
	e := start(t)
	p := e.pipeline()
	ctx := context.Background()
	viaPipe := func(from string, to []string, msg string) error {
		return p.Send(ctx, e.mailbox(idAlice), Envelope{From: from, To: to}, strings.NewReader(msg), viaTest)
	}
	cases := []struct {
		name string
		from string
		to   []string
		msg  string
		want error
	}{
		{"envelope of another mailbox", bob, []string{bob}, message(bob, bob, "x"), errSenderDenied},
		{"header of another mailbox", alice, []string{bob}, message(bob, bob, "x"), errFromDenied},
		{"unknown local recipient", alice, []string{"nobody@other.test"}, message(alice, "x", "x"), errUnknownRcpt},
		{"bad recipient", alice, []string{"not an address"}, message(alice, "x", "x"), errBadRcpt},
		{"no recipients", alice, nil, message(alice, "x", "x"), errNoRecipients},
		{"too many recipients", alice, []string{"a@remote.test", "b@remote.test", "c@remote.test", "d@remote.test", "e@remote.test", "f@remote.test"},
			message(alice, "x", "x"), errTooManyRcpts},
		{"too large", alice, []string{bob}, message(alice, bob, "x") + strings.Repeat("a", 100001), ErrMessageTooLarge},
		{"no From", alice, []string{bob}, "Subject: x\r\n\r\nx\r\n", errNoFrom},
	}
	for _, c := range cases {
		if err := viaPipe(c.from, c.to, c.msg); !errors.Is(err, c.want) {
			t.Errorf("%s: %v, want %v", c.name, err, c.want)
		}
	}
	if n := len(e.inbox(idBob)); n != 0 {
		t.Fatalf("refused messages delivered: %d", n)
	}

	// The hourly limit counts SMTP and the pipeline together.
	cfg := testConfig(t)
	cfg.Mailboxes[0].SendPerHour = 1
	e.dir.Store(directory.New(cfg))
	c := e.client(alice)
	if err := send(c, alice, []string{bob}, message(alice, bob, "smtp")); err != nil {
		t.Fatal(err)
	}
	if err := viaPipe(alice, []string{bob}, message(alice, bob, "pipeline")); !errors.Is(err, errRateLimited) {
		t.Fatalf("over the limit: %v", err)
	}
	// A blocked mailbox sends nothing.
	if err := e.store.SetBlocked(ctx, idAlice, "test"); err != nil {
		t.Fatal(err)
	}
	e.clock.Add(2 * time.Hour)
	if err := viaPipe(alice, []string{bob}, message(alice, bob, "blocked")); !errors.Is(err, errBlocked) {
		t.Fatalf("blocked: %v", err)
	}
	// A mailbox that is gone, or made shared, cannot send.
	gone := e.mailbox(idAlice)
	gone.StorageID = idBob + "x"
	if err := p.Send(ctx, gone, Envelope{From: alice, To: []string{bob}}, strings.NewReader(message(alice, bob, "x")), viaTest); !errors.Is(err, errSignInGone) {
		t.Fatalf("gone: %v", err)
	}
}

func TestPipelineSharedMailbox(t *testing.T) {
	e := start(t)
	cfg := testConfig(t)
	idShared := "c" + idAlice[1:]
	cfg.Mailboxes = append(cfg.Mailboxes, config.Mailbox{StorageID: idShared, Address: "office@example.org", Kind: config.KindShared,
		KeepSentCopy: true, Grants: []config.Grant{{StorageID: idAlice, Rights: []string{config.RightSendOnBehalf}}}})
	cfg.Aliases = append(cfg.Aliases, config.Alias{Address: "staff@example.org", Targets: []string{bob}, SenderPolicy: config.SenderMembers})
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	e.dir.Store(directory.New(cfg))
	p := e.pipeline()
	ctx := context.Background()
	viaPipe := func(from string, to []string, msg string) error {
		return p.Send(ctx, e.mailbox(idAlice), Envelope{From: from, To: to}, strings.NewReader(msg), viaTest)
	}
	// On behalf needs a Sender header with the own address.
	if err := viaPipe("office@example.org", []string{bob}, message("office@example.org", bob, "x")); !errors.Is(err, errOnBehalf) {
		t.Fatalf("on behalf without Sender: %v", err)
	}
	msg := "From: office@example.org\r\nSender: alice@example.org\r\nTo: bob@example.org\r\nSubject: on behalf\r\n\r\nHi.\r\n"
	if err := viaPipe("office@example.org", []string{bob}, msg); err != nil {
		t.Fatal(err)
	}
	// The shared mailbox keeps a copy in its Sent folder.
	_, sent, err := e.store.Select(ctx, idShared, "Sent")
	if err != nil || len(sent) != 1 {
		t.Fatalf("sent copy: %v %d", err, len(sent))
	}
	// A group taking mail from its members only refuses others.
	if err := viaPipe(alice, []string{"staff@example.org"}, message(alice, "staff@example.org", "x")); !errors.Is(err, errGroupDenied) {
		t.Fatalf("group: %v", err)
	}
}
