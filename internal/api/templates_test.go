package api

import (
	"encoding/json"
	"strings"
	"testing"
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
	for _, path := range []string{"/api/templates", "/api/templates/umami/icon.svg"} {
		if rec := e.do(req{method: "GET", path: path}); rec.Code != 401 {
			t.Errorf("anonymous %s: %d", path, rec.Code)
		}
	}
}
