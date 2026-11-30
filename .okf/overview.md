---
type: Project Overview
title: ownpanel at a glance
description: What ownpanel is, which processes it runs, and where to start reading this bundle.
resource: https://github.com/danielgtmn/ownpanel
tags: [overview, architecture]
generated: { by: claude-code/claude-opus-5-5, at: 2026-11-30T23:45:00Z }
stale_after: 2027-03-01
sources:
  - id: wiki-sites
    resource: https://github.com/danielgtmn/ownpanel/blob/main/wiki/Sites-and-Publishing.md
    title: wiki/Sites-and-Publishing.md
  - id: wiki-git
    resource: https://github.com/danielgtmn/ownpanel/blob/main/wiki/Git-Repositories.md
    title: wiki/Git-Repositories.md
  - id: ownmail-decision
    resource: decisions/email-moved-to-ownmail.md
    title: "Decision: E-mail moved to OwnMail"
  - id: wiki-backup
    resource: https://github.com/danielgtmn/ownpanel/blob/main/wiki/Backup-and-Restore.md
    title: wiki/Backup-and-Restore.md
  - id: commit-apps
    resource: https://github.com/danielgtmn/ownpanel/commit/ec098c4
    title: "Commit ec098c4: feat(apps): app service that runs apps isolated with rootless Podman"
  - id: deploy-units
    resource: https://github.com/danielgtmn/ownpanel/tree/main/deploy
    title: deploy/ (systemd units with their User= lines)
  - id: agents
    resource: https://github.com/danielgtmn/ownpanel/blob/main/AGENTS.md
    title: AGENTS.md (layout, rules, workflow)
    last_modified: 2026-11-28
---

# Overview

ownpanel is a self-hosted hosting panel,
built as the Go module `github.com/danielgtmn/ownpanel` and licensed AGPL-3.0.
The daemon `ownpaneld` keeps the desired state in SQLite and drives Caddy
through its admin socket. A React app is embedded into the binary with the
`webui` build tag. An MCP server at `/mcp` gives AI agents the same operations.[^agents]

What exists today: static sites with immutable versions and previews, builds
from GitHub or any Git host, apps in containers, DNS via the Hetzner Cloud API,
redirects, databases, users and access tokens, the GitHub connection, and
encrypted offsite backups.[^wiki-sites] [^wiki-git] [^commit-apps] [^wiki-backup]
E-mail is not part of ownpanel any more: it moved to its own project,
OwnMail (see [E-mail moved to OwnMail](/decisions/email-moved-to-ownmail.md)).[^ownmail-decision]

# Processes

| Process | Runs as | Role |
|---------|---------|------|
| `ownpaneld` (`ownpaneld.service`) | `ownpanel` | API, web app, MCP, reconcile loop, the only client of Caddy's admin socket |
| Caddy (`ownpanel-caddy.service`) | `caddy` | serves sites, obtains certificates; visitors never pass through `ownpaneld` |
| build service (`ownpanel-build`) | `ownpanel-build` | rootless Podman builds behind a narrow socket |
| app service (`ownpanel-apps`) | `ownpanel-apps` | rootless Podman apps behind a narrow socket |
| backup worker (`ownpanel-backup`) | root + unprivileged child | scheduled offsite backups |
| update worker | root | runs `update.sh` for validated request files |

[^deploy-units]

# Where to read next

* [Request flow](/architecture/request-flow.md): how a request moves through the layers.
* [Component map](/architecture/components.md): one line per package.
* [Actor and permissions](/concepts/actor-and-permissions.md): the rule that is easiest to break.
* [Conventions](/conventions/index.md) and [Decisions](/decisions/index.md).

[^agents]: AGENTS.md (layout, rules, workflow)
[^wiki-sites]: wiki/Sites-and-Publishing.md
[^wiki-git]: wiki/Git-Repositories.md
[^commit-apps]: Commit ec098c4: feat(apps): app service that runs apps isolated with rootless Podman
[^ownmail-decision]: Decision: E-mail moved to OwnMail
[^wiki-backup]: wiki/Backup-and-Restore.md
[^deploy-units]: deploy/ (systemd units with their User= lines)
