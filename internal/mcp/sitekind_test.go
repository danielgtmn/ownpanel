package mcp

import (
	"context"
	"testing"

	"github.com/danielgtmn/ownpanel/internal/panel"
	"github.com/danielgtmn/ownpanel/internal/store"
)

// The tool of sitekind.go and its annotations (see TestToolsAndAnnotations).
var _ = expectTools(map[string]toolWant{
	"change_site_kind": {destructive: true},
})

// Running apps needs an app service, so here only the change back to
// files runs; the change to an app is refused with the reason.
func TestChangeSiteKindTool(t *testing.T) {
	var st *store.Store
	e := newEnvWith(t, "", func(c *panel.Config) { st = c.Store })
	ctx := context.Background()
	if _, err := st.CreateAppSite(ctx, "shop", nil, e.admin.UserID, store.SiteApp{HealthPath: "/", HealthTimeoutSeconds: 60}, 0); err != nil {
		t.Fatal(err)
	}
	cs := e.connect(t, e.write)
	refused(t, call_(t, cs, "change_site_kind", map[string]any{"site": "shop", "kind": "static"}), "data")
	refused(t, call_(t, e.connect(t, e.read), "change_site_kind", map[string]any{"site": "shop", "kind": "static", "delete_data": true}), "can only read")
	refused(t, call_(t, cs, "change_site_kind", map[string]any{"site": "nope", "kind": "app"}), "not found")
	var out siteKindOutput
	ok(t, call_(t, cs, "change_site_kind", map[string]any{"site": "shop", "kind": "static", "delete_data": true}), &out)
	if out.Site.Kind != "static" || out.Site.App != nil {
		t.Fatalf("%+v", out.Site)
	}
	refused(t, call_(t, cs, "change_site_kind", map[string]any{"site": "shop", "kind": "app"}), "cannot run apps")
}
