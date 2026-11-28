---
type: Subsystem
title: Apps runtime
description: Sites that run as a server process; each app version runs isolated in rootless Podman under ownpanel-apps, reachable only through Caddy.
resource: https://github.com/danielgtmn/ownpanel/tree/main/internal/apps
tags: [apps, podman, isolation]
status: draft
generated: { by: claude-code/claude-opus-5-5, at: 2026-11-28T21:00:00Z }
stale_after: 2027-01-31
sources:
  - id: issue-32
    resource: https://github.com/danielgtmn/ownpanel/issues/32
    title: Issue #32: apps in containers, with sub-issues #141–#148
  - id: wiki-security
    resource: https://github.com/danielgtmn/ownpanel/blob/main/wiki/Security.md
    title: wiki/Security.md
  - id: wiki-install
    resource: https://github.com/danielgtmn/ownpanel/blob/main/wiki/Installation.md
    title: wiki/Installation.md
  - id: wiki-config
    resource: https://github.com/danielgtmn/ownpanel/blob/main/wiki/Configuration.md
    title: wiki/Configuration.md
  - id: deploy-dir
    resource: https://github.com/danielgtmn/ownpanel/tree/main/deploy
    title: deploy/ (systemd units, incl. ownpanel-apps-runtime.service)
    last_modified: 2026-11-28
---

# Status

Epic #32, milestone v0.5.0. The runtime (#141, PR #157) and source folders
(#146) are merged; images (#142), app sites with version switching (#143),
runtime settings (#144), logs (#145) and persistent data (#147) follow.
Marked `draft` because the epic is still in progress.[^issue-32]

# Design

* Each app version runs in its own rootless Podman container as
  `ownpanel-apps`, with its own range of 65536 user ids.
* It listens on a 127.0.0.1 port that nftables (table `ownpanel_apps`) opens
  only to Caddy's user. Outbound it may reach the Internet but not this
  server, private ranges or port 25.
* The panel controls the service over a narrow socket: run a version from an
  image it already holds (limits, environment, port), stop, status, logs. The
  panel can never pass paths, mounts, Podman options, capabilities, networks
  or image references.[^wiki-security]
* Containers run under a separate `ownpanel-apps-runtime.service` that holds
  the delegated cgroup, so restarting or updating the app service does not stop
  running apps; on start the service adopts matching containers.[^deploy-dir] [^wiki-security]
* Crashed apps restart with back-off from 1 s to 5 min (crash loop reported).
  If the packet filter disappears, all apps pause until it returns. Desired
  state is kept on the app disk, so apps come back after a reboot without the
  panel.[^wiki-security]
* Per-version HTTP health checks report starting / healthy / unhealthy; a
  failed check restarts nothing by itself.[^wiki-security]
* Own fixed-size app disk with quotas, separate from the build disk; grows,
  never shrinks, kept on `--uninstall`. Install flags `--apps`, `--no-apps`,
  `--apps-disk`. Availability: `GET /api/apps/status`, Settings → Running apps.[^wiki-install] [^wiki-config]

[^issue-32]: Issue #32: apps in containers, with sub-issues #141–#148
[^wiki-security]: wiki/Security.md
[^deploy-dir]: deploy/ (systemd units, incl. ownpanel-apps-runtime.service)
[^wiki-install]: wiki/Installation.md
[^wiki-config]: wiki/Configuration.md
