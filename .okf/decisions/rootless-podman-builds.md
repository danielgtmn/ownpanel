---
type: Decision
title: Rootless Podman for builds and apps
description: Untrusted build and app code runs in rootless Podman under dedicated users, controlled through narrow sockets the panel cannot use to pass paths, mounts or options.
tags: [decision, builds, apps, security]
generated: { by: claude-code/claude-opus-5-5, at: 2026-11-28T21:00:00Z }
sources:
  - id: issue-58
    resource: https://github.com/danielgtmn/ownpanel/issues/58
    title: "Issue #58: Build static sites on the server"
  - id: commit-build-service
    resource: https://github.com/danielgtmn/ownpanel/commit/7321477
    title: "Commit 7321477: feat(build): build service with rootless Podman, a quota-limited build disk and a network guard"
  - id: commit-app-service
    resource: https://github.com/danielgtmn/ownpanel/commit/ec098c4
    title: "Commit ec098c4: feat(apps): app service that runs apps isolated with rootless Podman"
  - id: commit-sandbox
    resource: https://github.com/danielgtmn/ownpanel/commit/186cd57
    title: "Commit 186cd57: refactor(build): move the host checks of the build service into internal/sandbox"
  - id: wiki-security
    resource: https://github.com/danielgtmn/ownpanel/blob/main/wiki/Security.md
    title: wiki/Security.md
---

# Decision

Builds (epic #58) and apps (epic #32) run in rootless Podman containers under
`ownpanel-build` and `ownpanel-apps`.[^issue-58] [^commit-build-service] [^commit-app-service]

# Why

No root for untrusted code, per-container namespaces and limits, and a
socket interface narrow enough that even a compromised panel cannot ask the
service to mount host paths or run arbitrary images.[^wiki-security]

# Consequences

* Host checks (quota disk, filter probe, delegated cgroup, Podman config)
  are shared in `internal/sandbox`.[^commit-sandbox]
* The service process itself cannot use NoNewPrivileges (rootless Podman needs
  set-user-ID helpers); containers get it instead, plus a seccomp profile.[^wiki-security]
* Per-app id ranges cost extra image disk space: an image an app runs takes
  its full size once more for that app.[^wiki-security]

See [Build isolation](/subsystems/build-isolation.md) and
[Apps runtime](/subsystems/apps-runtime.md).

[^issue-58]: Issue #58: Build static sites on the server
[^commit-build-service]: Commit 7321477: feat(build): build service with rootless Podman, a quota-limited build disk and a network guard
[^commit-app-service]: Commit ec098c4: feat(apps): app service that runs apps isolated with rootless Podman
[^wiki-security]: wiki/Security.md
[^commit-sandbox]: Commit 186cd57: refactor(build): move the host checks of the build service into internal/sandbox
