package mcp

import "testing"

// The tools of databases.go and their annotations (see TestToolsAndAnnotations).
var _ = expectTools(map[string]toolWant{
	"list_databases":          {readOnly: true, idempotent: true},
	"get_database":            {readOnly: true, idempotent: true},
	"create_database":         {},
	"delete_database":         {destructive: true},
	"link_database":           {},
	"unlink_database":         {destructive: true, idempotent: true},
	"reset_database_password": {destructive: true},
	"expose_database":         {idempotent: true},
})

func TestDatabaseTools(t *testing.T) {
	e := newEnv(t, "panel.example.com")
	cs := e.connect(t, e.write)
	var list databasesOutput
	ok(t, call_(t, cs, "list_databases", map[string]any{}), &list)
	if len(list.Databases) != 0 || list.Offered || len(list.Engines) < 1 || list.Engines[0].Name != "postgres" || list.Engines[0].Label != "PostgreSQL" {
		t.Fatalf("%+v", list)
	}
	refused(t, call_(t, cs, "create_database", map[string]any{"name": "shop-db"}), "cannot run databases")
	refused(t, call_(t, cs, "get_database", map[string]any{"database": "none"}), "not found")
	refused(t, call_(t, cs, "delete_database", map[string]any{"database": "none", "confirm_name": "nope", "delete_data": true}), "does not match")
	refused(t, call_(t, cs, "delete_database", map[string]any{"database": "none", "confirm_name": "none", "delete_data": true}), "not found")
	refused(t, call_(t, e.connect(t, e.read), "reset_database_password", map[string]any{"database": "none"}), "not found")
	refused(t, call_(t, cs, "expose_database", map[string]any{"database": "none", "enabled": true}), "not found")
	refused(t, call_(t, cs, "expose_database", map[string]any{"database": "none", "enabled": true, "allow": []string{"10.0.0.1/8"}}), "not found")
}
