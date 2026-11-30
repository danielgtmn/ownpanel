package api

import (
	"strings"
	"testing"
)

// The routes of databases answer as the panel decides: no app service
// here, so nothing can be created; unknown databases are not found.
func TestDatabaseRoutes(t *testing.T) {
	e := newEnv(t)
	rec := e.as("GET", "/api/databases", "")
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"databases":[]`) || !strings.Contains(rec.Body.String(), `"offered":false`) ||
		!strings.Contains(rec.Body.String(), `"name":"postgres"`) {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if rec := e.as("POST", "/api/databases", `{"name":"shop-db"}`); rec.Code != 502 {
		t.Errorf("create without apps: %d %s", rec.Code, rec.Body)
	}
	if rec := e.as("POST", "/api/databases", `{"name":"Bad Name"}`); rec.Code != 400 {
		t.Errorf("bad name: %d %s", rec.Code, rec.Body)
	}
	for _, c := range []struct{ method, path, body string }{
		{"GET", "/api/databases/none", ""},
		{"DELETE", "/api/databases/none?delete_data=true", ""},
		{"POST", "/api/databases/none/links", `{"site":"shop"}`},
		{"DELETE", "/api/databases/none/links/shop", ""},
		{"POST", "/api/databases/none/password", ""},
		{"PUT", "/api/databases/none/limits", `{"memory_mb":256}`},
		{"GET", "/api/databases/none/backups", ""},
		{"POST", "/api/databases/none/restore", `{"target":"x","backup":"y"}`},
	} {
		if rec := e.as(c.method, c.path, c.body); rec.Code != 404 {
			t.Errorf("%s %s: %d %s", c.method, c.path, rec.Code, rec.Body)
		}
	}
	if rec := e.do(req{method: "GET", path: "/api/databases"}); rec.Code != 401 {
		t.Errorf("anonymous: %d", rec.Code)
	}
}
