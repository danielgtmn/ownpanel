---
type: Subsystem
title: Git sources, runs and builds
description: A site can be linked to a GitHub repository (via a GitHub App) or any Git host (via a deploy key); pushes create runs that build and publish through the normal publish path.
tags: [github, git, builds, runs, webhooks]
generated: { by: claude-code/claude-opus-5-5, at: 2026-11-28T21:00:00Z }
sources:
  - id: wiki-sites
    resource: https://github.com/danielgtmn/ownpanel/blob/main/wiki/Sites-and-Publishing.md
    title: wiki/Sites-and-Publishing.md
  - id: wiki-security
    resource: https://github.com/danielgtmn/ownpanel/blob/main/wiki/Security.md
    title: wiki/Security.md
  - id: commit-resolve-branch
    resource: https://github.com/danielgtmn/ownpanel/commit/f29d79e
    title: "Commit f29d79e: fix(sites): limit Git connections and resolve the branch after a notification"
  - id: wiki-github
    resource: https://github.com/danielgtmn/ownpanel/blob/main/wiki/GitHub.md
    title: wiki/GitHub.md
  - id: wiki-git
    resource: https://github.com/danielgtmn/ownpanel/blob/main/wiki/Git-Repositories.md
    title: wiki/Git-Repositories.md
---

# Vocabulary

* **Site source**: the link from a site to a repository, branch and optional
  folder. At most one per site. Kinds: GitHub (App) and Git (deploy key).
* **Run**: one build attempt of a commit for a site. The last 30 per site are
  kept; a newer push marks a waiting run as skipped.
* **Build**: `BuildSite` sends the source to the build service, waits (time
  limit, cancellation) and publishes the output like an upload. A failed,
  cancelled or timed-out build never adds a version. One build per site at a
  time.[^wiki-sites] [^wiki-github]

# Linking

* **GitHub App**, created from a manifest inside the panel; one App per GitHub
  account or organisation, any number of them. Keys and secrets are sealed;
  repository access uses short-lived tokens limited to one repository and
  read-only.[^wiki-github] [^wiki-security]
* **Deploy key** for any other host (GitLab, Gitea, Forgejo, Codeberg,
  Bitbucket, …): an Ed25519 key per site over SSH with the server key pinned
  on first contact, or HTTPS for public repositories.[^wiki-git] See
  [Git fetch inside the panel](/decisions/git-fetch-in-process.md).

# Notifications

`POST /api/github/webhook` is matched before the session/CSRF layer and checks
content type, 5 MB size, rate limits, App, constant-time signature, delivery id
and strict JSON; every failure answers the same 400. Notifications only say a
branch changed: the panel asks the repository where the branch points and
builds **that** commit, so a replayed body cannot queue an old commit.[^wiki-security] [^commit-resolve-branch]

# Builds and previews

Build settings (command, output folder, sealed variables) are stored per site;
secret values are never returned. Suggestions come from detecting common
generators and workspaces (pnpm, npm/Yarn/Bun workspaces, Turborepo). A source
folder (`build.CleanFolder`: clean relative path, no `..`, no leading `-`, no
`.git`) selects a package; builds still run from the repository root.
Pull requests get non-live preview builds; forks are off by default and,
when on, get no variables and an empty cache.[^wiki-github]

[^wiki-sites]: wiki/Sites-and-Publishing.md
[^wiki-github]: wiki/GitHub.md
[^wiki-security]: wiki/Security.md
[^wiki-git]: wiki/Git-Repositories.md
[^commit-resolve-branch]: Commit f29d79e: fix(sites): limit Git connections and resolve the branch after a notification
