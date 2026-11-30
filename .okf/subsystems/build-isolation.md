---
type: Subsystem
title: Build isolation
description: Untrusted build code runs in rootless Podman under the ownpanel-build user, behind a narrow socket, a packet filter, a quota disk and a seccomp profile.
resource: https://github.com/danielgtmn/ownpanel/tree/main/internal/build
tags: [builds, podman, isolation, security]
generated: { by: claude-code/claude-opus-5-5, at: 2026-11-30T23:55:00Z }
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
  - id: wiki-config
    resource: https://github.com/danielgtmn/ownpanel/blob/main/wiki/Configuration.md
    title: wiki/Configuration.md
  - id: pr-176
    resource: https://github.com/danielgtmn/ownpanel/pull/176
    title: "PR #176: feat(build): build app images from a repository"
  - id: worker-image-go
    resource: https://github.com/danielgtmn/ownpanel/blob/main/internal/build/worker/image.go
    title: internal/build/worker/image.go
  - id: wiki-sites
    resource: https://github.com/danielgtmn/ownpanel/blob/main/wiki/Sites-and-Publishing.md
    title: wiki/Sites-and-Publishing.md
  - id: issue-238
    resource: https://github.com/danielgtmn/ownpanel/issues/238
    title: "Issue #238: ready-made images as the source of an app"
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

# App images

A build of `Kind: image` makes the container image of an app (#142) from the
tree's Dockerfile or a preset (Astro with the Node adapter, Next.js).[^pr-176]

* **Which Dockerfile:** `Spec.Dockerfile` (the app setting chosen from the
  proposal's list of Dockerfiles in the repository) is used and nothing
  else; without it, the one in `Spec.Folder` (the linked source's folder),
  then the one at the root, then a preset. The context is always the whole
  tree, as `docker build -f apps/web/Dockerfile .` in a monorepo: the
  workspace's lock file and shared packages are there. No folder on the way
  to the file may be a link, so the path the runtime opens is the file that
  was checked. Uploaded source trees get no folder.[^worker-image-go] [^wiki-sites]

* The Dockerfile is read as Buildah's parser reads it and checked before
  anything runs. Refused: `RUN` options other than secret mounts, heredocs,
  parser directives, Git sources, stray carriage returns, and any reference
  to a local "transport" (`oci-archive:`, `dir:`, `containers-storage:`…).
  A word-level backstop runs on every line.
* Base images are pulled first into the build's own store. An image with
  `ONBUILD` triggers is refused. Then `podman build --pull=never` runs.
* **Why the isolated view:** the runtime reads local transports on the
  server even with `--pull=never`, and a parser difference could let one
  through. So every Podman command of an image build runs inside
  `podman unshare -- ownpaneld build-isolate`. That gives it a mount and
  process namespace of its own: the build disk is empty except the own
  slot, the service's runtime folder, home and `/tmp` are empty, and
  `/proc` shows only the build's own processes. No root, no new setuid
  helper.
* **Ready-made images (#238):** `Spec.From` names a registry image
  (`build.ValidFrom`, the FROM-line check plus no `scratch`). The build
  has no source tree (created with `HasSource`, `Source` refused), no
  variables, no cache; the worker writes `FROM <From>` into the control
  folder and the rest is the pipeline above (pull in the isolated view,
  ONBUILD refused, `--pull=never`). `Build.FromDigest` is the pinned
  digest, else the one `podman image inspect` reports for the pulled
  base; without one the build fails. Recipe `image`.[^issue-238]
* The image is handed to the app service as an OCI archive with
  uncompressed layers, so the 4 GB limit (`build.MaxImageBytes`,
  `MaxImageArchiveBytes`, equal to `apps.MaxImageArchiveBytes`) is also
  the unpacked size. The archive is checked (layout, SHA-256 of every
  file, diff IDs) on both sides and sent once. `podman save --format
  oci-archive` converts a Docker-format configuration (v2s2, most images on
  Docker Hub), so the archive's config digest differs from Podman's image
  ID: the build service then reads Podman's configuration of the built
  image (`ImageResult.ImageConfig`, its digest must be the ID) and
  `appimage.SameConfig` requires the archive's to say the same in OCI
  terms (diff IDs, run settings, history, times as instants; no field
  beyond the OCI spec). The archive's digest is the build's `ImageID`,
  which the app service loads and `HandOver` compares. A slot holds the image
  unpacked plus Podman's compressed archive (about 1.4×, so the default
  workspace is 6 GB), and the results area (default 4 GB) holds the
  uncompressed archive until the hand-over; `install.sh` scales both down
  on small build disks and grows an old 1 GB results area on upgrades when
  the disk has room.[^wiki-config]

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
[^pr-176]: PR #176: feat(build): build app images from a repository
[^issue-238]: Issue #238: ready-made images as the source of an app
[^wiki-config]: wiki/Configuration.md
