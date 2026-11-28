package mcp

import (
	"testing"
)

// The tools of mailrestore.go and their annotations (see
// TestToolsAndAnnotations).
var _ = expectTools(map[string]toolWant{
	"list_mailbox_backups": {readOnly: true, idempotent: true},
	"restore_mailbox":      {},
	"get_mailbox_restore":  {readOnly: true, idempotent: true},
})

// The panel decides who may; a mailbox the caller cannot see is not found.
func TestMailRestoreTools(t *testing.T) {
	e := newEnv(t, "")
	cs := e.connect(t, e.write)
	refused(t, call_(t, cs, "list_mailbox_backups", map[string]any{"id": "nope"}), "not found")
	refused(t, call_(t, cs, "get_mailbox_restore", map[string]any{"id": "nope"}), "not found")
	refused(t, call_(t, cs, "restore_mailbox", map[string]any{"id": "nope", "target": "t", "snapshot": "20261128T030000Z-0123456789abcdef"}), "not found")
}
