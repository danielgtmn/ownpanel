---
type: Subsystem
title: Databases
description: PostgreSQL and MongoDB databases as a resource of the panel next to sites, run by the app service, linked to app sites over a socket folder and variables, backed up as dumps.
resource: https://github.com/danielgtmn/ownpanel/blob/main/internal/panel/databases.go
tags: [apps, databases, postgres, backup]
status: draft
generated: { by: claude-code/claude-opus-5-5, at: 2026-11-30T23:59:59Z }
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
  - id: databaseexpose-go
    resource: https://github.com/danielgtmn/ownpanel/blob/main/internal/panel/databaseexpose.go
    title: internal/panel/databaseexpose.go
  - id: databasetls-go
    resource: https://github.com/danielgtmn/ownpanel/blob/main/internal/panel/databasetls.go
    title: internal/panel/databasetls.go
  - id: issue-240
    resource: https://github.com/danielgtmn/ownpanel/issues/240
    title: "Issue #240: exposing a database on a public port (contract and design notes)"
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
* **Switch:** `SwitchDatabase(actor, to, site, from, vars)` (the API's
  `replace`) moves a link to another database of the same engine in one
  `applyAppSettings`: `AppSettingsChange.Links` holds the removal of the old
  link and the new one, applied in one transaction; the variables of the old
  link are kept unless others are given. If the app does not start with the
  new database, nothing changes.[^databases-go]
* **Unlink:** an app that does not start without the database keeps its
  link (`409`, code `app_needs_database`). With `UnlinkInput.StopApp`
  (`DeleteDatabaseInput.StopApps` when deleting) `appChange.stopped` lets it
  through: the copy started without the database is stopped and becomes the
  live instance, the change is stored, and the old copy, which still holds
  the password, goes (`stopForChange`). Nothing keeps running with a
  database's password that is no longer the app's. Messages name only
  the sites the person sees ("another app", without what it printed),
  also when turning exposure on or off fails for another person's app;
  `undoExpose` puts back only what that call stored and leaves a database
  being restored alone.[^databases-go]
* **Delete with a site:** `DeleteSiteWith(actor, site, {Databases,
  DeleteData})` deletes the site and then the named databases, each checked
  first to be linked to this site only (`SiteDatabases`, `only`) and
  deletable by the actor; if a check fails, nothing is deleted. A database
  that still cannot be deleted once the site is gone (linked again
  meanwhile, a restore running) is kept, and so are the site's files that
  could not be removed (`removeOrphanSites` takes them later): the error
  then has code `site_deleted` and says what is left, and the web app
  leaves the site's page.[^databases-go]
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
  unlinks them first; `stop_apps` for apps that do not start without it).
  Without `stop_apps`, each linked app is first started without it and the
  copy let go again (`appChange.probe`, nothing stored), so a refusal
  leaves every link in place. Refused while a restore runs. The version,
  its image and its data go.

# Backups

Part `databases` (with the sites; a run's sizes count it, like `app-data`,
apart from `sites`: `worker.ResultParts`): per database `dump/NNNNNNNN` pieces of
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

# Engines and users

PostgreSQL: user `postgres`, database `postgres`. MongoDB: user `root` (made
by the image) and database `app`, `authSource=admin`. The engine says so
(`dbengine.Engine.Superuser`, `Database`); `databaseConnection` and the
outside URL use it.[^dbengine-go]

# Reached from outside

`ExposeDatabase(actor, name, ExposeRequest{Enabled, Allow})` (who may change
the database; not while a restore runs) makes a ready database reachable on
a port of the app service's public range (`apps.Status.PublicFirst/Last`;
0 means the server's administrator left exposing off: Conflict). The port
is the one it has while in range, else the lowest no other database has,
chosen under `s.dbPorts`. Allowed networks: single addresses or networks at
their start (`netip`), canonical, at most `apps.MaxPublicAllow`; empty means
everyone. The row keeps `PublicPort`, `PublicAllow` and `TLS` (sealed
certificate and key); `databaseSpec` turns them into `apps.Spec.Public` on
every run, so creation, reset, limits and the reconcile loop keep the
exposure. The change is stored first; if the database does not start with
it, the old values go back and it runs as before. Changing only the
networks keeps the container (#240's service side); turning it on or off
restarts the database, and for engines with `SocketTLS` (MongoDB) the
linked apps restart with `force`, since their URL (`Engine.PublicURL`)
gains `tls=true&tlsInsecure=true`. `store.AppLink.Exposed` carries that to
`appLinksOf`. The first app that does not start with the new URL (some set
TLS options of their own that clash with it) takes everything back
(`undoExpose`): the old exposure is stored and run, the apps that already
switched start again with the old URL, and the error names the app; the
alternative, an app whose old copy keeps running but cannot talk to a socket
that now wants TLS, looks healthy while it fails on every call.[^databaseexpose-go] [^issue-240]

**Certificates** (`databasetls.go`): one authority per panel (ECDSA P-256,
20 years, made on first use under `s.dbCA`, row `database_ca` with the key
sealed under `ownpanel database ca`) and per exposed database a server
certificate (one year) for the panel's domain, the configured server
addresses and those found on the interfaces, sealed under
`ownpanel database tls` (both purposes are stored format). The reconcile
loop (`renewDatabaseCert`) makes a new one 30 days before the end, when the
authority changed, or when the domain or configured addresses are missing
from it; addresses found on the interfaces alone never trigger it
(temporary IPv6 addresses would restart the database again and again).
A renewed certificate is stored only after `r.Run` with it succeeded
(`runExposedWith`), so a failed run is retried on the next pass. The
unsealed authority is cached in memory (`dbCACache`, keyed by the stored
row) and the interfaces are listed only when a certificate is issued. The
authority is renewed ahead of its end: `databaseCANext` (2 years) before,
a successor goes into `database_ca.Next` and the download/`Outside.CA` is
the bundle of both; `databaseCASwitch` (1 year) before, the successor
signs (`ChangedAt` set) and every database is re-issued. A certificate
that is not current right after issuing is refused (no loop at the end of
an authority); one with no names at all is refused too. An authority whose
key cannot be unsealed is replaced only by `ExposeDatabase` with
`Enabled` (`caReplace`), never by the reconcile loop; the answer's
`Problems` and `Outside.CANotice` say the file must be downloaded again.

The reconcile loop asks the service for its public range when a database
is exposed (`publicRangeOf`) and compares `apps.Instance.PublicPort` with
what the database should run with: exposed while the range offers its
port, without exposure otherwise (the stored exposure stays and
`Outside.Problem` says why), and exposed again when the range returns. A
database is run again (`runDatabaseAgain`) only after it was read again
under its lock, so a change made meanwhile is not undone.
`DatabaseConnection.Outside` gives host (domain, else an address), port,
the URL (`sslmode=verify-full&sslrootcert=ownpanel-ca.pem`, or
`tls=true&tlsCAFile=ownpanel-ca.pem`), the networks and the authority's
certificate, which `GET /api/databases/{name}/ca.pem` also serves.[^databasetls-go]

[^issue-237]: Issue #237: databases and app templates (epic, design)
[^issue-241]: Issue #241: databases in the panel (contract and update)
[^databases-go]: internal/panel/databases.go
[^databasebackups-go]: internal/panel/databasebackups.go
[^databaseexpose-go]: internal/panel/databaseexpose.go
[^databasetls-go]: internal/panel/databasetls.go
[^issue-240]: Issue #240: exposing a database on a public port (contract and design notes)
[^store-databases-go]: internal/store/databases.go
[^backup-databases-go]: internal/backup/databases.go
[^dbengine-go]: internal/dbengine/dbengine.go
[^wiki-security]: wiki/Security.md
