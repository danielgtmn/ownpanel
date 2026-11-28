---
type: Convention
title: Git, pull requests and parallel work
description: Conventional Commits, merge commits into protected main, release channels, and the rules that keep parallel PRs from conflicting.
tags: [git, process, ci, releases]
generated: { by: claude-code/claude-opus-5-5, at: 2026-11-28T21:00:00Z }
sources:
  - id: commit-made-up-names
    resource: https://github.com/danielgtmn/ownpanel/commit/7d3e1c0
    title: "Commit 7d3e1c0: chore: use made-up names in test fixtures and website comments"
  - id: agents
    resource: https://github.com/danielgtmn/ownpanel/blob/main/AGENTS.md
    title: AGENTS.md, Git and parallel work sections
    last_modified: 2026-11-28
---

# Commits and merging

* Conventional Commits for every commit on `main` and every PR title:
  `feat`, `fix`, `perf`, `docs`, `chore`, `ci`, `refactor`, `test`, `build`,
  optional scope (`fix(sites)`) and `!`. The `commits` check enforces it.
* `main` is protected: PRs only, **merge commits** (no squash, no rebase).
  Required checks: `go`, `web`, `lint`, `build`, `commits`.
* A PR may be merged by an agent once checks are green and an independent
  review has no important findings left. `main → release` always needs the
  maintainer.[^agents]

# Releases

Every merge to `main` that changes shipped files publishes **nightly**.
Merging `main` into `release` publishes **stable**; the version comes from the
commits (`fix` patch, `feat` minor, `!` major).

# Parallel work

* Foundation first: what others build on (a format, an API, a schema) is merged first.
* Interfaces before code: signatures, JSON shapes, routes and file formats are
  written into the issue first; stored formats get a design review.
* One owner per hot-spot file (`install.sh`, `update.sh`,
  `cmd/ownpaneld/main.go`, `wiki/API.md`, `wiki/MCP.md`, the area's wiki page).
* Unfinished work is merged hidden (no navigation entry, no MCP tool).
* Unavoidable stacks are restacked bottom-up (`git rebase --update-refs`,
  `rerere`).[^agents]

# Public repository

Test fixtures and examples use made-up names,[^commit-made-up-names] and the
`.okf` bundle never names people, customers or private projects, nor
security findings that are not fixed yet.[^agents]

[^agents]: AGENTS.md, Git and parallel work sections
[^commit-made-up-names]: Commit 7d3e1c0: chore: use made-up names in test fixtures and website comments
