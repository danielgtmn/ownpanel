package web

import (
	"io"
	"net/http"
	"strings"
	"testing"
)

// /mcp has a body limit of its own (32 MB); everything else keeps 16 MB.
func TestMCPBodyLimit(t *testing.T) {
	read := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, err := io.Copy(io.Discard, r.Body); err != nil {
			w.WriteHeader(http.StatusRequestEntityTooLarge)
			return
		}
		w.WriteHeader(204)
	})
	h := Handler(Options{MCP: read, Account: read})
	if rec := do(h, "GET", "/mcp/x", nil, ""); rec.Code != 404 {
		t.Fatalf("below /mcp: %d", rec.Code)
	}
	mid := strings.Repeat("a", MaxBodyBytes+1)
	if rec := do(h, "POST", "/mcp", nil, mid); rec.Code != 204 {
		t.Fatalf("/mcp over 16 MB: %d", rec.Code)
	}
	if rec := do(h, "POST", "/account/api/x", nil, mid); rec.Code != 413 {
		t.Fatalf("account over 16 MB: %d", rec.Code)
	}
	if rec := do(h, "POST", "/mcp", nil, strings.Repeat("a", MaxMCPBodyBytes+1)); rec.Code != 413 {
		t.Fatalf("/mcp over 32 MB: %d", rec.Code)
	}
	if rec := do(Handler(Options{}), "POST", "/mcp", nil, ""); rec.Code != 404 {
		t.Fatalf("without MCP: %d", rec.Code)
	}
}
