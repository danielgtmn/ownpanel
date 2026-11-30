# Update Log

## 2026-11-30
* **Update**: apps runtime no longer a draft — the first version ships in v1.0.0; follow-ups in #237 and #148 — [Apps runtime](/subsystems/apps-runtime.md).
* **Update**: one variables editor for builds and running apps, with paste, a chosen file, a text view, and names from the repository's `.env.example` (the proposal sends names only, as `env_example`) — [Web UI](/subsystems/web-ui.md).
* **Update**: apps start again with Podman 5.2 and later — `podman run` gets a `TMPDIR` the apps' user ids can enter (the runtime's private `/tmp`); loading images keeps `TMPDIR` in the images area — [Apps runtime](/subsystems/apps-runtime.md).

## 2026-11-29
* **Update**: one table of area names, Add/Delete/Remove rules, headings of lists and states, focus on the page heading, the phone's top bar and drawer, links to the guide where the panel stops, activity entries linked (#218) — [UI patterns](/conventions/ui-patterns.md).
* **Update**: flaky `TestAppSettingsWithUnreadableVariables` (#226) — a drain goroutine from the setup let an old copy go while the test counted calls; habit for tests that count calls to fakes — [Testing](/conventions/testing.md).
* **Update**: app images of monorepos — the Dockerfile in the site's folder is used before the one at the root, or the one chosen in the app settings from the Dockerfiles the build settings proposal finds; the build context stays the whole repository — [Build isolation](/subsystems/build-isolation.md), [Apps runtime](/subsystems/apps-runtime.md).
* **Update**: groupware G4b, G5a, G5b and G7 — calendar sharing, scheduling (iMIP outside, `sched_jobs` inside, scheduling inbox, notification mail), rooms (`resource` kind, `NoSignIn()`), MCP per mailbox with its own OAuth server — [Mail service](/subsystems/mail-service.md).
* **Update**: a site's kind can change between files and app (#216) — `ChangeSiteKind` in `internal/panel/sitekind.go`; app versions are releases holding only the marker (`deploy.IsApp`), files stay served until the first app version is healthy, app → files deletes the app and its data — [Apps runtime](/subsystems/apps-runtime.md), [Sites, versions and previews](/concepts/sites-and-versions.md).
* **Update**: Settings as sub-pages with a side list and old links redirected, the mailbox page grouped with in-page links, a shared `UsedBy` for what uses a domain, disabled destructive buttons with a reason, People row actions in More (#214); the API sends what uses a domain as `uses: [{kind, name, domains}]` (also in a refused delete, code `in_use`) so the web app no longer parses text — [UI patterns](/conventions/ui-patterns.md).
* **Update**: e-mail setup without dead ends (#217) — `RowActions` with a More menu for list rows, section order by state, links that scroll to a setting; admins point the mail host at the server through their DNS connection (`PointMailHost`) — [UI patterns](/conventions/ui-patterns.md), [Mail service](/subsystems/mail-service.md).
* **Update**: first run with e-mail and builds/apps steps, no automatic redirect at the end, and a start page at `#/` with a getting-started list (#215) — [UI patterns](/conventions/ui-patterns.md).
* **Update**: dense pages (#212) and the site page as overview card plus tabs in the address (#213); address changes inside a page keep focus — [UI patterns](/conventions/ui-patterns.md).
* **Update**: every change refreshes the data on screen by itself (also after a failure) and resolves once it is fresh; the API marks saved-but-not-applied 502s with `not_applied` — [Web UI](/subsystems/web-ui.md).
* **Update**: re-check of #147 — names read count against a copy's budget, strict tree order, `app-data drop` after a restore — [Apps runtime](/subsystems/apps-runtime.md).
* **Update**: review of #147 — data stream format 1 (`files/`, `format-1`, `key-<key>`, `owners`), copies that cannot fail or explode, restores bound to the site's key and creation time — [Apps runtime](/subsystems/apps-runtime.md), [Backup](/subsystems/backup.md).
* **Update**: persistent data of apps (#147) — `/data` per app with a project quota set by root, pack/unpack in the app user's namespace, the `app-data` backup part and per-app restore — [Apps runtime](/subsystems/apps-runtime.md), [Backup](/subsystems/backup.md), [Project quotas for the data of apps](/decisions/app-data-project-quota.md).
* **Update**: failed changes from buttons and confirmations show their toast centrally through `meta.errorToast` — [Web UI](/subsystems/web-ui.md).
* **Update**: changes in the web app go through `useMutation`; finished mutations aren't kept (`gcTime: 0` by default), signing out doesn't refresh the data — [Web UI](/subsystems/web-ui.md).
* **Update**: the web app loads its data with TanStack Query; a change marks all queries as outdated, `request()` stays the transport, Normy, axios and GraphQL were left out — [Web UI](/subsystems/web-ui.md).
* **Update**: review of #144 — unreadable variables, secrets made plain, restart reads settings first, room for a settings copy, port kept when left out — [Apps runtime](/subsystems/apps-runtime.md).
* **Update**: port and variables of a running app (#144) — `app_envs`, the sealed variables' purpose, restarting the live version under a new instance name without downtime — [Apps runtime](/subsystems/apps-runtime.md), [Sealed secrets](/concepts/secrets.md).
* **Update**: review of #143 — in-flight hand-overs, `letGo` guard, switch holds the sync lock, preview upstream check, port rotation in the app service — [Apps runtime](/subsystems/apps-runtime.md).
* **Update**: sites that run as an app (#143) — site kind, app versions as releases plus `app_versions` rows, zero-downtime switching, Caddy routes and app previews, the reconcile loop — [Apps runtime](/subsystems/apps-runtime.md), [Sites, versions and previews](/concepts/sites-and-versions.md).
* **Update**: app images (#142) — Dockerfile check, base image pre-pull, the isolated view of each image build and the hand-over to the app service — [Build isolation](/subsystems/build-isolation.md).

## 2026-11-28
* **Update**: every concept's `sources` now point to public files, issues, pull requests and commits of the repository, and claims without such a source were removed or reworded to what the code shows — [index](/index.md).
* **Update**: the `okf` and `okf-validate` skills are vendored in `.claude/skills/` and `AGENTS.md` says when to update this bundle — [Documentation](/conventions/documentation.md), [Component map](/architecture/components.md).
* **Creation**: first version of the bundle, distilled from `AGENTS.md`, the wiki, the code at commit `f82a557` and the commit history — [index](/index.md).
* **Note**: the bundle describes the repository at `f82a557`, where the apps runtime, mailbox restore and backup follow-ups are merged and the panel tests run in 5 shards — [Apps runtime](/subsystems/apps-runtime.md), [Testing](/conventions/testing.md).
