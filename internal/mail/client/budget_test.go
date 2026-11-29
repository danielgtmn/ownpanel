package client

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	gomessage "github.com/emersion/go-message"

	"github.com/danielgtmn/ownpanel/internal/mail/msgtext"
)

// A conversation lookup reads headers only: large bodies of other messages
// do not use up its budget.
func TestThreadReadsHeadersOnly(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	body := strings.Repeat("x", 200<<10)
	for i := 0; i < 20; i++ {
		e.deliver(idAlice, "alice@example.org", "INBOX", plain("x@example.net", fmt.Sprintf("other %d", i), body))
	}
	e.deliver(idAlice, "alice@example.org", "INBOX", "From: a@x\r\nSubject: start\r\nMessage-ID: <t1@x>\r\nDate: Mon, 05 Jan 2026 10:00:00 +0000\r\n\r\n"+body+"\r\n")
	last := e.deliver(idAlice, "alice@example.org", "INBOX", "From: b@x\r\nSubject: re\r\nMessage-ID: <t2@x>\r\nIn-Reply-To: <t1@x>\r\nDate: Tue, 06 Jan 2026 10:00:00 +0000\r\n\r\nok\r\n")
	// Reading the bodies would need 4 MB; the headers fit in 1 MB easily.
	c := New(e.srv, e.client("alice@example.org").g, Options{SearchBytes: 1 << 20})
	msgs, stopped, err := c.Thread(ctx, last)
	if err != nil || stopped || len(msgs) != 2 || msgs[0].Subject != "start" {
		t.Fatalf("%d %v %v", len(msgs), stopped, err)
	}
	// The summaries of the messages found still have their snippet.
	if msgs[0].Snippet == "" {
		t.Fatal("no snippet")
	}
	// Only the header is parsed.
	p := parse(strings.NewReader("Subject: s\r\nMessage-ID: <m@x>\r\n\r\nbody text\r\n"), parseOptions{skipBody: true, textLimit: snippetBytes})
	if !p.headerOK || p.text != "" || len(p.atts) != 0 {
		t.Fatalf("header only: %+v", p)
	}
}

// With no time at all, a search still looks at one message per call, so
// the cursor always moves on and the search ends.
func TestSearchAlwaysProgresses(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	for i := 0; i < 3; i++ {
		e.deliver(idAlice, "alice@example.org", "INBOX", plain("x@example.net", fmt.Sprintf("m%d", i), "find me"))
	}
	c := New(e.srv, e.client("alice@example.org").g, Options{SearchTime: time.Nanosecond})
	found, cur := 0, ""
	for i := 0; i < 10; i++ {
		p, err := c.Search(ctx, Query{Text: "find", Cursor: cur})
		if err != nil {
			t.Fatal(err)
		}
		found += len(p.Messages)
		if p.Cursor == "" {
			break
		}
		cur = p.Cursor
	}
	if found != 3 {
		t.Fatalf("found %d", found)
	}
}

// Text search streams: a word across the border of two chunks is found,
// without case, and sizes of searched text attachments are right.
func TestStreamingMatch(t *testing.T) {
	head := "Subject: s\r\nMIME-Version: 1.0\r\nContent-Type: multipart/mixed; boundary=b\r\n\r\n--b\r\nContent-Type: text/plain\r\n\r\n"
	text := strings.Repeat("a", readChunk-3) + "NeedLE" + strings.Repeat("b", 1000)
	att := "\r\n--b\r\nContent-Type: text/plain\r\nContent-Disposition: attachment; filename=n.txt\r\n\r\n" + strings.Repeat("c", 3*readChunk) + "\r\n--b--\r\n"
	msg := head + text + att
	p := parse(strings.NewReader(msg), parseOptions{textLimit: snippetBytes, pattern: "needle"})
	if !p.matched || len(p.text) != snippetBytes || !p.textCut {
		t.Fatalf("matched %v, text %d, cut %v", p.matched, len(p.text), p.textCut)
	}
	if len(p.atts) != 1 || p.atts[0].Size != 3*readChunk {
		t.Fatalf("attachment %+v", p.atts)
	}
	if p := parse(strings.NewReader(msg), parseOptions{textLimit: snippetBytes, pattern: "needles"}); p.matched {
		t.Fatal("matched a word that is not there")
	}
	p = parse(strings.NewReader(head+strings.Repeat("a", 3*readChunk)+"\r\n--b\r\nContent-Type: text/plain; name=x.txt\r\n\r\n"+strings.Repeat("d", readChunk-2)+"SeCrEt\r\n--b--\r\n"),
		parseOptions{textLimit: snippetBytes, pattern: "secret"})
	if !p.matched {
		t.Fatal("not found in an attachment across chunks")
	}
}

// For a snippet only the start of a large HTML part is turned into text.
func TestHTMLCappedForSnippets(t *testing.T) {
	src := "Content-Type: text/html\r\n\r\n<p>" + strings.Repeat("word ", 1<<20/5) + "</p>"
	h, body, err := msgtext.ReadHeader(strings.NewReader(src))
	if err != nil {
		t.Fatal(err)
	}
	ent, _ := gomessage.New(gomessage.Header{Header: h}, body)
	w := &walker{p: &parsed{}, o: parseOptions{textLimit: snippetBytes}}
	w.walk(ent, 0)
	if !w.htmlSet || len(w.html) != snippetBytes*htmlPerText || !w.htmlCut {
		t.Fatalf("html read %d, cut %v", len(w.html), w.htmlCut)
	}
	p := parse(strings.NewReader(src), parseOptions{textLimit: snippetBytes})
	if !p.fromHTML || len(p.text) > snippetBytes || !strings.HasPrefix(p.text, "word word") {
		t.Fatalf("text %d %q", len(p.text), p.text[:min(20, len(p.text))])
	}
}
