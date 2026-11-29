package mcpd

import (
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

// A JSON-RPC batch would run many tool calls under one request's limits:
// it is refused before anything runs, also with white space in front.
func TestBatchRefused(t *testing.T) {
	e := newEnv(t)
	token := e.tokens["alice@example.org"]
	call := `{"jsonrpc":"2.0","id":%d,"method":"tools/call","params":{"name":"search_messages","arguments":{}}}`
	var parts []string
	for i := 0; i < 30; i++ {
		parts = append(parts, strings.Replace(call, "%d", "1"+strings.Repeat("0", i%3), 1))
	}
	for _, body := range []string{"[" + strings.Join(parts, ",") + "]", " \r\n\t[" + parts[0] + "]"} {
		req, _ := http.NewRequest("POST", e.http.URL+Path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		req.Header.Set("MCP-Protocol-Version", "2025-03-26")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusBadRequest || !strings.Contains(string(b), "batches") {
			t.Fatalf("batch: %d %s", resp.StatusCode, b)
		}
	}
	// A single request with white space in front still works (the peeked
	// bytes are put back).
	if code, _ := e.post("Bearer " + token); code != http.StatusOK {
		t.Fatalf("single request: %d", code)
	}
}

func TestToolSlotsAndTargetCounts(t *testing.T) {
	l := newLimiter(func() time.Time { return time.Unix(1_800_000_000, 0) })
	var rel []func()
	for i := 0; i < Concurrent; i++ {
		r, ok := l.toolSlot("box")
		if !ok {
			t.Fatal("refused below the limit")
		}
		rel = append(rel, r)
	}
	if _, ok := l.toolSlot("box"); ok {
		t.Fatal("over the tool limit")
	}
	if r, ok := l.toolSlot("other"); !ok {
		t.Fatal("other mailbox refused")
	} else {
		r()
	}
	rel[0]()
	rel[0]()
	if _, ok := l.toolSlot("box"); !ok {
		t.Fatal("slot not given back")
	}
	// Requests reaching another mailbox count against it, up to its limit,
	// together with requests signed in to it.
	for i := 0; i < MailboxLimit-1; i++ {
		if !l.count("team") {
			t.Fatalf("refused at %d", i)
		}
	}
	r, _, ok := l.acquire("team/x", "team")
	if !ok {
		t.Fatal("own request refused")
	}
	r()
	if l.count("team") {
		t.Fatal("over the mailbox limit")
	}
	if _, _, ok := l.acquire("team/x", "team"); ok {
		t.Fatal("signed-in request over the limit")
	}
}
