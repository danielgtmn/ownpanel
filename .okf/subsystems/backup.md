---
type: Subsystem
title: Backups and restore
description: Local archives plus encrypted, deduplicated offsite snapshots to S3-compatible storage or SFTP, run by a root worker with an unprivileged child, with restore of a server, a site version or one mailbox.
resource: https://github.com/danielgtmn/ownpanel/tree/main/internal/backup
tags: [backup, restore, encryption, storage-format]
generated: { by: claude-code/claude-opus-5-5, at: 2026-11-30T23:30:00Z }
sources:
  - id: manifest-go
    resource: https://github.com/danielgtmn/ownpanel/blob/main/internal/backup/repo/manifest.go
    title: internal/backup/repo/manifest.go
  - id: repo-go
    resource: https://github.com/danielgtmn/ownpanel/blob/main/internal/backup/repo/repo.go
    title: internal/backup/repo/repo.go
  - id: identity-go
    resource: https://github.com/danielgtmn/ownpanel/blob/main/internal/backup/repo/identity.go
    title: internal/backup/repo/identity.go
  - id: commit-backup-format
    resource: https://github.com/danielgtmn/ownpanel/commit/cc71d9a
    title: "Commit cc71d9a: feat(backup): encrypted, incremental backup format on depot"
  - id: child-go
    resource: https://github.com/danielgtmn/ownpanel/blob/main/cmd/ownpaneld/backuptarget_child.go
    title: cmd/ownpaneld/backuptarget_child.go
  - id: commit-mail-owner
    resource: https://github.com/danielgtmn/ownpanel/commit/f4f76c4
    title: "Commit f4f76c4: fix(backup): read the mail data as its owner, never as root"
  - id: restore-go
    resource: https://github.com/danielgtmn/ownpanel/blob/main/cmd/ownpaneld/restore.go
    title: cmd/ownpaneld/restore.go
  - id: wiki-backup
    resource: https://github.com/danielgtmn/ownpanel/blob/main/wiki/Backup-and-Restore.md
    title: wiki/Backup-and-Restore.md
  - id: backups-go
    resource: https://github.com/danielgtmn/ownpanel/blob/main/internal/panel/backups.go
    title: internal/panel/backups.go (default schedule and retention)
---

# Layers

| Layer | Where | Job |
|-------|-------|-----|
| Transport | [depot](https://github.com/danielgtmn/depot) module | put/get/list/delete blobs: local, S3-compatible, SFTP. No encryption, no app logic, credentials never in URLs |
| Format | `internal/backup/repo` | snapshots, parts, pages, deduplicated encrypted objects, locks, prune, check, restore |
| Producers | `internal/backup` | `WriteTree`, mail, local `tar.gz` (`ownpaneld backup`) |
| Targets | `internal/backup/target`, `cmd/ownpaneld` | `backup-target init|run|list|prune|check`, `restore` |
| Scheduling | `internal/panel/backups.go`, `internal/backup/worker` | admin API, root worker, alert mail |

See [Backups in two layers](/decisions/backup-two-layers.md).[^commit-backup-format]

# Format v1 (frozen)

* A snapshot is a small manifest listing parts (`ownpanel.db`, `secret.key`,
  `sites`, `caddy`, `mail-tls`, `mail`); each part lists pages of entries in
  tree order, split at content-defined boundaries; pages are ordinary
  deduplicated objects, so restore, check and prune stream them.[^repo-go]
* Everything is sealed with panzerschrank under keys derived (HKDF-SHA256)
  from a random data key; the data key is sealed under the **recovery key**,
  which is shown once and is independent of `secret.key`. Object names are an
  HMAC of the content, so equal content is stored once.[^repo-go] [^wiki-backup]
* The cache key includes ctime and inode, carried in PAX records
  `OWNPANEL.ctime`/`OWNPANEL.ino`.[^identity-go]
* Modification times are clamped to 1677–2262.[^manifest-go]
* Default retention keeps 7 daily, 4 weekly, 6 monthly snapshots.[^backups-go]

The format is stored data: changes need a design review first
([Parallel work](/conventions/git-and-prs.md)).

# Data of apps

The part `app-data` (with the sites) holds `app-data/<app>/` and
`app-data/<app>/{files/…, format-1, incomplete?, key-<key>, owners}`
(container ids, owners are not kept by the format
otherwise). It comes from the app service, which reads each app's folder
as the app user; every entry is checked (`appdata.Check`) before it is
written. A whole-server restore leaves it out; one app's data comes back
through the panel or `ownpaneld restore-app-data`.[^wiki-backup]

# Databases

The part `databases` (with the sites) holds each database as its dump,
never its files: `databases/<name>/dump/NNNNNNNN` pieces of at most 8 MB,
`engine-`, `format-1`, `key-` and `size-<bytes>` last (only when the dump
ended with `io.EOF` of its source; a cut stream is an error). The data of apps leaves databases out; a
whole-server restore leaves the part out; one database is restored from
the panel ([Databases](/subsystems/databases.md)).[^wiki-backup]

# Privilege separation

The panel writes one sealed `job` file into the worker's request folder.
The root worker reads it through a child running as the panel's user, refuses
unknown fields, and runs network and encryption work as the unprivileged
`ownpanel-backup` user.[^wiki-backup] Requests and data reach that child on its
stdin.[^child-go] Mail data is read as the mail directory's owner, never as
root.[^commit-mail-owner]

# Recovery key

`GET /api/backups/recovery-key` works only for password sign-ins; every view
writes `backup.recovery_key_shown` (without the key). The web page keeps
showing the key until the server confirms it was saved.[^wiki-backup]

# Restore

* Whole server: `ownpaneld restore -target … -snapshot <id|latest>`; refuses
  to run while the services run; `-move-aside` keeps existing data.[^restore-go] [^wiki-backup]
* Site version: becomes a new, not-live version, unpacked like an upload.
* One mailbox: rebuilt as an export zip and imported into a dated folder;
  nothing existing is overwritten.

Restore treats everything from the target as untrusted: it writes only below
the folder an entry belongs in, never below a link, only under names the list
of files promised, and refuses links that lead outside their part.[^wiki-backup]

[^commit-backup-format]: Commit cc71d9a: feat(backup): encrypted, incremental backup format on depot
[^repo-go]: internal/backup/repo/repo.go
[^wiki-backup]: wiki/Backup-and-Restore.md
[^identity-go]: internal/backup/repo/identity.go
[^manifest-go]: internal/backup/repo/manifest.go
[^backups-go]: internal/panel/backups.go (default schedule and retention)
[^child-go]: cmd/ownpaneld/backuptarget_child.go
[^commit-mail-owner]: Commit f4f76c4: fix(backup): read the mail data as its owner, never as root
[^restore-go]: cmd/ownpaneld/restore.go
