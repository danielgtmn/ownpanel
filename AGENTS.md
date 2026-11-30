# AGENTS.md

Guidance for AI coding agents (and people) working on ownpanel. The web
interface has its own rules in [`web/AGENTS.md`](web/AGENTS.md); read both
when you touch `web/`. User-facing documentation lives in [`wiki/`](wiki/)
and is copied to the GitHub wiki by a workflow: edit it there. Project
knowledge for maintainers (architecture, vocabulary, conventions and why
decisions were made) is in [`.okf/`](.okf/index.md); see
[Project knowledge](#project-knowledge-okf).

## What this is

ownpanel is a self-hosted hosting panel: `ownpaneld` (Go) keeps the desired
state in SQLite and drives Caddy through its admin socket; a React app
(embedded into the binary with the `webui` build tag) is the interface; an
MCP server exposes the same operations to AI agents. Static sites, builds
from Git repositories with previews, apps in containers, DNS via the Hetzner
Cloud API, redirects, users with two-factor sign-in, access tokens, the
GitHub connection, e-mail with its own mail server and groupware, and
encrypted offsite backups exist today; webmail and databases for apps are
planned (see the issues).

## Layout

```
cmd/ownpaneld/        entry point: flags, wiring, serve / backup / backup-target / restore / version and the services (mail, build-worker, app-service, …)
internal/panel/       the single place where operations and permission checks live
internal/api/         HTTP routes, one file per area, registered in api.go
internal/mcp/         MCP tools on top of internal/panel
internal/store/       data in ablage repositories (repos.go); legacy.go converts old DBs once
internal/caddy/       builds the full Caddy config and loads it
internal/deploy/      releases of a site (unpack, versions, make live)
internal/dns/         provider-neutral DNS + hetzner/ (Cloud API only)
internal/github/      GitHub App client (manifest, JWT, installations) + githubtest/
internal/gitsource/   fetching a commit from any Git host (SSH, HTTPS) without running git + gitsourcetest/
internal/backup/      the backup command; repo/ the encrypted format on a backup target (depot); target/ target settings, opening the store
internal/build/       builds of sites: shared types, the panel's client; worker/ is the build service
internal/apps/        apps of sites: shared types, the panel's client; worker/ is the app service
internal/appimage/    hands the image of an app from the build service to the app service
internal/mail/        the mail service ownpanel-mail (SMTP, IMAP, Sieve, calendars and contacts, mailbox MCP)
internal/mailsetup/   settings for mail programs and the Apple setup profile
internal/passwd/      argon2id password hashes and password rules, shared by panel and mail service
internal/sandbox/     what the build and app services need from the server (quota disk, filter probe, cgroups, Podman)
internal/webui/       serves the embedded web app
internal/timeouts/    time limits of the HTTP server (Caddy has its own in caddy/)
web/                  React app (see web/AGENTS.md)
deploy/               systemd units, Caddy bootstrap, the root update worker, the root setup of builds and apps
install.sh update.sh  install, upgrade, update and uninstall on a server
scripts/              dev.sh, smoke.sh, package.sh, commit-type.sh
actions/publish/      GitHub Action that publishes a folder to a site (bash, tar, curl, jq)
wiki/                 documentation (synced to the GitHub wiki)
website/              the ownpanel.dev site (static Astro, see website/README.md)
.okf/                 project knowledge bundle (Open Knowledge Format), see below
.claude/skills/       agent skills for this repository (okf, okf-validate)
```

## Rules that are easy to break

- **Permissions are checked only in `internal/panel`.** Every service method
  takes the acting `Actor`; HTTP and MCP only translate. Never add a check
  in a handler instead, and never skip one because a handler "already
  checked". A resource someone may not see answers "not found".
- **Untrusted input:** uploaded archives, DNS answers, release downloads and
  anything from the network. Follow the existing patterns (`os.Root`, size
  limits, strict validation, no shelling out with user input).
- **Secrets** (passwords, access tokens, provider tokens) never appear in
  logs, activity entries, API responses after creation, or error messages.
  Secrets stored in the database are sealed with
  [panzerschrank](https://github.com/danielgtmn/panzerschrank) and the key in
  `<data>/secret.key`; the purpose strings passed to `Seal`/`Open` are part
  of the stored format and must never change.
- **Root stays out of the panel.** `ownpaneld` runs unprivileged. Anything
  that needs root goes through `install.sh`/`update.sh` and the validated
  request files of the update worker.
- **New dependencies** need a good reason; prefer the standard library. Pin
  GitHub Actions to commit SHAs with a version comment.
- **Schema changes** are changes to the row structs in `internal/store/repos.go`;
  ablage only adds tables, fields and indexes. No joins: batch-load related
  rows. Never edit `internal/store/legacy/*.sql` (the old schema the
  one-time conversion starts from).
- **UI text** describes the effect for the person, never the technology
  (details in `web/AGENTS.md`).

## Commands

```sh
make test                      # go vet + go test
go test -race ./...            # what CI runs
cd web && npm ci && npm run lint && npm test -- --run && npm run build
scripts/dev.sh                 # Caddy + ownpaneld locally (8080/8443/8600)
INSECURE=1 scripts/smoke.sh    # end-to-end check against dev.sh
actions/publish/publish_test.sh  # the publish action against a real ownpaneld
cd website && npm ci && npm run build  # the ownpanel.dev site
make build                     # binary with the web app embedded
scripts/package.sh <version>   # release archives as CI builds them
uv run .claude/skills/okf-validate/scripts/okf_validate.py .okf --strict  # the .okf bundle (Python 3.11+, uv)
```

Node comes from nvm on the maintainer's machine: load it first
(`export NVM_DIR="$HOME/.nvm"; . "$NVM_DIR/nvm.sh"`).

Live tests run only with a build tag and credentials, e.g.
`HETZNER_TOKEN=… HETZNER_TEST_ZONE=… go test -tags live ./internal/dns/hetzner`
and `go test -tags caddy ./internal/caddy` (needs `bin/caddy`). The build
isolation tests need a server with builds set up: `go test -c -tags podman
./internal/build`, run as root there (see `wiki/Development.md`); the app
isolation tests likewise need a server with apps set up: `CGO_ENABLED=0 go
test -c -tags podman ./internal/apps`.

## Done means tested

Run the commands above for what you touched. For UI changes, run the app
(`make build`, then Caddy + `bin/ownpaneld` as in `scripts/dev.sh`) and click
through the flow in a browser, light and dark, desktop and 375 px. For
install and update changes, test in a systemd container. If something
could not be tested end to end, say so explicitly.

## Project knowledge (.okf)

[`.okf/`](.okf/index.md) is a knowledge bundle in the
[Open Knowledge Format](https://github.com/GoogleCloudPlatform/knowledge-catalog/tree/main/okf):
one markdown file per concept, with YAML frontmatter. It explains the
architecture, the vocabulary, the conventions and the reasons behind
decisions, and links to the code, this file and `wiki/`. When the bundle and
the code disagree, the code and this file win; fix the bundle.

- **Read** `.okf/index.md` first when you start on an unfamiliar area, then
  follow links only into what the task needs.
- **Keep it current:** a PR that changes a rule, a decision, a stored format
  or how a subsystem works updates the matching concept in the same PR (new
  `generated` date, `sources`, a dated line in `.okf/log.md`). Retired
  concepts get `status: deprecated` instead of being deleted.
- **Public repository:** no names of people, customers or private projects,
  no internal ids or local paths, and no security findings that are not
  fixed yet.
- **Tools:** the skills in `.claude/skills/` (`okf` to write and maintain,
  `okf-validate` to check; see `.claude/skills/README.md`). Before
  committing changes to the bundle run
  `uv run .claude/skills/okf-validate/scripts/okf_validate.py .okf --strict`.

## Git, pull requests, releases

- `main` is protected: pull requests only, merged with a **merge commit**
  (no squash or rebase). Required checks: `go`, `web`, `lint`, `build`,
  `commits`. CI skips jobs whose files did not change.
- **Conventional Commits** for every commit on `main` and every PR title
  (`feat:`, `fix:`, `perf:`, `docs:`, `chore:`, `ci:`, `refactor:`,
  `test:`, `build:`, optional scope and `!`). The `commits` check enforces it.
- Every merge to `main` that changes shipped files publishes the **nightly**
  prerelease. Merging `main` into `release` publishes a **stable** release;
  its version comes from the commits (`fix:` patch, `feat:` minor, `!` major).
- Planned work is tracked as GitHub issues labelled `area: …` and `type: …`;
  reference the issue in the PR (`Closes #n`).
- Update the wiki (and README where it covers the same) in the same PR as
  the behaviour it describes: the area's page, `wiki/API.md`, `wiki/MCP.md`.
  **Not `wiki/Roadmap.md`:** it is updated when a release is prepared (a PR
  into `main` before `main → release`), so feature PRs do not all change
  the same lines.
- **Agents may merge** a PR themselves (merge commit) once the required
  checks are green and an independent review has no important findings
  left. Merge as soon as a PR is ready: a PR that waits drifts. Stop and
  ask when checks fail, findings are open, or for `main → release`.

## Parallel work and stacked PRs

Several agents often work on one epic at once. Merge conflicts and
repeated rebases come from building on code that still changes, not from
Git. So:

- **Foundation first.** A PR that others build on (a format, a package
  API, a store schema) is reviewed, fixed and merged before work on top of
  it starts. Work in parallel only on parts that do not depend on each
  other.
- **Interfaces before code.** When parts are built in parallel anyway,
  write the contract into the issue first: Go signatures, JSON shapes,
  API routes, file formats. Nobody invents a format another PR also needs.
  A format that is frozen once released (anything stored, like the backup
  format) gets a design review on the issue before it is implemented.
- **One owner per file.** Each parallel task names the files it owns.
  Shared hot spots (`install.sh`, `update.sh`, `cmd/ownpaneld/main.go`,
  `wiki/API.md`, `wiki/MCP.md`, the area's wiki page) belong to one task;
  the others note what they need in their PR and it is added when merging.
- **Hide what is not finished.** Merge parts to `main` early and keep them
  out of sight (no navigation entry, no MCP tool) until the last part
  lands, instead of keeping a long branch.
- **If a stack is unavoidable,** one agent restacks the whole stack, bottom
  up, with `git rebase --onto <new base> <old base> <branch>` (or
  `--update-refs`), and `git config rerere.enabled true` helps with
  repeated conflicts. Merge the stack bottom up as soon as each layer is
  ready.
