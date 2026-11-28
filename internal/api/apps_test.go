package api

import (
	"strings"
	"testing"
)

// Without an app service the status says so; only administrators see it.
func TestAppStatusRoute(t *testing.T) {
	e := newEnv(t)
	rec := e.as("GET", "/api/apps/status", "")
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"reason":"not_configured"`) || !strings.Contains(rec.Body.String(), `"available":false`) {
		t.Fatalf("status: %d %s", rec.Code, rec.Body)
	}
	if rec := e.do(req{method: "GET", path: "/api/apps/status"}); rec.Code != 401 {
		t.Errorf("without a session: %d", rec.Code)
	}
}
