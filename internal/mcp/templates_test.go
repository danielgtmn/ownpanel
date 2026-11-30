package mcp

import (
	"context"
	"strings"
	"testing"

	"github.com/danielgtmn/ownpanel/internal/store"
)

// The tools of templates.go and their annotations (see TestToolsAndAnnotations).
var _ = expectTools(map[string]toolWant{
	"list_templates":       {readOnly: true, idempotent: true},
	"install_template":     {},
	"get_template_install": {readOnly: true, idempotent: true},
})

func TestTemplateTools(t *testing.T) {
	e := newEnv(t, "panel.example.com")
	cs := e.connect(t, e.write)
	var list templatesOutput
	ok(t, call_(t, cs, "list_templates", map[string]any{}), &list)
	var umami bool
	for _, tpl := range list.Templates {
		if tpl.ID == "umami" && len(tpl.Databases) == 1 && tpl.Readme != "" {
			umami = true
		}
	}
	if !umami {
		t.Fatalf("no umami: %+v", list)
	}
	refused(t, call_(t, cs, "install_template", map[string]any{"template": "none", "site": "x"}), "not found")
	refused(t, call_(t, cs, "install_template", map[string]any{"template": "umami", "site": "stats", "domain": "stats.example.com"}), "cannot run apps")
	refused(t, call_(t, e.connect(t, e.read), "install_template", map[string]any{"template": "umami", "site": "stats"}), "read")
}

// get_template_install says how far an install got, or why it failed.
func TestGetTemplateInstall(t *testing.T) {
	e := newEnv(t, "panel.example.com")
	cs := e.connect(t, e.write)
	ctx := context.Background()
	refused(t, call_(t, cs, "get_template_install", map[string]any{"site": "stats"}), "no site of this name")
	if _, err := e.st.StartTemplateInstall(ctx, store.TemplateInstall{Site: "stats", Template: "umami", OwnerID: e.admin.UserID,
		Databases: []string{"stats-db"}, Step: "databases"}); err != nil {
		t.Fatal(err)
	}
	var out templateInstallOutput
	ok(t, call_(t, cs, "get_template_install", map[string]any{"site": "stats"}), &out)
	if out.Install == nil || out.Install.State != "installing" || out.Install.Step != "databases" || !strings.Contains(out.Next, "get_template_install") {
		t.Fatalf("installing: %+v", out)
	}
	failed, msg := store.TemplateInstallFailed, "Umami could not be installed, so nothing of it was kept: no room"
	if _, err := e.st.UpdateTemplateInstall(ctx, "stats", store.TemplateInstallChange{State: &failed, Message: &msg}); err != nil {
		t.Fatal(err)
	}
	ok(t, call_(t, cs, "get_template_install", map[string]any{"site": "stats", "wait_seconds": 5}), &out)
	if out.Install == nil || out.Install.State != "failed" || !strings.Contains(out.Next, "no room") {
		t.Fatalf("failed: %+v", out)
	}
	// Finished: the record is gone, the site is there.
	if err := e.st.DeleteTemplateInstall(ctx, "stats"); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.SaveSite(ctx, e.admin, "stats", nil); err != nil {
		t.Fatal(err)
	}
	out = templateInstallOutput{}
	ok(t, call_(t, cs, "get_template_install", map[string]any{"site": "stats"}), &out)
	if out.Install != nil || !strings.Contains(out.Next, "installed") {
		t.Fatalf("finished: %+v", out)
	}
}
