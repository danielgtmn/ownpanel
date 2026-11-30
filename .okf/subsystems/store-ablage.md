---
type: Subsystem
title: Store on ablage
description: internal/store keeps all tables as typed ablage repositories with string ids, no joins and Go-side validation; old databases are converted once and one-way.
resource: https://github.com/danielgtmn/ownpanel/blob/main/internal/store/repos.go
tags: [store, schema, sqlite, ablage]
generated: { by: claude-code/claude-opus-5-5, at: 2026-11-30T23:55:00Z }
sources:
  - id: repos-go
    resource: https://github.com/danielgtmn/ownpanel/blob/main/internal/store/repos.go
    title: internal/store/repos.go
  - id: store-test
    resource: https://github.com/danielgtmn/ownpanel/blob/main/internal/store/store_test.go
    title: internal/store/store_test.go
  - id: commit-store-ablage
    resource: https://github.com/danielgtmn/ownpanel/commit/1f6d990
    title: "Commit 1f6d990: refactor(store)!: keep the panel's data with ablage"
  - id: commit-mail-ablage
    resource: https://github.com/danielgtmn/ownpanel/commit/c1ce22d
    title: "Commit c1ce22d: refactor(mail)!: keep the mail index with ablage"
  - id: ownmail-decision
    resource: decisions/email-moved-to-ownmail.md
    title: "Decision: E-mail moved to OwnMail"
  - id: commit-sesam-v2
    resource: https://github.com/danielgtmn/ownpanel/commit/20236ca
    title: "Commit 20236ca: feat(auth)!: sign-in data in the panel's ablage store (sesam v2)"
  - id: agents
    resource: https://github.com/danielgtmn/ownpanel/blob/main/AGENTS.md
    title: AGENTS.md, schema rule
    last_modified: 2026-11-28
---

# Rules

* A schema change is a change to the row structs in `internal/store/repos.go`.
  ablage only **adds** tables, fields and indexes; existing columns are never
  altered.[^agents]
* `db` tags express references, cascades, indexes, uniqueness and restrict
  (for example `db:",ref=...,cascade,index"`). Former SQL `CHECK`s live as Go
  validation.[^repos-go] [^commit-store-ablage]
* **No joins.** Load related rows in one query per relation (`In`), and use
  aggregates for counts.
* Ids are strings; see [Ids at the boundary](/concepts/ids-at-the-boundary.md).
  Times are whole seconds, zero means "never", or nullable where "not yet" matters.[^repos-go]
* New areas get their own file (`runs.go`, `backups.go`, …). Tests run
  against both the memory and the SQLite backend.[^store-test]
* Never edit `internal/store/legacy/*.sql`: it is the frozen old schema the
  one-time conversion starts from.

# One-time conversion

A pre-ablage `ownpanel.db` is converted at the first start of a new build:
old migrations are brought up to date, a copy is written to
`ownpanel.db.pre-ablage-<UTC time>`, tables are rebuilt in one transaction,
row counts are compared, and any mismatch rolls back. Older builds cannot read
a converted database.[^commit-store-ablage] The mail service's `mail.db` went
through the same conversion (`mail.db.pre-ablage-<UTC time>`), keeping IMAP
UIDs, UIDVALIDITY, DAV sync tokens and ETags so clients keep their caches.[^commit-mail-ablage]

# Mail tables after the move to OwnMail

E-mail left ownpanel, but ablage only adds tables, so the old mail tables
(`mail_domains`, `mailboxes`, `mail_aliases`, `mail_dkim_keys` and the rest)
stay in existing databases untouched. The store keeps declaring all of
them (their row structs and repositories stay in `repos.go`), so new
databases have them empty and the one-time conversion of pre-ablage
databases (`legacy.go`) still copies the mail rows. Nothing reads or writes
them except deleting a user: the user's mail domains and organisations go
to the admin who deletes the user (`handOverMailDomains`), so the leftover
rows are never lost and never block the deletion.[^ownmail-decision] [^repos-go]

Sign-in data (`sesam/v2`, tables `auth_*`) lives in the same store; there is
no raw-SQL bridge (`store.DB()` is gone).[^commit-sesam-v2]

[^agents]: AGENTS.md, schema rule
[^repos-go]: internal/store/repos.go
[^commit-store-ablage]: Commit 1f6d990: refactor(store)!: keep the panel's data with ablage
[^store-test]: internal/store/store_test.go
[^commit-mail-ablage]: Commit c1ce22d: refactor(mail)!: keep the mail index with ablage
[^commit-sesam-v2]: Commit 20236ca: feat(auth)!: sign-in data in the panel's ablage store (sesam v2)
[^ownmail-decision]: Decision: E-mail moved to OwnMail
