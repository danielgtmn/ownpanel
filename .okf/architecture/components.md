---
type: Component Map
title: Component map
description: One entry per top-level package and folder, with what it owns and the rule it must keep.
resource: https://github.com/danielgtmn/ownpanel/tree/main/internal
tags: [architecture, packages]
generated: { by: claude-code/claude-opus-5-5, at: 2026-11-30T23:45:00Z }
stale_after: 2027-03-01
sources:
  - id: go-mod
    resource: https://github.com/danielgtmn/ownpanel/blob/main/go.mod
    title: go.mod
  - id: agents
    resource: https://github.com/danielgtmn/ownpanel/blob/main/AGENTS.md
    title: AGENTS.md layout section
    last_modified: 2026-11-28
  - id: tree
    resource: https://github.com/danielgtmn/ownpanel/tree/main/internal
    title: internal/ on main
  - id: tree-cmd
    resource: https://github.com/danielgtmn/ownpanel/tree/main/cmd/ownpaneld
    title: cmd/ownpaneld on main
---

# Packages

| Path | Owns | Rule |
|------|------|------|
| `cmd/ownpaneld` | flags, wiring (`compose.go`), subcommands `serve`, `backup`, `backup-target`, `restore`, build/app/backup workers | wiring only |
| `internal/panel` | every operation and permission check, one file per area, all methods take an `Actor` first | [the only place for checks](/concepts/actor-and-permissions.md) |
| `internal/api` | HTTP routes, one file per area, registered via `routeGroups` in `api.go` | translate, no checks |
| `internal/mcp` | MCP tools on top of `internal/panel`, one file per area | translate, no checks; see [MCP server](/subsystems/mcp-server.md) |
| `internal/store` | ablage repositories (`repos.go`), per-area files, `legacy.go` one-time conversion | see [Store on ablage](/subsystems/store-ablage.md) |
| `internal/caddy` | renders the full Caddy config, talks to the admin socket | rebuild, never patch |
| `internal/deploy` | releases: unpack, versions, atomic `current` symlink switch | see [Sites and versions](/concepts/sites-and-versions.md) |
| `internal/dns` (+ `hetzner/`) | provider-neutral DNS, Hetzner Cloud client, fake for tests | see [Domains and DNS](/concepts/domains-and-dns.md) |
| `internal/github`, `internal/gitsource`, `internal/netcheck` | GitHub App client; Git fetch over SSH/HTTPS without the `git` binary; `netcheck` refuses the server's own and private addresses when the panel connects out (moved from `internal/mail/netcheck`) | see [Git sources and runs](/subsystems/git-sources-and-runs.md) |
| `internal/build`, `internal/apps`, `internal/sandbox` | build and app services and their shared host checks | see [Build isolation](/subsystems/build-isolation.md), [Apps runtime](/subsystems/apps-runtime.md) |
| `internal/backup` (`repo/`, `target/`, `worker/`) | backup command, encrypted format, targets, root worker | see [Backups](/subsystems/backup.md) |
| `internal/passwd` | the panel's password rules and hashing (argon2id) | e-mail moved to OwnMail, see [the decision](/decisions/email-moved-to-ownmail.md) |
| `internal/webui`, `web/` | embedded React app | see [Web UI](/subsystems/web-ui.md) |
| `internal/timeouts` | HTTP server time limits | |
| `deploy/`, `install.sh`, `update.sh` | systemd units, root workers, install/upgrade/uninstall | see [Updates and install](/subsystems/updates-and-install.md) |
| `actions/publish` | GitHub Action that publishes a folder to a site | token masked, never on a command line |
| `website/` | the ownpanel.dev site (static Astro) | own CI job, not required |
| `.okf/`, `.claude/skills/` | this knowledge bundle and the agent skills that maintain it | updated with the rules they describe |

[^agents] [^tree] [^tree-cmd]

# Dependencies on own modules

`ablage` (typed storage), `depot` (blob transport for backups), `panzerschrank`
(sealing secrets) and `sesam/v2` (sign-in) are separate modules by the same
author that ownpanel depends on (see `go.mod`).[^go-mod]

[^agents]: AGENTS.md layout section
[^tree]: internal/ on main
[^tree-cmd]: cmd/ownpaneld on main
[^go-mod]: go.mod
