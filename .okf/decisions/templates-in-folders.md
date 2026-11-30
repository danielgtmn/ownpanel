---
type: Decision
title: App templates as folders compiled into the binary
description: App templates are one folder each under templates/ (template.json, icon.svg, README.md), embedded into ownpaneld and validated all or nothing, instead of a downloadable catalog.
tags: [decision, apps, templates]
generated: { by: claude-code/claude-opus-5-5, at: 2026-11-30T23:59:59Z }
sources:
  - id: issue-243
    resource: https://github.com/danielgtmn/ownpanel/issues/243
    title: "Issue #243: app templates"
  - id: templates-go
    resource: https://github.com/danielgtmn/ownpanel/blob/main/templates/templates.go
    title: templates/templates.go
  - id: templates-readme
    resource: https://github.com/danielgtmn/ownpanel/blob/main/templates/README.md
    title: templates/README.md
  - id: panel-templates
    resource: https://github.com/danielgtmn/ownpanel/blob/main/internal/panel/templates.go
    title: internal/panel/templates.go
  - id: issue-260
    resource: https://github.com/danielgtmn/ownpanel/issues/260
    title: "Issue #260: installing a template waits longer than the web server answers"
  - id: panel-templateinstalls
    resource: https://github.com/danielgtmn/ownpanel/blob/main/internal/panel/templateinstalls.go
    title: internal/panel/templateinstalls.go
  - id: store-templateinstalls
    resource: https://github.com/danielgtmn/ownpanel/blob/main/internal/store/templateinstalls.go
    title: internal/store/templateinstalls.go
  - id: wiki-app-templates
    resource: https://github.com/danielgtmn/ownpanel/blob/main/wiki/App-Templates.md
    title: wiki/App-Templates.md
---

# Decision

Each app template is a folder `templates/<id>/` with `template.json`,
`icon.svg` and `README.md`. The `templates` package embeds every folder
into the binary and validates the whole catalog when it is loaded; the
tests load every folder, so a template that does not validate never
ships.[^templates-go] [^templates-readme]

# Why

* Adding a template is adding a folder, reviewed like code; nothing else
  in the repository changes.[^issue-243]
* A catalog fetched from elsewhere would be untrusted input that decides
  which images run and which variables apps get; compiled in, it is as
  trusted as the code and versioned with the panel that installs it.
* JSON with unknown fields refused keeps the format strict without a new
  dependency.

# Consequences

* Validation follows the panel's own rules (variable names and reserved
  names from `apps.ValidEnvName`/`apps.ReservedEnv`, the health check's
  `apps.HealthCheck.Validate`, `build.ValidFrom` for the image, engines and
  majors from `dbengine`), so a template that passes installs.[^templates-go]
* Images name a version tag, never `latest`; "fetch again" stays on that
  line.
* Icons are an allowlist of SVG shape elements and attributes parsed as
  XML (no href, styles, scripts, entities or outside references).
* Images that start as root and switch users cannot run as an app (no
  privileges); a template's optional `user` ("UID:GID", 1 to 65535 each,
  never root) starts the app as that user instead.[^templates-go]
* Database links give either the whole connection `url` or its separate
  fields. The URL form works only for clients that honour `?host=` with
  `localhost` as the host; most use the fields (libpq's `PGHOST`, … or the
  app's own names).[^issue-243]
* Source-available apps carry a `LicenseRef-…` license id, so the panel can
  tell them from open-source ones.
* New templates arrive with panel releases; a person cannot add one at
  runtime (catalogs from elsewhere are out of scope).

# Installing

`InstallTemplate` (internal/panel/templates.go) checks name, domain and
inputs first, records the install (`template_installs`, step `site`),
creates the app site (without its build), seals the rendered variables and
creates the databases `<site>-<name>`, and answers. Starting a database can
take longer than the web server waits for an answer (its image is fetched
first), so the rest runs after the answer (#260,
`continueInstall`): it waits until the databases run (step `databases`),
links them with the template's `links` (`links`) and starts the first build
of the image (`build`), then deletes the row. Any failing step, before or
after the answer, deletes the site (its links go with it) and the
databases; after the answer the row stays with state `failed` and the
reason for a day, so the site's page (`GET /api/sites/{name}/install`, MCP
`get_template_install`) can still say why once the site is
gone.[^panel-templates] [^panel-templateinstalls] [^issue-260]

* One install per name at a time (`installWork` in memory, the row in the
  store): a retry while one runs answers `409` with code `installing`, not
  "the name is taken".
* A restart of the panel goes on with installs past their answer
  (`resumeTemplateInstalls`, as the system actor; the reconcile loop starts
  the databases again) and undoes one that stopped at step `site`. Installs
  run in the context of `Run`: when the panel stops, one is left as it is
  (not undone) for the next start.[^panel-templateinstalls]
* While an install runs, its site and databases cannot be deleted by
  anyone else (`installHolds`, `409` code `installing`, for API, MCP and
  the web app alike); only the install's own undo deletes them. It also
  records what it created as it goes (`SiteCreatedAt`, `DatabaseIDs`) and
  checks before every step and before undoing that the site and databases
  of those names are still those: one replaced by another (say after a
  deletion behind its back) fails the install, and the undo leaves the
  other alone. Only an install stopped before it recorded them falls back
  to "the owner's, created after it started".
* Undoing claims each database first (`claimDatabase`): it waits for a
  creation the reconcile loop runs after a restart, and none starts while
  it deletes. The activity of a failure names the template and the step,
  not the reason; failed rows older than a day go with the hourly clean-up
  (`cleanUpAuth`).[^panel-templateinstalls]
* The row has no reference to the site (it outlives it); it goes with the
  user who installs.[^store-templateinstalls]
* `Site.Install` carries the state while it runs (only for one site), and
  the page polls every 2 seconds until it is gone. MCP `install_template`
  takes `wait_seconds` (at most 180, below the web server's limits).

* Permissions are those of creating a site and a database: write, not a
  site-limited token, not the system.
* The template's `user` and `memory_mb` are stored on the site app row
  (`User`, `MemoryBytes`) and go into every spec (`apps.Spec.User`,
  `Limits.MemoryBytes`); `CreateAppSite` ignores them and
  `applyAppSettings` keeps what is stored, so only a template sets them.
  The app service passes the user as `--user`, hashes it only when set
  (existing containers keep their hash) and checks it when adopting.
* A template whose variables use `{{site.*}}` needs a domain
  (`Template.NeedsDomain`); changing the domain later does not change the
  variables.
* The activity entry `template.install` names the template and the
  databases, never values; the web interface shows the README with headings, lists and bold text, built from text nodes (nothing in it is taken as HTML).[^wiki-app-templates]

[^issue-243]: Issue #243: app templates
[^templates-go]: templates/templates.go
[^templates-readme]: templates/README.md
[^panel-templates]: internal/panel/templates.go
[^wiki-app-templates]: wiki/App-Templates.md
[^issue-260]: Issue #260: installing a template waits longer than the web server answers
[^panel-templateinstalls]: internal/panel/templateinstalls.go
[^store-templateinstalls]: internal/store/templateinstalls.go
