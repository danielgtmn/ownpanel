---
type: Decision
title: Git fetch inside the panel process
description: Deploy-key sites are fetched by ownpanel's own Git protocol code in internal/gitsource instead of the git binary or ssh.
tags: [decision, git, security]
generated: { by: claude-code/claude-opus-5-5, at: 2026-11-30T23:45:00Z }
sources:
  - id: pr-137
    resource: https://github.com/danielgtmn/ownpanel/pull/137
    title: Pull request #137: publish from any Git repository with a deploy key
  - id: commit-deploy-key
    resource: https://github.com/danielgtmn/ownpanel/commit/54c4b9f
    title: "Commit 54c4b9f: feat(sites): publish from any Git repository with a deploy key"
  - id: commit-hostile-git
    resource: https://github.com/danielgtmn/ownpanel/commit/3ab104b
    title: "Commit 3ab104b: fix(sites): bound the work a hostile repository or Git server can cause"
---

# Decision

`internal/gitsource` implements the Git fetch protocol over SSH and HTTPS
in Go (issue #111), reusing `golang.org/x/crypto` for SSH, so no new dependency.[^pr-137]

# Why

The deploy key is a secret. With the `git` binary it would have to be written
to disk; fetching inside the build service would expose it to unreviewed
build code. Fetching in the panel process keeps it where the other secrets
already are.[^pr-137]

# Rejected

* Running `git`/`ssh` (key on disk, shelling out).
* Fetching in the build service (key next to untrusted code).

# Consequences

The fetcher must defend itself against hostile servers: limits on time,
transfer size, objects, files and links; the host key is pinned on first
contact; the server's own and private addresses are refused (by
`internal/netcheck`, which moved out of the removed mail service).[^commit-deploy-key] [^commit-hostile-git]

[^pr-137]: Pull request #137: publish from any Git repository with a deploy key
[^commit-deploy-key]: Commit 54c4b9f: feat(sites): publish from any Git repository with a deploy key
[^commit-hostile-git]: Commit 3ab104b: fix(sites): bound the work a hostile repository or Git server can cause
