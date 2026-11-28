---
type: Subsystem
title: Build isolation
description: Untrusted build code runs in rootless Podman under the ownpanel-build user, behind a narrow socket, a packet filter, a quota disk and a seccomp profile.
resource: https://github.com/danielgtmn/ownpanel/tree/main/internal/build
tags: [builds, podman, isolation, security]
generated: { by: claude-code/claude-opus-5-5, at: 2026-11-28T21:00:00Z }
sources:
  - id: wiki-install
    resource: https://github.com/danielgtmn/ownpanel/blob/main/wiki/Installation.md
    title: wiki/Installation.md
  - id: wiki-dev
    resource: https://github.com/danielgtmn/ownpanel/blob/main/wiki/Development.md
    title: wiki/Development.md
  - id: wiki-security
    resource: https://github.com/danielgtmn/ownpanel/blob/main/wiki/Security.md
    title: wiki/Security.md
---

# Design

* Each build runs in its own rootless Podman container as `ownpanel-build`;
  the panel never runs builds as root.[^wiki-security]
* The panel talks to the build service only over a Unix socket that can pick a
  digest-pinned image **by name** but never pass a path, mount, image
  reference or Podman option. The container command line is fixed text.
* Containers: no extra capabilities, no-new-privileges, read-only root, own
  namespaces, memory/CPU/process limits, and a seccomp profile (derived from
  Podman's default) that blocks creating namespaces. Images come from a pinned
  list (`node-24`, `node-22`) and are never pulled at build time.
* `install.sh`/`update.sh` and a root setup unit create a fixed-size,
  fully allocated build disk with per-build/per-cache limits and an nftables
  filter for the build user (no server addresses, loopback, private,
  link-local, metadata, port 25). No filter, no builds.
* Builds get their own `resolv.conf` with upstream resolvers the filter
  allows (`ownpanel-build-resolvers.path` follows changes), because the
  systemd-resolved stub on 127.0.0.53 is blocked.[^wiki-install]
* On by default on Debian 12+ / Ubuntu 24.04+ (`install.sh --no-builds` turns
  it off). Availability: Settings → Building sites, `GET /api/builds/status`.[^wiki-install]

Host checks shared with the app service live in `internal/sandbox`.

# Known limits

Builds can reach the Internet (package registries need it). Where AppArmor
blocks user namespaces, builds report "unavailable" rather than running
unprotected.[^wiki-security]

# Testing

Hostile-build tests (`-tags podman`, run as root on a prepared server) try to
read the secret key, reach the panel and private addresses, fork-bomb, fill
the disk, ignore time limits and outlive the service.[^wiki-dev]

[^wiki-security]: wiki/Security.md
[^wiki-install]: wiki/Installation.md
[^wiki-dev]: wiki/Development.md
