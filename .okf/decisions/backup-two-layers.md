---
type: Decision
title: Backups in two layers
description: Blob transport (depot) is a separate module from the backup format (internal/backup/repo), so storage backends and the backup format stay independent.
tags: [decision, backup]
generated: { by: claude-code/claude-opus-5-5, at: 2026-11-28T21:00:00Z }
sources:
  - id: issue-158
    resource: https://github.com/danielgtmn/ownpanel/issues/158
    title: Issue #158: Offsite backups to S3 and SFTP (Hetzner Storage Box)
  - id: depot
    resource: https://github.com/danielgtmn/depot
    title: depot module README
  - id: commit-backup-format
    resource: https://github.com/danielgtmn/ownpanel/commit/cc71d9a
    title: "Commit cc71d9a: feat(backup): encrypted, incremental backup format on depot"
  - id: agents
    resource: https://github.com/danielgtmn/ownpanel/blob/main/AGENTS.md
    title: AGENTS.md, "Parallel work and stacked PRs"
---

# Decision

Transport (put/get/list/delete on local, S3-compatible and SFTP storage) lives
in the separate `depot` module; the snapshot format with encryption,
deduplication, locks and prune lives in `internal/backup/repo`.[^issue-158] [^commit-backup-format]

# Why

A transport that knows nothing about ownpanel (no encryption, scheduling or
permissions) stays small, and the format can change on top of it without
touching storage backends.[^depot]

# Consequences

* Credentials never show up in depot's errors or logs.[^depot]
* The format in `internal/backup/repo` is stored data and frozen since its
  release; `testdata/v1` pins it, and changes need a design review.[^commit-backup-format] [^agents]

[^issue-158]: Issue #158: Offsite backups to S3 and SFTP (Hetzner Storage Box)
[^commit-backup-format]: Commit cc71d9a: feat(backup): encrypted, incremental backup format on depot
[^depot]: depot module README
[^agents]: AGENTS.md, "Parallel work and stacked PRs"
