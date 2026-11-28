---
type: Convention
title: Security patterns
description: Recurring rules for untrusted input, secrets, child processes and rate limits that every change is expected to follow.
tags: [security, conventions]
generated: { by: claude-code/claude-opus-5-5, at: 2026-11-28T21:00:00Z }
sources:
  - id: commit-hostile-git
    resource: https://github.com/danielgtmn/ownpanel/commit/3ab104b
    title: "Commit 3ab104b: fix(sites): bound the work a hostile repository or Git server can cause"
  - id: commit-resolve-branch
    resource: https://github.com/danielgtmn/ownpanel/commit/f29d79e
    title: "Commit f29d79e: fix(sites): limit Git connections and resolve the branch after a notification"
  - id: commit-field-wins
    resource: https://github.com/danielgtmn/ownpanel/commit/dc65d8c
    title: "Commit dc65d8c: fix(email): admin changes win only over the same field"
  - id: key-go
    resource: https://github.com/danielgtmn/ownpanel/blob/main/internal/backup/repo/key.go
    title: internal/backup/repo/key.go
  - id: child-go
    resource: https://github.com/danielgtmn/ownpanel/blob/main/cmd/ownpaneld/backuptarget_child.go
    title: cmd/ownpaneld/backuptarget_child.go
  - id: procattr-go
    resource: https://github.com/danielgtmn/ownpanel/blob/main/cmd/ownpaneld/procattr_linux.go
    title: cmd/ownpaneld/procattr_linux.go
  - id: backupworker-go
    resource: https://github.com/danielgtmn/ownpanel/blob/main/cmd/ownpaneld/backupworker.go
    title: cmd/ownpaneld/backupworker.go
  - id: wiki-backup
    resource: https://github.com/danielgtmn/ownpanel/blob/main/wiki/Backup-and-Restore.md
    title: wiki/Backup-and-Restore.md
  - id: auth-go
    resource: https://github.com/danielgtmn/ownpanel/blob/main/internal/panel/auth.go
    title: internal/panel/auth.go
  - id: agents
    resource: https://github.com/danielgtmn/ownpanel/blob/main/AGENTS.md
    title: AGENTS.md, "Rules that are easy to break"
    last_modified: 2026-11-28
  - id: wiki-security
    resource: https://github.com/danielgtmn/ownpanel/blob/main/wiki/Security.md
    title: wiki/Security.md
---

# Untrusted input

Uploaded archives, DNS answers, release downloads, Git servers, IMAP servers,
webhooks, backup snapshots: anything from the network. Use `os.Root`, size and
count limits, strict validation, and never shell out with user input.[^agents]
Bound every loop a remote side controls (bytes, entries, time, depth) and
refuse the server's own and private addresses where the panel connects out.[^commit-hostile-git] [^commit-resolve-branch] [^wiki-security]

# Don't trust the notification

A webhook or event says *something* changed; the panel looks up the current
truth itself (where a branch points, the newest change timestamp) and ignores
anything older than what it already knows.[^commit-resolve-branch] [^commit-field-wins]

# Secrets

See [Sealed secrets](/concepts/secrets.md). Secret types implement redaction
(`fmt.Formatter`, `slog.LogValuer`), for example `RecoveryKey`.[^key-go] Backup
settings and keys reach the child process on its stdin, and the child gets a
fixed, minimal environment.[^child-go]

# Child processes and privileges

`childAttr()` gives every child its own session and `Pdeathsig` `SIGTERM` (so
it can release locks).[^procattr-go] Code that drops privileges refuses uid 0
**and** gid 0.[^backupworker-go] [^child-go] Root reads panel-writable folders
only through a child running as the panel user.[^wiki-backup]

# Answers that leak nothing

"Not found" for what someone may not see, a uniform 400 for any webhook
failure, "Wrong name or password." for any sign-in failure, and a password
reset for a foreign address answered as if it were unknown.[^agents] [^wiki-security] [^auth-go]

[^agents]: AGENTS.md, "Rules that are easy to break"
[^commit-hostile-git]: Commit 3ab104b: fix(sites): bound the work a hostile repository or Git server can cause
[^commit-resolve-branch]: Commit f29d79e: fix(sites): limit Git connections and resolve the branch after a notification
[^wiki-security]: wiki/Security.md
[^commit-field-wins]: Commit dc65d8c: fix(email): admin changes win only over the same field
[^key-go]: internal/backup/repo/key.go
[^child-go]: cmd/ownpaneld/backuptarget_child.go
[^procattr-go]: cmd/ownpaneld/procattr_linux.go
[^backupworker-go]: cmd/ownpaneld/backupworker.go
[^wiki-backup]: wiki/Backup-and-Restore.md
[^auth-go]: internal/panel/auth.go
