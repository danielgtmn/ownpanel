---
type: Subsystem
title: Install, updates and root workers
description: install.sh and update.sh do everything that needs root; the unprivileged panel only drops validated request files for root workers.
resource: https://github.com/danielgtmn/ownpanel/blob/main/update.sh
tags: [install, update, systemd, privileges]
generated: { by: claude-code/claude-opus-5-5, at: 2026-11-30T23:55:00Z }
sources:
  - id: wiki-security
    resource: https://github.com/danielgtmn/ownpanel/blob/main/wiki/Security.md
    title: wiki/Security.md
  - id: update-sh
    resource: https://github.com/danielgtmn/ownpanel/blob/main/update.sh
    title: update.sh
  - id: updates-go
    resource: https://github.com/danielgtmn/ownpanel/blob/main/internal/panel/updates.go
    title: internal/panel/updates.go
  - id: commit-root-paths
    resource: https://github.com/danielgtmn/ownpanel/commit/d26b9cc
    title: "Commit d26b9cc: fix(install): keep root-managed paths out of the panel's data directory"
  - id: agents
    resource: https://github.com/danielgtmn/ownpanel/blob/main/AGENTS.md
    title: AGENTS.md, "Root stays out of the panel"
    last_modified: 2026-11-28
  - id: wiki-install
    resource: https://github.com/danielgtmn/ownpanel/blob/main/wiki/Installation.md
    title: wiki/Installation.md
---

# Rule

`ownpaneld` runs unprivileged. Anything that needs root goes through
`install.sh`/`update.sh` and the validated request files of the root workers
in `deploy/`.[^agents]

# Channels

**stable** (the `release` branch) and **nightly** (`main`); the installed
version and channel are recorded in `/etc/ownpanel/release`.[^wiki-install]

# Update flow

The panel writes a request into `/var/lib/ownpanel-update/requests`
(root:ownpanel, mode 1770). `ownpanel-update.path` starts the worker, which
accepts only files owned by `ownpanel`, takes a backup (`ownpaneld backup`, which
copies the database via `backup-db` as the data owner), keeps the previous binaries, health-checks after the
restart and rolls back on failure.[^wiki-security] [^update-sh] Status files are replaced atomically. A
run still "running" after 35 minutes is marked failed.[^updates-go]

Root-managed folders live outside `/var/lib/ownpanel`, so the `ownpanel` user
cannot trick root into changing ownership of arbitrary paths via symlinks.[^wiki-security] [^commit-root-paths]

# Units

`ownpaneld`, `ownpanel-caddy`, `ownpanel-build(-setup, -resolvers)`,
`ownpanel-apps(-runtime, -setup, -resolvers)`, `ownpanel-backup(.path,
.timer)`, `ownpanel-update(.path, .timer)`.

`ownpanel-mail` is gone: e-mail moved to OwnMail. An update stops and
disables it and removes its unit, but keeps `/var/lib/ownpanel-mail` and the
`ownpanel-mail` user and prints a notice; it also drops the old mail flags
from `OWNPANELD_ARGS` in `/etc/ownpanel/ownpaneld.env`, which `ownpaneld`
still accepts and ignores meanwhile. Releases keep a placeholder
`deploy/ownpanel-mail.service` without `ExecStart`, because the updaters of
versions with e-mail check for the file (`RELEASE_FILES`) and refuse a
release without it; a downgrade to a release with a real unit keeps its mail
service (`after_install_mail`, `scripts/mail-retire_test.sh`). See
[E-mail moved to OwnMail](/decisions/email-moved-to-ownmail.md).

Install and update changes are tested in a systemd container (fresh install,
upgrade from the current nightly, uninstall).

[^agents]: AGENTS.md, "Root stays out of the panel"
[^wiki-install]: wiki/Installation.md
[^wiki-security]: wiki/Security.md
[^update-sh]: update.sh
[^updates-go]: internal/panel/updates.go
[^commit-root-paths]: Commit d26b9cc: fix(install): keep root-managed paths out of the panel's data directory
