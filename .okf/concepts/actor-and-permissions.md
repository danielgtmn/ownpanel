---
type: Core Concept
title: Actor and permission checks
description: Every panel operation takes the acting Actor, and permission checks exist only in internal/panel; API and MCP only translate.
resource: https://github.com/danielgtmn/ownpanel/blob/main/internal/panel/actor.go
tags: [permissions, layering, security]
generated: { by: claude-code/claude-opus-5-5, at: 2026-11-28T21:00:00Z }
sources:
  - id: need-session
    resource: https://github.com/danielgtmn/ownpanel/blob/main/internal/panel/actor.go
    title: internal/panel/actor.go (needSession; used in auth.go, tokens.go, backups.go, github.go)
  - id: permissions-test
    resource: https://github.com/danielgtmn/ownpanel/blob/main/internal/panel/permissions_test.go
    title: internal/panel/permissions_test.go
  - id: agents
    resource: https://github.com/danielgtmn/ownpanel/blob/main/AGENTS.md
    title: AGENTS.md, "Rules that are easy to break"
    last_modified: 2026-11-28
  - id: actor-go
    resource: https://github.com/danielgtmn/ownpanel/blob/main/internal/panel/actor.go
    title: internal/panel/actor.go
    last_modified: 2026-11-28
---

# The rule

Permissions are checked **only** in `internal/panel`. Every service method
takes the acting `Actor`; `internal/api` and `internal/mcp` only translate
requests into those calls. Never add a check in a handler instead, and never
skip one because a handler "already checked". A resource someone may not see
answers **not found**, never "forbidden".[^agents]

A missing check in `internal/panel` is a bug even if every current caller
checks, and new MCP tools or API routes are thin wrappers, not a place for
authorization.[^agents]

# Schema

`Actor` (`internal/panel/actor.go`):[^actor-go]

| Field | Meaning |
|-------|---------|
| `UserID`, `Name` | who acts |
| `Admin` | admin role |
| `ReadOnly` | token with read access |
| `Sites` | non-nil: token limited to these site names |
| `Via` | `session`, `token` or `system` |
| unexported | session hash, sign-in user id, token name (for the activity log), token hash (to re-check upload links) |

The zero value is unauthenticated. `panel.System` is the panel itself (for
example the reconcile loop) and acts as admin via `system`.

Some operations need a password sign-in, not a token (`needSession`): managing
access tokens, changing one's password or e-mail address, signing out
everywhere, viewing and confirming the backup recovery key, connecting GitHub.[^need-session]

# Testing

`internal/panel/permissions_test.go` is a matrix of actor kinds (admin, admin
write/read/site token, member, member read/site token, nobody) against
operations.[^permissions-test]

[^agents]: AGENTS.md, "Rules that are easy to break"
[^actor-go]: internal/panel/actor.go
[^permissions-test]: internal/panel/permissions_test.go
[^need-session]: internal/panel/actor.go (needSession; used in auth.go, tokens.go, backups.go, github.go)
