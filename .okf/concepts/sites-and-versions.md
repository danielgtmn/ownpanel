---
type: Core Concept
title: Sites, versions and previews
description: A site is a named web property whose uploads become immutable versions; going live or back is an atomic symlink switch, and every kept version has a secret preview address.
tags: [sites, deploy, previews]
generated: { by: claude-code/claude-opus-5-5, at: 2026-11-29T21:00:00Z }
sources:
  - id: commit-unpack
    resource: https://github.com/danielgtmn/ownpanel/commit/9fbf89b
    title: "Commit 9fbf89b: fix(deploy): count ignored entries and check zip directory size first"
  - id: uploads-go
    resource: https://github.com/danielgtmn/ownpanel/blob/main/internal/panel/uploads.go
    title: internal/panel/uploads.go
  - id: wiki-redirects
    resource: https://github.com/danielgtmn/ownpanel/blob/main/wiki/Redirects.md
    title: wiki/Redirects.md
  - id: wiki-security
    resource: https://github.com/danielgtmn/ownpanel/blob/main/wiki/Security.md
    title: wiki/Security.md
  - id: wiki-api
    resource: https://github.com/danielgtmn/ownpanel/blob/main/wiki/API.md
    title: wiki/API.md
  - id: wiki-sites
    resource: https://github.com/danielgtmn/ownpanel/blob/main/wiki/Sites-and-Publishing.md
    title: wiki/Sites-and-Publishing.md
---

# Site

A site's id is its name. It has an owner, domains, and versions. A site
without any version answers 503. **Redirects** are a separate site-like object
for domains that forward instead of serving.[^wiki-sites] [^wiki-redirects]

A site is either static (files) or an **app** (a long-running server process,
see [Apps runtime](/subsystems/apps-runtime.md)); the kind can be changed
later, and a site keeps the versions of its earlier kind (listed, not
makeable live).[^wiki-sites] An app's versions are releases too (holding only a marker) and
come only from image builds; going live waits for the new version's health
check instead of being a plain symlink switch.[^wiki-sites]

# Versions

* An upload (zip or tar.gz, up to 512 MB) becomes an immutable release in
  `internal/deploy`. Unpacking uses `os.Root`, counts ignored entries against
  the limits, bounds the decompressed stream and stops on cancellation.[^wiki-sites] [^commit-unpack]
* `current` is a symlink to the live release: going live or back is one atomic
  switch, without a Caddy reload.[^wiki-sites]
* Ways in: web upload, `POST /api/sites/{name}/deployments`, one-time upload
  links (15 minutes, memory only[^uploads-go] [^wiki-security]), MCP `publish_files`, the
  [publish action](https://github.com/danielgtmn/ownpanel/tree/main/actions/publish),
  and server-side [builds](/subsystems/git-sources-and-runs.md).
* `?live=false` (or `live` on the MCP tools) adds a version without making it live.
* Retention: the newest 5 versions, plus always the live one and the one "go
  back" would return to.[^wiki-sites]

# Preview addresses

Every kept version has a preview at `<label>.<preview domain>`:[^wiki-sites] [^wiki-security]

* The label is 26 characters (130 bits), derived with a panel secret from site
  and version: no storage, reveals neither.
* Certificate-transparency logs make host names public, so the link also
  carries a 160-bit key, stored in a cookie for that one host on first visit
  and removed from the address bar. Without it: 403.
* One wildcard route, never a wildcard certificate. A certificate is requested
  only when a preview is first opened, after the panel confirms the name is a
  kept version.
* Pull request previews keep up to 10 per site, apart from the 5 versions.

See [Preview link secrecy](/decisions/preview-link-secrecy.md).

[^wiki-sites]: wiki/Sites-and-Publishing.md
[^wiki-redirects]: wiki/Redirects.md
[^commit-unpack]: Commit 9fbf89b: fix(deploy): count ignored entries and check zip directory size first
[^uploads-go]: internal/panel/uploads.go
[^wiki-security]: wiki/Security.md
