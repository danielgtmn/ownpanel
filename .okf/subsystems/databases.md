---
type: Subsystem
title: Databases
description: PostgreSQL databases as a resource of the panel next to sites, run by the app service, linked to app sites over a socket folder and variables, backed up as dumps.
resource: https://github.com/danielgtmn/ownpanel/blob/main/internal/panel/databases.go
tags: [apps, databases, postgres, backup]
status: draft
generated: { by: claude-code/claude-opus-5-5, at: 2026-11-30T23:30:00Z }
stale_after: 2027-01-31
sources:
  - id: issue-237
    resource: https://github.com/danielgtmn/ownpanel/issues/237
    title: "Issue #237: databases and app templates (epic, design)"
  - id: issue-239
    resource: https://github.com/danielgtmn/ownpanel/issues/239
    title: "Issue #239: database engines, socket links, readiness, dump and restore"
  - id: issue-241
    resource: https://github.com/danielgtmn/ownpanel/issues/241
    title: "Issue #241: databases in the panel (contract and update)"
  - id: databases-go
    resource: https://github.com/danielgtmn/ownpanel/blob/main/internal/panel/databases.go
    title: internal/panel/databases.go
  - id: databasebackups-go
    resource: https://github.com/danielgtmn/ownpanel/blob/main/internal/panel/databasebackups.go
    title: internal/panel/databasebackups.go
  - id: store-databases-go
    resource: https://github.com/danielgtmn/ownpanel/blob/main/internal/store/databases.go
    title: internal/store/databases.go
  - id: backup-databases-go
    resource: https://github.com/danielgtmn/ownpanel/blob/main/internal/backup/databases.go
    title: internal/backup/databases.go
  - id: dbengine-go
    resource: https://github.com/danielgtmn/ownpanel/blob/main/internal/dbengine/dbengine.go
    title: internal/dbengine/dbengine.go
  - id: wiki-databases
    resource: https://github.com/danielgtmn/ownpanel/blob/main/wiki/Databases.md
    title: wiki/Databases.md
  - id: wiki-security
    resource: https://github.com/danielgtmn/ownpanel/blob/main/wiki/Security.md
    title: wiki/Security.md
---

# What it is

A database is its own resource, not a site: no domain, no versions, no
previews. It runs in the app service as an app whose spec names an engine
of `internal/dbengine` (see [Apps runtime](/subsystems/apps-runtime.md)).
Names of databases and sites share one namespace because both are app names
in the app service; the store refuses a name the other side has inside the
transaction that takes it.[^store-databases-go] [^issue-237]

# Store

`databaseRow` (own id = the key of its data, unique name, owner, engine,
major, version name in the app service, image ID, sealed password, memory
and data limits, state `creating`/`ready`/`failed`) and `databaseLinkRow`
(id `<database id>/<site>`, cascades with either side, `Vars` as a JSON
object of variable → connection field). `AppEnv.Links` carries a site's
links with the databases' engines and sealed passwords, loaded in two
batched queries (no joins). Link changes are stored inside
`CommitAppSettings`, so a link and the restart it caused commit together.[^store-databases-go]

# Lifecycle

* **Create:** the password is generated (32 random bytes, URL-safe), sealed
  with the purpose `ownpanel database password` (stored format: never change
  it) and returned once. In the background the engine's pinned image is
  fetched as a build of a ready-made image (`build.Spec.From`), handed to the
  app service for `<name>/v<major>`, run with `Engine` set and awaited until
  its readiness check passes; then `ready`, or `failed` with the reason.
  Every store change of a creation names the database's id
  (`DatabaseChange.ID`), and it checks the id again under the database's
  lock before it runs it: a database deleted (and made again with the same
  name) meanwhile is left alone.[^databases-go]
* **Reconcile:** `reconcileApps` runs databases first (an app that uses a
  database the service does not run is refused), runs a ready database the
  service lost, and resumes creations a restart interrupted. When the
  service answers that it holds no image for a ready database (lost state,
  a server restored onto another machine), the database goes back to
  `creating` with the same id, so its data key and backups stay its own. Databases are
  never taken for apps of deleted sites: not their versions, kept images
  or data.[^databases-go]
* **Link:** `LinkDatabase(actor, db, site, vars)` (vars: `url`, `host`,
  `port`, `user`, `password`, `database`; default `DATABASE_URL = url`) goes
  through `applyAppSettings`: the live version starts again with `Uses` and
  the variables, without downtime. Variables holding the password are
  secrets of the spec; others plain. A site cannot set a variable a link
  sets. The link takes the database's lock (`appLock(<db>)`, before the
  site's) and reads the database again under it, so a password reset in
  flight cannot leave the app with the old password. `DatabaseConnection` gives the connection without the password
  (templates, #243, use `CreateDatabase` and `LinkDatabase`).[^databases-go] [^issue-241]
* **New password:** changed inside through the engine's fixed `SetPassword`
  command (`PUT /databases/{app}/password` of the app service: one
  `ALTER ROLE` statement on standard input, password restricted to
  `[A-Za-z0-9_-]{24,128}`, preceded by fixed `SET`s that keep it out of
  PostgreSQL's log), under the database's lock and refused while a restore
  runs. It is stored first and then changed inside; if that fails, the
  stored password is put back (undoing it inside would need a login with
  the new password, which the container's `PGPASSWORD` does not have).
  Then the database runs again with it and the linked apps restart with
  `force`.[^dbengine-go] [^wiki-security]
* **Delete:** needs `delete_data`; with links also `unlink` (the system
  unlinks them first). The version, its image and its data go.

# Backups

Part `databases` (with the sites): per database `dump/NNNNNNNN` pieces of
at most 8 MB, `engine-<engine>`, `format-1`, `key-<key>`, and `size-<bytes>`
last, written only when the dump ended with `io.EOF` of its source (stored
format, frozen once released). `io.ErrUnexpectedEOF`, what the HTTP client
returns when the app service cuts a dump that broke off, is an error.
Dumps are made with `pg_dumpall --no-role-passwords`. The data of apps leaves databases out. A restore is offered
only from backups with the database's key and engine; the panel stops the
linked apps, reads the dump into the database, sets the current password
again on every path (also when the restore failed; a failure to set it is
in the error or `Problems`) and starts the apps. A whole-server
restore leaves the part out.[^backup-databases-go] [^databasebackups-go]

# Not yet

Exposing a database on a public port with TLS (#240) adds `ExposeDatabase`,
an outside connection string and its UI on top of this. MongoDB (#242).

[^issue-237]: Issue #237: databases and app templates (epic, design)
[^issue-241]: Issue #241: databases in the panel (contract and update)
[^databases-go]: internal/panel/databases.go
[^databasebackups-go]: internal/panel/databasebackups.go
[^store-databases-go]: internal/store/databases.go
[^backup-databases-go]: internal/backup/databases.go
[^dbengine-go]: internal/dbengine/dbengine.go
[^wiki-security]: wiki/Security.md
