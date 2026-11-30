---
type: Decision
title: App templates as folders compiled into the binary
description: App templates are one folder each under templates/ (template.json, icon.svg, README.md), embedded into ownpaneld and validated all or nothing, instead of a downloadable catalog.
tags: [decision, apps, templates]
generated: { by: claude-code/claude-opus-5-5, at: 2026-11-30T20:00:00Z }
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

[^issue-243]: Issue #243: app templates
[^templates-go]: templates/templates.go
[^templates-readme]: templates/README.md
