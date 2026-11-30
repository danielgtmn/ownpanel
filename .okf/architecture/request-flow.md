---
type: Architecture
title: Request flow and the reconcile loop
description: How a panel request passes through api/mcp, panel, store and side effects, and how Caddy is kept in sync with the database.
tags: [architecture, caddy, layering]
generated: { by: claude-code/claude-opus-5-5, at: 2026-11-30T23:45:00Z }
sources:
  - id: agents
    resource: https://github.com/danielgtmn/ownpanel/blob/main/AGENTS.md
    title: AGENTS.md, "Rules that are easy to break"
  - id: api-go
    resource: https://github.com/danielgtmn/ownpanel/blob/main/internal/api/api.go
    title: internal/api/api.go
  - id: commit-start-order
    resource: https://github.com/danielgtmn/ownpanel/commit/9eab606
    title: "Commit 9eab606: fix(deploy): start the panel quietly after Caddy's admin socket exists"
  - id: commit-time-limits
    resource: https://github.com/danielgtmn/ownpanel/commit/1909815
    title: "Commit 1909815: feat: time limits on ownpaneld's HTTP server"
  - id: wiki-arch
    resource: https://github.com/danielgtmn/ownpanel/blob/main/wiki/Architecture.md
    title: wiki/Architecture.md
---

# Panel requests

```
Caddy → ownpaneld
      → internal/api or internal/mcp   (authenticate: Bearer token first, then session cookie + X-Ownpanel-Request)
      → internal/panel                 (permission check, the operation, activity entry)
      → internal/store                 (ablage repositories on SQLite)
      → side effects: internal/caddy sync, internal/deploy switch, internal/dns provider call, build/app service requests
```

API and MCP only translate. All checks live in `internal/panel`; see
[Actor and permissions](/concepts/actor-and-permissions.md).[^agents]

# Visitor requests

Visitors never reach `ownpaneld`. Caddy's `file_server` serves straight from
`<data>/sites/<site>/current`, a symlink to the live release.[^wiki-arch]
Apps are proxied by Caddy to the live version's loopback port.

# Caddy is rebuilt, never patched

`caddy.Sync` renders the **whole** Caddy config from the database and loads
it. Loading is idempotent, so a background loop (default every 30 s) re-applies
it to heal drift. When a save succeeds but the sync fails, the API answers 502
"saved, but the web server could not be updated yet".[^wiki-arch] [^api-go]

Startup ordering: `ownpanel-caddy.service` waits up to 10 s in
`ExecStartPost` for the admin socket, `ownpaneld.service` uses `Wants=` (not
`Requires=`) on it, and the sync loop retries quietly every 250 ms for up to
15 s before warning.[^commit-start-order]

# Time limits

`ownpaneld`'s HTTP server: 10 s headers, 1 min request, 5 min to the response,
3 min idle (longer than Caddy's idle connections to the panel). Uploads and MCP
get 1 h read / 1 h 10 min write via `http.ResponseController`
(`internal/timeouts`).[^commit-time-limits]

[^agents]: AGENTS.md, "Rules that are easy to break"
[^wiki-arch]: wiki/Architecture.md
[^api-go]: internal/api/api.go
[^commit-start-order]: Commit 9eab606: fix(deploy): start the panel quietly after Caddy's admin socket exists
[^commit-time-limits]: Commit 1909815: feat: time limits on ownpaneld's HTTP server
