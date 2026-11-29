---
type: Decision
title: Project quotas for the data of apps
description: Each app's /data is limited by an ext4 project quota on the existing app disk, set by root from limits the app service asks for, instead of a loop image per app or a FUSE layer.
tags: [decision, apps, security]
generated: { by: claude-code/claude-opus-5-5, at: 2026-11-29T13:30:00Z }
sources:
  - id: issue-147
    resource: https://github.com/danielgtmn/ownpanel/issues/147
    title: "Issue #147: persistent data for apps (design comment on the issue)"
  - id: wiki-security
    resource: https://github.com/danielgtmn/ownpanel/blob/main/wiki/Security.md
    title: wiki/Security.md
---

# Decision

The data folder of every app is a directory on the app disk with a project
quota of its own (project 2000 + slot). Root sets the quotas from the
limits the app service writes into a file; their sum is capped by
`OWNPANEL_APPS_DATA_SIZE`.[^issue-147]

# Why

The app disk already is a reserved ext4 file system with project quotas;
a project cannot be changed from inside a user namespace and links across
projects fail, so the limit holds against the app. A limit changes with
`setquota`, without unmounting or resizing. A loop image per app would
need root-made mounts per app; fuse-overlayfs or any helper serving file
access for all apps as the app user would be one flaw away from every
app's data.[^wiki-security]

# Consequences

* The app service cannot set limits itself; it waits until statfs shows
  the limit before it starts a version.[^wiki-security]
* Reading and writing the data for backups runs in the app user's
  namespace, never as root.[^wiki-security]

[^issue-147]: Issue #147: persistent data for apps (design comment on the issue)
[^wiki-security]: wiki/Security.md
