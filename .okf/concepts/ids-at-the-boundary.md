---
type: Core Concept
title: Ids are strings at the boundary
description: Every id the panel hands out through API, MCP or web is a JSON string; ids owned by an external system keep that system's numeric type.
tags: [ids, api, mcp, store]
generated: { by: claude-code/claude-opus-5-5, at: 2026-11-28T21:00:00Z }
sources:
  - id: commit-string-ids
    resource: https://github.com/danielgtmn/ownpanel/commit/53f3aee
    title: "Commit 53f3aee: feat(api)!: ids are strings"
  - id: commit-store-ablage
    resource: https://github.com/danielgtmn/ownpanel/commit/1f6d990
    title: "Commit 1f6d990: refactor(store)!: keep the panel's data with ablage"
  - id: commit-mail-ablage
    resource: https://github.com/danielgtmn/ownpanel/commit/c1ce22d
    title: "Commit c1ce22d: refactor(mail)!: keep the mail index with ablage"
  - id: commit-github-ablage
    resource: https://github.com/danielgtmn/ownpanel/commit/e2eeb88
    title: "Commit e2eeb88: refactor(store): keep GitHub connections with ablage"
  - id: tree
    resource: https://github.com/danielgtmn/ownpanel/commit/1f6d990
    title: "Commit 1f6d990: refactor(store)!, removes internal/panel/ids.go"
  - id: repos-go
    resource: https://github.com/danielgtmn/ownpanel/blob/main/internal/store/repos.go
    title: internal/store/repos.go (GitHub ids as int64 keys)
---

# Rule

* Panel-owned ids (users, tokens, activity entries, DNS connections,
  mailboxes, aliases, redirects, site sources, runs, GitHub App rows) are
  strings everywhere: store, API, MCP, web. Old numeric records render their
  number as text (`"42"`).[^commit-string-ids] [^commit-store-ablage]
* Ids belonging to another system keep GitHub's meaning: the App,
  installation and repository ids are GitHub's numbers (`int64` in the store
  API), so a repository rename does not break a link; a webhook's delivery id
  is GitHub's own string, kept to detect repeats.[^commit-github-ablage] [^repos-go]
* Mail import job ids are strings too, across the mail service protocol, the
  API routes `/imports/{id}` and `/uploads/{id}`, and MCP `import_id`.[^commit-mail-ablage]

# History

The switch to string ids (`feat(api)!`) prepared the move to
[ablage](/subsystems/store-ablage.md), whose ids are always strings. The
temporary conversion in `internal/panel/ids.go` was removed once the store
itself used strings.[^tree]

[^commit-string-ids]: Commit 53f3aee: feat(api)!: ids are strings
[^commit-store-ablage]: Commit 1f6d990: refactor(store)!: keep the panel's data with ablage
[^commit-github-ablage]: Commit e2eeb88: refactor(store): keep GitHub connections with ablage
[^commit-mail-ablage]: Commit c1ce22d: refactor(mail)!: keep the mail index with ablage
[^tree]: Commit 1f6d990: refactor(store)!, removes internal/panel/ids.go
[^repos-go]: internal/store/repos.go (GitHub ids as int64 keys)
