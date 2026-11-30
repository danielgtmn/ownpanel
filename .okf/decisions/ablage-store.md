---
type: Decision
title: Typed ablage repositories instead of hand-written SQL
description: internal/store moved from SQL migrations and joins to typed ablage repositories with string ids, converted once at startup.
tags: [decision, store]
generated: { by: claude-code/claude-opus-5-5, at: 2026-11-30T23:45:00Z }
sources:
  - id: commit-store-ablage
    resource: https://github.com/danielgtmn/ownpanel/commit/1f6d990
    title: "Commit 1f6d990: refactor(store)!: keep the panel's data with ablage"
  - id: commit-mail-ablage
    resource: https://github.com/danielgtmn/ownpanel/commit/c1ce22d
    title: "Commit c1ce22d: refactor(mail)!: keep the mail index with ablage"
  - id: commit-sesam-v2
    resource: https://github.com/danielgtmn/ownpanel/commit/20236ca
    title: "Commit 20236ca: feat(auth)!: sign-in data in the panel's ablage store (sesam v2)"
  - id: agents
    resource: https://github.com/danielgtmn/ownpanel/blob/main/AGENTS.md
    title: AGENTS.md, schema rule
---

# Decision

All tables in `internal/store` (and, until e-mail moved to OwnMail, the mail
service's `mail.db`) are typed ablage repositories (breaking changes `refactor(store)!`, `refactor(mail)!`).[^commit-store-ablage] [^commit-mail-ablage]

# Why

One typed, additive-only way to declare tables, references and indexes in Go,
instead of hand-written SQL migrations, joins and `CHECK` constraints spread
across files.[^commit-store-ablage] [^agents] Sign-in data from `sesam/v2` shares
the same store, so there is no second storage layer.[^commit-sesam-v2]

# Consequences

* Old databases are converted once, with a backup copy and a row-count check;
  older builds cannot read the result.
* New features add row structs, never SQL files.

See [Store on ablage](/subsystems/store-ablage.md).

[^commit-store-ablage]: Commit 1f6d990: refactor(store)!: keep the panel's data with ablage
[^commit-mail-ablage]: Commit c1ce22d: refactor(mail)!: keep the mail index with ablage
[^agents]: AGENTS.md, schema rule
[^commit-sesam-v2]: Commit 20236ca: feat(auth)!: sign-in data in the panel's ablage store (sesam v2)
