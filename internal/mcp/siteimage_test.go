package mcp

import (
	"context"
	"testing"

	"github.com/danielgtmn/ownpanel/internal/build/buildtest"
	"github.com/danielgtmn/ownpanel/internal/panel"
	"github.com/danielgtmn/ownpanel/internal/store"
)

// set_site_image translates SetSiteImage (#238).
func TestSetSiteImageTool(t *testing.T) {
	var st *store.Store
	e := newEnvWith(t, "panel.example.com", func(c *panel.Config) {
		st, c.Builds = c.Store, buildtest.Start(t).Client()
	})
	ctx := context.Background()
	if _, err := st.CreateAppSite(ctx, "shop", nil, e.admin.UserID, store.SiteApp{HealthPath: "/", HealthTimeoutSeconds: 60}, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.SaveSite(ctx, e.admin, "blog", nil); err != nil {
		t.Fatal(err)
	}
	cs := e.connect(t, e.write)
	var out siteOutput
	ok(t, call_(t, cs, "set_site_image", map[string]any{"site": "shop", "image": "ghcr.io/acme/app:1.2"}), &out)
	if out.Site.App == nil || out.Site.App.Image != "ghcr.io/acme/app:1.2" {
		t.Fatalf("%+v", out.Site.App)
	}
	refused(t, call_(t, cs, "set_site_image", map[string]any{"site": "shop", "image": "oci-archive:/tmp/x"}), "registry")
	refused(t, call_(t, cs, "set_site_image", map[string]any{"site": "blog", "image": "nginx"}), "not found")
	var cleared siteOutput
	ok(t, call_(t, cs, "set_site_image", map[string]any{"site": "shop", "image": ""}), &cleared)
	if cleared.Site.App == nil || cleared.Site.App.Image != "" {
		t.Fatalf("%+v", cleared.Site.App)
	}
	refused(t, call_(t, cs, "create_site", map[string]any{"name": "web", "domains": []string{}, "image": "nginx"}), "only for kind")
	// A read-only connection changes nothing.
	ro := e.connect(t, e.read)
	if res := call_(t, ro, "set_site_image", map[string]any{"site": "shop", "image": "nginx"}); !res.IsError {
		t.Error("read-only connection set an image")
	}
}
