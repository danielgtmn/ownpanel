package mcp

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"strings"
	"testing"

	"github.com/danielgtmn/ownpanel/internal/panel"
	"github.com/danielgtmn/ownpanel/internal/store"
	"github.com/danielgtmn/panzerschrank"
)

const acmeSecret = "s3cr3t-acme-key-9f8e7d"

// The variables of a running app: set through MCP, secret values never in
// any answer, error or activity entry.
func TestAppVariablesTool(t *testing.T) {
	var st *store.Store
	key := make([]byte, panzerschrank.KeySize)
	rand.Read(key)
	box, _ := panzerschrank.New(key)
	e := newEnvWith(t, "panel.example.com", func(c *panel.Config) { st, c.Secrets = c.Store, box })
	ctx := context.Background()
	if _, err := st.CreateAppSite(ctx, "shop", nil, e.admin.UserID, store.SiteApp{HealthPath: "/", HealthTimeoutSeconds: 60}, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.SaveSite(ctx, e.admin, "blog", nil); err != nil {
		t.Fatal(err)
	}
	cs := e.connect(t, e.write)
	all := ""
	res := call_(t, cs, "set_site_app_variables", map[string]any{"site": "shop", "variables": []map[string]any{
		{"name": "API_KEY", "value": acmeSecret, "secret": true}, {"name": "MODE", "value": "production"},
	}})
	var out siteOutput
	ok(t, res, &out)
	all += text(res)
	if out.Site.App == nil || len(out.Site.App.Variables) != 2 {
		t.Fatalf("%+v", out.Site.App)
	}
	for _, v := range out.Site.App.Variables {
		if v.Name == "API_KEY" && (v.Value != "" || !v.Secret) || v.Name == "MODE" && v.Value != "production" {
			t.Errorf("%+v", v)
		}
	}
	// Keeping the secret without its value, and a port.
	res = call_(t, cs, "set_site_app_variables", map[string]any{"site": "shop", "variables": []map[string]any{
		{"name": "API_KEY", "secret": true},
	}})
	ok(t, res, &out)
	all += text(res)
	res = call_(t, cs, "set_site_app_settings", map[string]any{"site": "shop", "health_path": "/", "health_timeout_seconds": 30, "preset": "", "port": 4000})
	ok(t, res, &out)
	all += text(res)
	if out.Site.App.Port != 4000 || len(out.Site.App.Variables) != 1 {
		t.Fatalf("%+v", out.Site.App)
	}
	// Leaving the port out keeps it.
	res = call_(t, cs, "set_site_app_settings", map[string]any{"site": "shop", "health_path": "/", "health_timeout_seconds": 40, "preset": ""})
	ok(t, res, &out)
	if out.Site.App.Port != 4000 || out.Site.App.HealthTimeoutSeconds != 40 {
		t.Fatalf("port left out: %+v", out.Site.App)
	}
	for _, tool := range []string{"get_site", "list_sites"} {
		args := map[string]any{"site": "shop"}
		if tool == "list_sites" {
			args = map[string]any{}
		}
		res := call_(t, cs, tool, args)
		all += text(res)
		b, _ := json.Marshal(res.StructuredContent)
		all += string(b)
	}
	// Making the secret plain without sending its value would show it.
	res = call_(t, cs, "set_site_app_variables", map[string]any{"site": "shop", "variables": []map[string]any{{"name": "API_KEY"}}})
	refused(t, res, "to make it a variable that is not secret")
	all += text(res)
	// Refusals name the variable, never the value.
	for _, args := range []map[string]any{
		{"site": "shop", "variables": []map[string]any{{"name": "PORT", "value": acmeSecret}}},
		{"site": "shop", "variables": []map[string]any{{"name": "A", "value": acmeSecret + "\n"}}},
		{"site": "blog", "variables": []map[string]any{{"name": "A", "value": acmeSecret}}},
	} {
		res := call_(t, cs, "set_site_app_variables", args)
		if !res.IsError {
			t.Errorf("%v: accepted", args)
		}
		all += text(res)
	}
	// A read token cannot change them.
	if res := call_(t, e.connect(t, e.read), "set_site_app_variables", map[string]any{"site": "shop", "variables": []map[string]any{}}); !res.IsError {
		t.Error("read token changed variables")
	}
	acts, err := e.svc.Activities(ctx, e.admin, 100)
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range acts {
		all += a.Detail
	}
	if strings.Contains(all, acmeSecret) {
		t.Fatalf("the secret was shown: %s", all)
	}
	if !strings.Contains(all, "secret variables API_KEY") {
		t.Errorf("no activity entry naming the variable")
	}
}
