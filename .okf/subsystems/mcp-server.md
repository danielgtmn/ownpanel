---
type: Subsystem
title: MCP server
description: The MCP server at /mcp exposes panel operations to AI agents with access tokens, one file and one test file per area, without its own permission logic.
resource: https://github.com/danielgtmn/ownpanel/tree/main/internal/mcp
tags: [mcp, agents, api]
generated: { by: claude-code/claude-opus-5-5, at: 2026-11-30T23:45:00Z }
sources:
  - id: handler-go
    resource: https://github.com/danielgtmn/ownpanel/blob/main/internal/mcp/handler.go
    title: internal/mcp/handler.go
  - id: mcp-test
    resource: https://github.com/danielgtmn/ownpanel/blob/main/internal/mcp/mcp_test.go
    title: internal/mcp/mcp_test.go
  - id: pr-117
    resource: https://github.com/danielgtmn/ownpanel/pull/117
    title: Pull request #117: DNS tools for agents
  - id: wiki-mcp
    resource: https://github.com/danielgtmn/ownpanel/blob/main/wiki/MCP.md
    title: wiki/MCP.md (tool tables per area)
---

# Shape

* Mounted at `/mcp`, authenticated with [access tokens](/concepts/users-sessions-tokens.md).
* Each tool calls an existing `internal/panel` method; no checks of its own
  ([Actor and permissions](/concepts/actor-and-permissions.md)).
* One file per area (`dns.go`, `databases.go`, `backups.go`, …), each with an
  `add…Tools(srv, p)` function that `handler.go` calls; a new area adds one
  such call there.[^handler-go]
* Tests: each area's `_test.go` declares its tools via `expectTools`;
  `TestToolsAndAnnotations` requires every registered tool exactly once with
  matching annotations. This split replaced one shared table that every PR
  edited.[^mcp-test]
* `wiki/MCP.md` has one table per area for the same reason.

# Deliberate gaps

* No tool to **add** a DNS connection: the provider token would pass through the
  agent conversation.[^pr-117]
* Backup tools (`backup_status`, `list_backup_snapshots`, `run_backup_now`)
  never restore data or return credentials.[^wiki-mcp]
* `delete_dns_record` has no confirmation argument; `name` + `type` already
  identify the record set exactly.[^pr-117]

[^mcp-test]: internal/mcp/mcp_test.go
[^pr-117]: Pull request #117: DNS tools for agents
[^wiki-mcp]: wiki/MCP.md (tool tables per area)
[^handler-go]: internal/mcp/handler.go
