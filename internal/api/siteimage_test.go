package api

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/danielgtmn/ownpanel/internal/build/buildtest"
	"github.com/danielgtmn/ownpanel/internal/caddy"
	"github.com/danielgtmn/ownpanel/internal/deploy"
	"github.com/danielgtmn/ownpanel/internal/panel"
	"github.com/danielgtmn/ownpanel/internal/store"
)

// PUT /api/sites/{name}/image translates SetSiteImage (#238).
func TestSiteImageRoute(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "ownpanel.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	svc, err := panel.New(panel.Config{
		Store: st, Deploys: &deploy.Manager{Base: filepath.Join(dir, "sites")}, Web: nopWeb{},
		Caddy:         caddy.Options{AdminListen: "127.0.0.1:2019", TLSMode: caddy.TLSOff, HTTPPort: 8080, HTTPSPort: 8443},
		SetupCodeFile: filepath.Join(dir, "setup-code"), Builds: buildtest.Start(t).Client(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.EnsureSetupCode(context.Background()); err != nil {
		t.Fatal(err)
	}
	e := &env{t: t, h: (&Server{Panel: svc}).Handler(), svc: svc, st: st, code: filepath.Join(dir, "setup-code")}
	e.cookie = e.setup("root", "root-password-1")
	root, _ := st.UserByName(context.Background(), "root")
	if _, err := st.CreateAppSite(context.Background(), "shop", nil, root.ID, store.SiteApp{HealthPath: "/", HealthTimeoutSeconds: 60}, 0); err != nil {
		t.Fatal(err)
	}
	if rec := e.as("PUT", "/api/sites/shop/image", `{}`); rec.Code != 400 {
		t.Errorf("no image: %d %s", rec.Code, rec.Body)
	}
	if rec := e.as("PUT", "/api/sites/shop/image", `{"image":"localhost/app"}`); rec.Code != 400 {
		t.Errorf("bad image: %d %s", rec.Code, rec.Body)
	}
	rec := e.as("PUT", "/api/sites/shop/image", `{"image":"ghcr.io/acme/app:1.2"}`)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"image":"ghcr.io/acme/app:1.2"`) {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	// A build of it waits for the runner.
	rec = e.as("GET", "/api/sites/shop/runs", "")
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"image":"ghcr.io/acme/app:1.2"`) {
		t.Fatalf("runs: %d %s", rec.Code, rec.Body)
	}
	rec = e.as("PUT", "/api/sites/shop/image", `{"image":""}`)
	if rec.Code != 200 || strings.Contains(rec.Body.String(), `"image":"ghcr.io`) {
		t.Fatalf("cleared: %d %s", rec.Code, rec.Body)
	}
	if rec := e.as("PUT", "/api/sites/nope/image", `{"image":"nginx"}`); rec.Code != 404 {
		t.Errorf("missing site: %d", rec.Code)
	}
	// Creating with an image: top level or in the settings, not both
	// differently, and only for apps.
	if rec := e.as("PUT", "/api/sites/blog", `{"image":"nginx"}`); rec.Code != 400 {
		t.Errorf("static with image: %d %s", rec.Code, rec.Body)
	}
	if rec := e.as("PUT", "/api/sites/web", `{"kind":"app","image":"nginx","app":{"image":"httpd"}}`); rec.Code != 400 {
		t.Errorf("two images: %d %s", rec.Code, rec.Body)
	}
}
