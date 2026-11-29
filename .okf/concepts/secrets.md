---
type: Core Concept
title: Sealed secrets and purpose strings
description: Secrets in the database are sealed with panzerschrank and <data>/secret.key; the purpose string of each kind is part of the stored format and must never change.
tags: [secrets, security, storage-format]
generated: { by: claude-code/claude-opus-5-5, at: 2026-11-28T21:00:00Z }
sources:
  - id: agents
    resource: https://github.com/danielgtmn/ownpanel/blob/main/AGENTS.md
    title: AGENTS.md, secrets rule
    last_modified: 2026-11-28
  - id: purpose-dns
    resource: https://github.com/danielgtmn/ownpanel/blob/main/internal/panel/dns.go
    title: internal/panel/dns.go
  - id: purpose-mail
    resource: https://github.com/danielgtmn/ownpanel/blob/main/internal/panel/mail.go
    title: internal/panel/mail.go
  - id: purpose-previews
    resource: https://github.com/danielgtmn/ownpanel/blob/main/internal/panel/previews.go
    title: internal/panel/previews.go
  - id: purpose-mailfilter
    resource: https://github.com/danielgtmn/ownpanel/blob/main/internal/panel/mailfilter.go
    title: internal/panel/mailfilter.go
  - id: purpose-mailaccounts
    resource: https://github.com/danielgtmn/ownpanel/blob/main/internal/panel/mailaccounts.go
    title: internal/panel/mailaccounts.go
  - id: purpose-buildsettings
    resource: https://github.com/danielgtmn/ownpanel/blob/main/internal/panel/buildsettings.go
    title: internal/panel/buildsettings.go
  - id: purpose-gitsource
    resource: https://github.com/danielgtmn/ownpanel/blob/main/internal/panel/gitsource.go
    title: internal/panel/gitsource.go
  - id: purpose-github
    resource: https://github.com/danielgtmn/ownpanel/blob/main/internal/panel/github.go
    title: internal/panel/github.go
  - id: purpose-backups
    resource: https://github.com/danielgtmn/ownpanel/blob/main/internal/panel/backups.go
    title: internal/panel/backups.go
  - id: purpose-worker
    resource: https://github.com/danielgtmn/ownpanel/blob/main/internal/backup/worker/worker.go
    title: internal/backup/worker/worker.go
  - id: purpose-repo
    resource: https://github.com/danielgtmn/ownpanel/blob/main/internal/backup/repo/repo.go
    title: internal/backup/repo/repo.go
  - id: purpose-appsettings
    resource: https://github.com/danielgtmn/ownpanel/blob/main/internal/panel/appsettings.go
    title: internal/panel/appsettings.go
  - id: purpose-target
    resource: https://github.com/danielgtmn/ownpanel/blob/main/cmd/ownpaneld/backuptarget.go
    title: cmd/ownpaneld/backuptarget.go
---

# Rule

Passwords, access tokens and provider tokens never appear in logs, activity
entries, API responses after creation, or error messages. Secrets stored in
the database are sealed with
[panzerschrank](https://github.com/danielgtmn/panzerschrank) and the key in
`<data>/secret.key` (mode 0600). The purpose passed to `Seal`/`Open` is
authenticated data: **changing it makes existing values unreadable**.[^agents]

# Purpose strings in use

| Constant | Value |
|----------|-------|
| `secretPurpose` (DNS) | `ownpanel dns connection token` |
| `dkimPurpose` | `ownpanel dkim key` |
| `previewSecretPurpose` | `ownpanel preview secret` |
| `blocklistPurpose` | `ownpanel blocklist zone` |
| `appPasswordKeyPurpose` | `ownpanel mail app password key` |
| `gitDeployKeyPurpose` | `ownpanel git deploy key` |
| `gitNotifyPurpose` | `ownpanel git notification secret` |
| `buildVariablesPurpose` | `ownpanel site build variables` |
| `appVariablesPurpose` | `ownpanel app variables` |
| `backupCredentialsPurpose` | `ownpanel/backup/target-credentials` |
| `backupKeyPurpose` | `ownpanel/backup/recovery-key` |
| `githubKeyPurpose` | `ownpanel github app private key` |
| `githubWebhookPurpose` | `ownpanel github app webhook secret` |
| `githubClientPurpose` | `ownpanel github app client secret` |
| `JobPurpose` (`internal/backup/worker`) | `ownpanel/backup/worker-job` |
| `recoveryKeyPurpose` (`cmd/ownpaneld/backuptarget.go`) | `ownpanel/backup-target/recovery-key` |
| `configPurpose` (`internal/backup/repo`, followed by the repository id) | `ownpanel-backup/v1/config/<id>` |

[^purpose-dns] [^purpose-mail] [^purpose-previews] [^purpose-mailfilter] [^purpose-mailaccounts] [^purpose-buildsettings] [^purpose-gitsource] [^purpose-github] [^purpose-backups] [^purpose-appsettings] [^purpose-worker] [^purpose-repo] [^purpose-target]
A new kind of secret gets a **new** purpose string.

[^agents]: AGENTS.md, secrets rule
[^purpose-dns]: Purpose constant in internal/panel/dns.go
[^purpose-mail]: Purpose constant in internal/panel/mail.go
[^purpose-previews]: Purpose constant in internal/panel/previews.go
[^purpose-mailfilter]: Purpose constant in internal/panel/mailfilter.go
[^purpose-mailaccounts]: Purpose constant in internal/panel/mailaccounts.go
[^purpose-buildsettings]: Purpose constant in internal/panel/buildsettings.go
[^purpose-gitsource]: Purpose constant in internal/panel/gitsource.go
[^purpose-github]: Purpose constant in internal/panel/github.go
[^purpose-backups]: Purpose constant in internal/panel/backups.go
[^purpose-appsettings]: Purpose constant in internal/panel/appsettings.go
[^purpose-worker]: Purpose constant in internal/backup/worker/worker.go
[^purpose-repo]: Purpose constant in internal/backup/repo/repo.go
[^purpose-target]: Purpose constant in cmd/ownpaneld/backuptarget.go
