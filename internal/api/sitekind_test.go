package api

import (
	"context"
	"strings"
	"testing"

	"github.com/danielgtmn/ownpanel/internal/store"
)

// Changing a site's kind through the API (#216). Running apps needs an
// app service, so the change to an app is refused here; the change back
// to files works without one.
func TestSiteKindRoute(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	root, _ := e.st.UserByName(ctx, "root")
	if _, err := e.st.CreateAppSite(ctx, "shop", nil, root.ID, store.SiteApp{HealthPath: "/", HealthTimeoutSeconds: 60}, 0); err != nil {
		t.Fatal(err)
	}
	if rec := e.do(req{method: "PUT", path: "/api/sites/shop/kind", body: `{"kind":"static","delete_data":true}`}); rec.Code != 401 {
		t.Errorf("anonymous: %d", rec.Code)
	}
	if rec := e.as("PUT", "/api/sites/shop/kind", `{"kind":`); rec.Code != 400 {
		t.Errorf("bad JSON: %d", rec.Code)
	}
	if rec := e.as("PUT", "/api/sites/nope/kind", `{"kind":"app"}`); rec.Code != 404 {
		t.Errorf("missing site: %d", rec.Code)
	}
	if rec := e.as("PUT", "/api/sites/shop/kind", `{"kind":"php"}`); rec.Code != 400 {
		t.Errorf("unknown kind: %d %s", rec.Code, rec.Body)
	}
	if rec := e.as("PUT", "/api/sites/shop/kind", `{"kind":"app"}`); rec.Code != 409 {
		t.Errorf("same kind: %d %s", rec.Code, rec.Body)
	}
	// Without the confirmation the app's data stays.
	rec := e.as("PUT", "/api/sites/shop/kind", `{"kind":"static"}`)
	if rec.Code != 400 || !strings.Contains(rec.Body.String(), "data") {
		t.Errorf("without confirmation: %d %s", rec.Code, rec.Body)
	}
	if site, _ := e.st.Site(ctx, "shop"); site.Kind != store.SiteKindApp {
		t.Fatal("changed without confirmation")
	}
	rec = e.as("PUT", "/api/sites/shop/kind", `{"kind":"static","delete_data":true}`)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"kind":"static"`) {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	// Back to an app needs a server that runs apps.
	if rec := e.as("PUT", "/api/sites/shop/kind", `{"kind":"app"}`); rec.Code != 502 {
		t.Errorf("without apps: %d %s", rec.Code, rec.Body)
	}
	if rec := e.as("GET", "/api/activity", ""); !strings.Contains(rec.Body.String(), "site.kind") {
		t.Errorf("no activity entry: %s", rec.Body)
	}
}
