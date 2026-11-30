package mcp

import "testing"

// The tools of templates.go and their annotations (see TestToolsAndAnnotations).
var _ = expectTools(map[string]toolWant{
	"list_templates":   {readOnly: true, idempotent: true},
	"install_template": {},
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
