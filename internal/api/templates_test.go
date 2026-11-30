package api

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/danielgtmn/ownpanel/internal/panel"
	"github.com/danielgtmn/ownpanel/internal/store"
)

// The catalog is listed with icons; the icon is an image that can run
// nothing; installing answers as the panel decides (no app service here).
func TestTemplateRoutes(t *testing.T) {
	e := newEnv(t)
	rec := e.as("GET", "/api/templates", "")
	var list []struct {
		ID          string `json:"id"`
		IconURL     string `json:"icon_url"`
		Readme      string `json:"readme"`
		NeedsDomain bool   `json:"needs_domain"`
	}
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &list) != nil || len(list) < 2 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	var umami bool
	for _, tpl := range list {
		if tpl.ID == "umami" && tpl.IconURL == "/api/templates/umami/icon.svg" && tpl.Readme != "" {
			umami = true
		}
	}
	if !umami {
		t.Errorf("no umami: %s", rec.Body)
	}
	if rec := e.as("GET", "/api/templates/umami", ""); rec.Code != 200 || !strings.Contains(rec.Body.String(), `"image":"ghcr.io/umami-software/umami:`) {
		t.Errorf("one: %d %s", rec.Code, rec.Body)
	}
	rec = e.as("GET", "/api/templates/umami/icon.svg", "")
	h := rec.Header()
	if rec.Code != 200 || h.Get("Content-Type") != "image/svg+xml" || h.Get("Content-Security-Policy") != "default-src 'none'; style-src 'unsafe-inline'" ||
		h.Get("X-Content-Type-Options") != "nosniff" || !strings.HasPrefix(rec.Body.String(), "<svg") {
		t.Errorf("icon: %d %v %s", rec.Code, h, rec.Body)
	}
	for _, path := range []string{"/api/templates/none", "/api/templates/none/icon.svg"} {
		if rec := e.as("GET", path, ""); rec.Code != 404 {
			t.Errorf("%s: %d", path, rec.Code)
		}
	}
	if rec := e.as("POST", "/api/templates/none/install", `{"site":"x"}`); rec.Code != 404 {
		t.Errorf("install unknown: %d %s", rec.Code, rec.Body)
	}
	if rec := e.as("POST", "/api/templates/umami/install", `{"site":"Bad Name"}`); rec.Code != 400 {
		t.Errorf("bad name: %d %s", rec.Code, rec.Body)
	}
	if rec := e.as("POST", "/api/templates/umami/install", `{"site":"stats","domain":"stats.example.com"}`); rec.Code != 502 {
		t.Errorf("without apps: %d %s", rec.Code, rec.Body)
	}
	if rec := e.as("GET", "/api/sites/stats/install", ""); rec.Code != 404 {
		t.Errorf("no install: %d %s", rec.Code, rec.Body)
	}
	for _, path := range []string{"/api/templates", "/api/templates/umami/icon.svg", "/api/sites/stats/install"} {
		if rec := e.do(req{method: "GET", path: path}); rec.Code != 401 {
			t.Errorf("anonymous %s: %d", path, rec.Code)
		}
	}
}

// How far an install got, also once its site is gone: only for its owner
// (and administrators).
func TestTemplateInstallRoute(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	users, err := e.st.Users(ctx)
	if err != nil || len(users) != 1 {
		t.Fatalf("%+v %v", users, err)
	}
	if _, err := e.st.StartTemplateInstall(ctx, store.TemplateInstall{Site: "stats", Template: "umami", OwnerID: users[0].ID,
		Databases: []string{"stats-db"}, Step: "databases"}); err != nil {
		t.Fatal(err)
	}
	rec := e.as("GET", "/api/sites/stats/install", "")
	var got panel.TemplateInstallState
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &got) != nil || got.State != "installing" || got.Step != "databases" ||
		got.TemplateName != "Umami" || len(got.Databases) != 1 || got.Databases[0].Name != "stats-db" {
		t.Fatalf("installing: %d %s", rec.Code, rec.Body)
	}
	failed, msg := store.TemplateInstallFailed, "Umami could not be installed, so nothing of it was kept: no room"
	if _, err := e.st.UpdateTemplateInstall(ctx, "stats", store.TemplateInstallChange{State: &failed, Message: &msg}); err != nil {
		t.Fatal(err)
	}
	if rec := e.as("GET", "/api/sites/stats/install", ""); rec.Code != 200 || !strings.Contains(rec.Body.String(), `"message":"Umami could not be installed`) {
		t.Errorf("failed: %d %s", rec.Code, rec.Body)
	}
	if rec := e.as("POST", "/api/users", `{"name": "bob", "password": "bob-password-12", "role": "member"}`); rec.Code != 201 {
		t.Fatalf("user: %d %s", rec.Code, rec.Body)
	}
	bob := e.login("bob", "bob-password-12")
	if rec := e.do(req{method: "GET", path: "/api/sites/stats/install", cookie: bob}); rec.Code != 404 {
		t.Errorf("someone else: %d %s", rec.Code, rec.Body)
	}
}
