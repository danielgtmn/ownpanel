package api

import (
	"context"
	"strings"
	"testing"

	"github.com/danielgtmn/ownpanel/internal/store"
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
		{"DELETE", "/api/databases/none/links/shop?stop_app=true", ""},
		{"POST", "/api/databases/none/links", `{"site":"shop","replace":"old-db"}`},
		{"GET", "/api/sites/none/databases", ""},
		{"POST", "/api/databases/none/password", ""},
		{"PUT", "/api/databases/none/limits", `{"memory_mb":256}`},
		{"GET", "/api/databases/none/backups", ""},
		{"POST", "/api/databases/none/restore", `{"target":"x","backup":"y"}`},
		{"PUT", "/api/databases/none/public", `{"enabled":true,"allow":["203.0.113.0/24"]}`},
		{"GET", "/api/databases/none/ca.pem", ""},
	} {
		if rec := e.as(c.method, c.path, c.body); rec.Code != 404 {
			t.Errorf("%s %s: %d %s", c.method, c.path, rec.Code, rec.Body)
		}
	}
	if rec := e.do(req{method: "GET", path: "/api/databases"}); rec.Code != 401 {
		t.Errorf("anonymous: %d", rec.Code)
	}
}

// A site's databases, and deleting it with them.
func TestSiteDatabasesRoutes(t *testing.T) {
	e := newEnv(t)
	if rec := e.as("PUT", "/api/sites/blog", `{"domains":[]}`); rec.Code != 200 {
		t.Fatalf("site: %d %s", rec.Code, rec.Body)
	}
	if rec := e.as("GET", "/api/sites/blog/databases", ""); rec.Code != 200 || !strings.Contains(rec.Body.String(), `"databases":[]`) {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if rec := e.as("DELETE", "/api/sites/blog?database=pg", ""); rec.Code != 400 {
		t.Errorf("without delete_data: %d %s", rec.Code, rec.Body)
	}
	if rec := e.as("DELETE", "/api/sites/blog?database=pg&delete_data=true", ""); rec.Code != 404 {
		t.Errorf("not linked: %d %s", rec.Code, rec.Body)
	}
	if rec := e.as("DELETE", "/api/sites/blog", ""); rec.Code != 204 && rec.Code != 502 {
		t.Errorf("delete: %d %s", rec.Code, rec.Body)
	}
}

func TestDatabaseCARoute(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	if _, err := e.st.CreateDatabase(ctx, store.Database{Name: "pg", Engine: "postgres", Major: "17", Version: "v17", State: store.DatabaseReady}); err != nil {
		t.Fatal(err)
	}
	if rec := e.as("GET", "/api/databases/pg/ca.pem", ""); rec.Code != 404 {
		t.Errorf("before any authority: %d %s", rec.Code, rec.Body)
	}
	const ca = "-----BEGIN CERTIFICATE-----\nAAAA\n-----END CERTIFICATE-----\n"
	if err := e.st.PutDatabaseCA(ctx, store.DatabaseCA{Cert: ca, Key: []byte("sealed")}); err != nil {
		t.Fatal(err)
	}
	rec := e.as("GET", "/api/databases/pg/ca.pem", "")
	if rec.Code != 200 || rec.Body.String() != ca || !strings.Contains(rec.Header().Get("Content-Disposition"), "ownpanel-ca.pem") ||
		rec.Header().Get("Content-Type") != "application/x-pem-file" {
		t.Errorf("%d %v %s", rec.Code, rec.Header(), rec.Body)
	}
	if strings.Contains(rec.Body.String(), "sealed") {
		t.Error("the key is served")
	}
	if rec := e.as("PUT", "/api/databases/pg/public", `{"enabled":true,"allow":["10.0.0.1/8"]}`); rec.Code != 400 {
		t.Errorf("bad network: %d %s", rec.Code, rec.Body)
	}
	if rec := e.do(req{method: "GET", path: "/api/databases/pg/ca.pem"}); rec.Code != 401 {
		t.Errorf("anonymous: %d", rec.Code)
	}
}
