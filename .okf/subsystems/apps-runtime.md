---
type: Subsystem
title: Apps runtime
description: Sites that run as a server process; each app version runs isolated in rootless Podman under ownpanel-apps, reachable only through Caddy.
resource: https://github.com/danielgtmn/ownpanel/tree/main/internal/apps
tags: [apps, podman, isolation]
status: draft
<<<<<<< HEAD
generated: { by: claude-code/claude-opus-5-5, at: 2026-12-01T00:10:00Z }
=======
generated: { by: claude-code/claude-opus-5-5, at: 2026-11-30T23:59:00Z }
>>>>>>> a6e3a927 (docs: the app disk is hidden from the panel, Caddy, mail and backups (#249))
stale_after: 2027-01-31
sources:
  - id: issue-32
    resource: https://github.com/danielgtmn/ownpanel/issues/32
    title: Issue #32: apps in containers, with sub-issues #141–#148
  - id: wiki-security
    resource: https://github.com/danielgtmn/ownpanel/blob/main/wiki/Security.md
    title: wiki/Security.md
  - id: wiki-install
    resource: https://github.com/danielgtmn/ownpanel/blob/main/wiki/Installation.md
    title: wiki/Installation.md
  - id: wiki-config
    resource: https://github.com/danielgtmn/ownpanel/blob/main/wiki/Configuration.md
    title: wiki/Configuration.md
  - id: issue-143
    resource: https://github.com/danielgtmn/ownpanel/issues/143
    title: "Issue #143: sites that run as an app (design comment on the issue)"
  - id: appsites-go
    resource: https://github.com/danielgtmn/ownpanel/blob/main/internal/panel/appsites.go
    title: internal/panel/appsites.go
  - id: appsettings-go
    resource: https://github.com/danielgtmn/ownpanel/blob/main/internal/panel/appsettings.go
    title: internal/panel/appsettings.go
  - id: issue-144
    resource: https://github.com/danielgtmn/ownpanel/issues/144
    title: "Issue #144: settings and secrets of a running app"
  - id: wiki-sites
    resource: https://github.com/danielgtmn/ownpanel/blob/main/wiki/Sites-and-Publishing.md
    title: wiki/Sites-and-Publishing.md
  - id: issue-147
    resource: https://github.com/danielgtmn/ownpanel/issues/147
    title: "Issue #147: persistent data for apps (design comment on the issue)"
  - id: worker-data-go
    resource: https://github.com/danielgtmn/ownpanel/blob/main/internal/apps/worker/data.go
    title: internal/apps/worker/data.go
  - id: sitekind-go
    resource: https://github.com/danielgtmn/ownpanel/blob/main/internal/panel/sitekind.go
    title: internal/panel/sitekind.go
  - id: issue-216
    resource: https://github.com/danielgtmn/ownpanel/issues/216
    title: "Issue #216: change a site's kind between files and app (decisions in a comment)"
  - id: issue-239
    resource: https://github.com/danielgtmn/ownpanel/issues/239
    title: "Issue #239: database engines, socket links, readiness, dump and restore (design comment on the issue)"
  - id: dbengine-go
    resource: https://github.com/danielgtmn/ownpanel/blob/main/internal/dbengine/dbengine.go
    title: internal/dbengine/dbengine.go
  - id: worker-db-go
    resource: https://github.com/danielgtmn/ownpanel/blob/main/internal/apps/worker/db.go
    title: internal/apps/worker/db.go
  - id: issue-238
    resource: https://github.com/danielgtmn/ownpanel/issues/238
    title: "Issue #238: ready-made images as the source of an app"
  - id: appsitesimage-go
    resource: https://github.com/danielgtmn/ownpanel/blob/main/internal/panel/appsitesimage.go
    title: internal/panel/appsitesimage.go
  - id: issue-240
    resource: https://github.com/danielgtmn/ownpanel/issues/240
    title: "Issue #240: exposing a database on a public port (design comment on the issue)"
  - id: worker-public-go
    resource: https://github.com/danielgtmn/ownpanel/blob/main/internal/apps/worker/public.go
    title: internal/apps/worker/public.go
  - id: deploy-dir
    resource: https://github.com/danielgtmn/ownpanel/tree/main/deploy
    title: deploy/ (systemd units, incl. ownpanel-apps-runtime.service)
    last_modified: 2026-11-28
  - id: issue-242
    resource: https://github.com/danielgtmn/ownpanel/issues/242
    title: "Issue #242: MongoDB engine for databases"
---

# Status

Epic #32, milestone v0.5.0. The runtime (#141), source folders (#146),
images (#142), logs and status (#145) and sites that run as an app with
zero-downtime switching (#143), the port and variables of a running app
(#144) and persistent data (#147) are in.
Marked `draft` because the epic is still in progress.[^issue-32]

# Design

* Each app version runs in its own rootless Podman container as
  `ownpanel-apps`, with its own range of 65536 user ids.
* It listens on a 127.0.0.1 port that nftables (table `ownpanel_apps`) opens
  only to Caddy's user. Outbound it may reach the Internet but not this
  server, private ranges or port 25.
* The panel controls the service over a narrow socket: run a version from an
  image it already holds (limits, environment, port), stop, status, logs. The
  panel can never pass paths, mounts, Podman options, capabilities, networks
  or image references.[^wiki-security]
* A version let go (`Forget`) while it is not up (not running healthy:
  the panel's failed make-live) keeps the end of its log in
  `state/failed-logs/<app>_<version>.log`: one per app, 64 KB, 32
  together (the state area has 64 MB). The version's log route answers
  with it once the version is gone; `Remove` (release gone, site deleted)
  drops it. The panel reads it for a release row in state `failed`
  (`SiteAppLog`), the web app as **Show output** under Versions. A
  failed change of settings keeps it too, under the copy's name, but the
  panel does not offer it.
* Containers run under a separate `ownpanel-apps-runtime.service` that holds
  the delegated cgroup, so restarting or updating the app service does not stop
  running apps; on start the service adopts matching containers.[^deploy-dir] [^wiki-security]
* `podman run` in the runtime gets the unit's private `/tmp` as `TMPDIR`
  (`sandbox.Podman.RunTmpDir`): since Podman 5.2, a container whose user
  ids leave out the service's own user gets its files through a mount
  point Podman makes in `TMPDIR`, which the container's runtime opens from
  inside the app's user namespace. With the 0700 `images/tmp` every app
  failed to start ("intermediate-mountpoint …: Permission denied"). Every
  other command keeps `images/tmp`: Podman puts the large temporary files
  of `podman load` in `TMPDIR` whenever it is set (`image_copy_tmp_dir`
  counts only without it), and `images/tmp` is on the quota'd app disk.
* An image handed over arrives as a folder, not an archive:
  `appimage.Unpack` checks the stream like `Copy` and writes the OCI
  layout into `images/incoming/oci` through an `os.Root`, and `podman
  load` reads the folder. Loading an archive made Podman unpack it into
  `TMPDIR` first and then copy every blob there again, so a load took
  about 4× the image in the images area and a 954 MB image failed in a
  5 GB area with "payload does not match any of the supported image
  formats" (the reason, "disk quota exceeded", is on a later line of
  Podman's message). Now it is about 3× (folder, Podman's blob copies,
  the store). `sandbox.PodmanError.Detail` carries all of Podman's
  standard error (the agent passes it on), so a full area is reported as
  one.[^wiki-security] [^wiki-config]
* An app's versions may keep images up to a share of the images area,
  half of it by default (`OWNPANEL_APP_IMAGES_SIZE`; a quarter before).
  The share counts each image once, not the copy a running image gets
  with the app's ids, so one app can fill the area: accepted so that
  ready-made images of a few GB fit on mid-size servers, documented as a
  limitation.[^wiki-security] [^wiki-config]
* Crashed apps restart with back-off from 1 s to 5 min (crash loop reported).
  If the packet filter disappears, all apps pause until it returns. Desired
  state is kept on the app disk, so apps come back after a reboot without the
  panel.[^wiki-security]
* Per-version HTTP health checks report starting / healthy / unhealthy; a
  failed check restarts nothing by itself.[^wiki-security]
* Own fixed-size app disk with quotas, separate from the build disk; grows,
  never shrinks, kept on `--uninstall`. Install flags `--apps`, `--no-apps`,
  `--apps-disk`. Availability: `GET /api/apps/status`, Settings → Running apps.[^wiki-install] [^wiki-config]


# Sites that run as an app (#143)

* `store.Site.Kind` is `""` (files) or `"app"` (changeable, see below); app
  settings (`site_apps`: health path, time to wait, preset, the chosen
  Dockerfile's path) and one
  `app_versions` row per version (image, port, upstream, state ready /
  switching / failed, image gone). Each version is also a release of
  `internal/deploy` holding only a marker, so live, pending, tags, retention,
  previews and going back are shared with static sites.[^issue-143] [^appsites-go]
* `appSpec` in `internal/panel/appsites.go` is the one place that builds the
  `apps.Spec`; #144 and #147 extend it.[^appsites-go]
* Going live: run the new version, wait until healthy (site's timeout),
  point `current` at it, load Caddy, then let the old one go after 10 s
  (`Client.Forget`: stop and forget, image kept). Failure at any step leaves
  the live version untouched and marks the new one failed. One switch per
  site (a per-site lock); every stop re-checks live / switching / draining
  under it, and `letGo` itself refuses those. The switch holds the sync
  lock from pointing `current` at the new version until its own Caddy load,
  so a refused load leaves the old config; a version being handed over is
  marked in flight and never removed by the reconcile loop.[^appsites-go] [^wiki-sites]
* Caddy routes a site's domains only to the live version's
  `127.0.0.1:port` (validated), strips client forwarding headers, 100 MB
  bodies, WebSockets kept across reloads. Previews of app versions ask the
  panel first (forward-auth with the preview key and the upstream the
  config names; the panel passes only when that is where the version runs),
  which starts them on demand; idle 15 min → let go. The app service hands
  out ports in turn, so a freed port is not reused at once.[^wiki-sites] [^wiki-security]
* A reconcile loop (15 s) runs the live version if the service lost it,
  lets go of unused ones, removes pruned versions and apps of deleted
  sites, and keeps the stored upstream when the service does not
  answer.[^appsites-go]

# Ready-made images (#238)

* `store.SiteApp.Image` (`siteAppRow.Image`): the image as entered, `""`
  when built from a source. An app site has a linked source or an image,
  never both: `PutSiteSource` and `SetSiteAppImage` refuse the other in
  their transaction.[^issue-238]
* The app service still never fetches: `SetSiteImage` / create with an
  image records a run of `SourceKind` `image` (the image in
  `Run.Repository`, no ref or commit); the runner calls `buildImageRun`,
  which builds `BuildRequest.From` (refused when the site's image changed
  meanwhile). "Build now" on an image site starts such a run, so each
  fetch is a new version.[^appsitesimage-go]
* `AppVersion.From` / `FromDigest` record what a version was fetched from
  and the digest the registry gave; shown on versions and in the
  settings. Activity `site.image`. Private registries are a later
  issue.[^issue-238]

# Changing the kind (#216)

* `ChangeSiteKind` (`internal/panel/sitekind.go`): one operation for HTTP
  (`PUT /api/sites/{name}/kind`) and MCP (`change_site_kind`), activity
  `site.kind`. A version is an app version when its release holds only
  `deploy.AppMarker` (`deploy.IsApp`); uploads made of nothing but the
  marker are refused, so no store field is needed.[^sitekind-go] [^issue-216]
* Files → app: needs a linked source and `appsOffered`; `MakeAppSite`
  creates a new `site_apps` row (new data key and creation time), then a
  build starts. `caddyApp` returns nil while the live release is files, so
  Caddy keeps serving them until `makeAppLive` switches to the first
  healthy app version (it never drains a files release).[^sitekind-go]
* App → files: needs `delete_data`. Under the app lock and `syncMu`:
  `MakeFilesSite` (kind only), `current` → `filesVersionToShow` (the live
  files release if the app never went live, else the newest files release
  that is not pending, else the newest untagged one, else none), Caddy
  load; on failure all of it is put back, the target's pending and tag
  markers too (`deploy.RestoreMarkers`). Then
  `DropAppRows` (settings, env, version rows), `removeAppOf`,
  `removeAppDataOf`; the reconcile loop catches what fails.[^sitekind-go]
* Refused while a build of the site runs or waits in the build line, a
  switch runs, or a data restore holds `siteJobs`. `makeAppLive` and
  `appVersionAdded` re-check the kind under the app lock, publishing files
  to an app returns `errRunsAsApp`. Versions of the other kind cannot be
  made live (`CodeSiteKind`); files previews stay on both kinds, app
  previews only while the site is an app (`sitePreviews`,
  `appPreviewLabels`).[^sitekind-go]

# Port and variables of a running app (#144)

* Row `app_envs` (id = site, cascade): `Port` (0 = the image's), the
  variables sealed as a whole with purpose `ownpanel app variables`,
  `Instance` and `Runs`. `appSpec(set, version, env)` passes plain ones as
  `Spec.Env` (plus `PORT` when a port is set) and secret ones as
  `Spec.Secrets`, which the app service blanks out of the app's log.[^appsettings-go] [^issue-144]
* Changing the port or the variables re-runs the live version's image under
  a new name in the app service, `<version>-s<n>` (`Runs` counts, so a name
  never repeats), with the new settings, then switches like `makeAppLive`
  (health check → Caddy → old one drains). The new settings, the
  instance name and the new upstream are stored in one transaction only once
  it is healthy; a failed start or a refused Caddy load leaves the old
  settings and the old instance serving. Only health path / timeout / preset / Dockerfile
  changes restart nothing.[^appsettings-go]
* "What serves the site" is the live release's stored `Instance` when it
  belongs to that release, else the release id (`appLiveInstance`): `letGo`,
  drain, reconcile and the status views use it. Making any version live runs
  it under its own name and clears `Instance`. A `-s<n>` instance that is not
  live is let go at once by the reconcile loop (never treated as a preview),
  so one left by a panel restart mid-change goes at the next round.[^appsettings-go]
* Variables that cannot be unsealed (new `secret.key`) keep their blob and
  the port: other settings changes, going live, previews and restarts are
  refused until the full list is sent again, and the live copy is then only
  replaced next to itself, never in place. A secret sent back without a
  value and `secret: false` is refused (it would show the stored value).
  A change first makes room for its copy (previews, then draining copies),
  since the app service knows at most four copies of an app; a port left
  out of a change keeps the stored one.[^appsettings-go]
* Names the server sets are refused (`PORT`, `HOSTNAME`, `HOME`, `PATH`,
  `GCONV_PATH`, `LD_*`, `OWNPANEL_*`); at most 50 variables, 32 KB each,
  128 KB together, one line each, secret values ≥ 4 bytes. Activity
  entries and errors name variables, never values.[^appsettings-go]

# Data of apps (#147)

* One folder per app, `data/<app>/files` on the app disk, mounted at `/data`
  (`rw,nosuid,nodev,noexec`, from root's second mount of the app disk at
  `/var/lib/ownpanel-apps/data`) in every version, settings copies
  (`<version>-s<n>`) included; it belongs to the app, not a version, and keeps the app's slot (project and id range) until the panel
  removes it with the site.[^issue-147] [^worker-data-go]
* Size: project quota 2000 + slot, set only by root
  (`ownpanel-apps-data.path` → `ownpanel-apps-setup data-quotas` →
  `ownpaneld apps-data-quotas`, which reads `state/data-quotas` without
  following links and caps the sum at `OWNPANEL_APPS_DATA_SIZE`). A version
  starts only once statfs shows its limit. New apps get room ÷ max apps, at
  most 1 GB; admins change it per app.[^wiki-security] [^wiki-config]
* `data/<app>` and `files/` belong to the app's root id; pack / unpack /
  swap run as `ownpaneld app-data` inside `podman unshare`, started by the
  runtime agent, never as root, opening everything without following
  links.[^worker-data-go] [^wiki-security]
* Specs carry `DataKey` = the id of the site's `site_apps` row (and
  `DataSince`, the site's creation time), so a new site with an old name
  never gets old data; the reconcile loop removes data of gone sites,
  stale keys and keyless data older than the site. Backups name the key
  (`key-<key>` in format 1) and the panel lists and restores only backups
  with the site's key made after it was created.[^issue-147]
* Pack never fails on what the app placed: sparse files, further names of
  hard links, crowded folders, entries and bytes beyond the budget (limit
  + a quarter) are left out and reported; every name read counts against
  the entry budget (and 256 MB of names), so its memory is bounded too. A
  copy that breaks off is marked (owners reported as left out) and the
  backup goes on with the other apps. Streams are strictly in tree order
  (Check refuses anything else), which lets Unpack hold only the chain of
  open folders. A restore swaps folders and removes the replaced `old-*`
  folder in the background (`app-data drop`, never `restore/`, so a
  second restore can start at once).[^worker-data-go]
* Adoption (`Verify`) expects exactly that one mount, also in the kernel's
  mountinfo (path on the app disk, its device, options).[^wiki-security]

# Databases in the app service (#239)

Part of epic #237; the panel's side is #241.

* `internal/dbengine` holds the engines as fixed Go data (PostgreSQL 17,
  image pinned by digest): the user the server runs as (`999:999`), its
  arguments (no TCP, socket in `/run/postgresql`), fixed variables
  (`PGDATA=/data/pgdata`, scram-sha-256 also locally), the password
  variables (the first must be a secret of the spec, the service copies
  it to the others), and the Ready / Dump / Restore command lines.[^dbengine-go]
* `apps.Spec.Engine` makes a version a database: no HTTP check, no `Uses`,
  none of the engine's variables in the spec, one running version at a time
  (a new one starts only once the old container is gone: two servers on one
  `PGDATA` would corrupt it). All versions of an app share the kind.
  `Spec.Uses` (≤ 8) names databases mounted read-only at
  `apps.SocketsPath/<db>`; using an unknown database or an app is refused.[^worker-db-go]
* Socket folder `sockets/<db>` on the app disk: project of the database's
  data, made 0755 and chowned in the app user's namespace (agent
  `POST /socket`) to the engine's user of the database's range; `rw` in the
  database, `ro,nosuid,nodev,noexec` in linked apps. Removed with the data;
  removing the data of a database still used is refused.[^worker-db-go]
* `Verify` checks every mount (data and sockets) in `podman inspect` and
  in the kernel's mountinfo, nothing else below `/data`, `/run/ownpanel/db`
  or the socket targets, plus user and command of a database. `specHash`
  adds `Engine`/`Uses` only when set, so the hash of existing apps did not
  change.[^issue-239]
* `apps.Spec.User` ("UID:GID" of the app's own range, `apps.ValidUser`)
  starts an app as that user (`--user`) instead of its image's; set only
  by app templates (#243), hashed only when set, and checked against
  `Config.User` when a container is adopted.
* Readiness = engine's Ready via the agent's `POST /exec` (`podman exec`
  as the engine's user, fixed argv; exit code and a count of error lines
  in HTTP trailers, stderr never passed on). `GET|PUT /apps/{app}/dump`
  stream dump (≤ `apps.DumpLimit`) and restore (≤ data limit); the version
  name `dump` is reserved. `PUT /databases/{app}/password` runs the engine's
  fixed `SetPassword` command with fixed `SET`s (no statement logging) and one
  `ALTER ROLE` statement on stdin
  (password `[A-Za-z0-9_-]{24,128}`, #241). Agent protocol 7.[^worker-db-go]
* The app disk (`/var/lib/ownpanel-apps`, root 0711) is hidden with
  `InaccessiblePaths=` from `ownpaneld`, Caddy, the mail service and the
  backup worker (#249): none of them needs it, the panel and the backup
  reach apps, their data and dumps only through `apps.sock`.[^deploy-dir]
  `TestUnitsHideTheAppDisk` parses the unit files. Known gap: local
  logins outside those units (and `nobody`) can still reach the socket
  through the 0711/0755 folders, which the apps' id ranges need (they
  meet the password check); see wiki/Security.md.[^wiki-security]

# Databases on a public port (#240)

* `Spec.Public` (only with an `Engine`): port from
  `OWNPANEL_APPS_PUBLIC_PORTS` (default 15432-15531, empty = off,
  `install.sh --db-public-ports` / `--no-db-public`, must not overlap the
  app ports), allowed networks (empty = everyone), certificate and key in
  PEM (never in `String()` or logs). A port belongs to one app; a saved
  version whose port left the range is not loaded.[^issue-240] [^worker-public-go]
* Published with `--publish <port>:5432/tcp` (every IPv4 address, Podman's
  port forwarder) besides the loopback port. `tls/<db>` on the app disk
  (cert, key 0600, `pg_hba.conf`; folder 0700, chowned to the engine's user
  of the range via agent `POST /tls`, agent protocol 6) is written at every
  start and mounted read-only at `/run/ownpanel/tls`; the engine's
  `PublicArgs` add `listen_addresses=*`, `ssl=on`, TLS 1.2 minimum and
  `hba_file` from that folder (`hostssl` + scram only, `hostnossl` rejected).[^dbengine-go] [^worker-public-go]
* The service writes `state/public-allow` (`<port> <prefix>`, everyone as
  `0.0.0.0/0` and `::/0`, only versions that should run);
  `ownpanel-apps-public.path` → `ownpanel-apps-setup public` →
  `ownpaneld apps-public-allow` (no links followed, strict lines, ports of
  the range, nested prefixes merged) → nft sets `public4`/`public6`. The
  input rule for the range drops a SYN unless port and source are in the
  set, the receiving socket is in the runtime's control group, and the
  source stays under 10 new connections/s (burst 30, IPv6 per /64).[^deploy-dir] [^wiki-security]
* `specHash` adds the port and a hash of cert and key only when `Public`
  is set (other containers keep their label); the allowed networks are not
  in it, so changing them only rewrites the file. `Verify` checks both
  bindings, the TLS mount and the public args.[^worker-public-go]
* Known gaps: IPv4 only (the forwarder binds `0.0.0.0`); PostgreSQL sees
  the forwarder's address, so only root's filter tells clients apart; an
  external firewall must open the range.[^wiki-security]

# MongoDB as an engine (#242)

* `dbengine.MongoDB` (8.0, pinned by digest) shows the engine description is
  general enough, with small additions to `Engine`: `LocalArgs` (args only
  when not exposed: mongod takes `--bind_ip` once), `CacheArg` (the service
  appends `--wiredTigerCacheSizeGB` computed from the memory limit,
  `ServerArgs`; adoption compares that command), `NoImageVolumes`
  (`--image-volume ignore`: its VOLUMEs are below `/data`), `KeyWithCert`
  (one `server.pem` with key and certificate; empty file names are not
  written) and `SocketTLS` (mongod requires TLS on its socket too while
  exposed, so `PublicURL` adds `tls=true&tlsInsecure=true`). Postgres sets
  none of them: its command, hash and TLS files are unchanged.[^dbengine-go]
* Runs as `999:999`; a fixed `sh -c` makes `/data/mongodb` and execs the
  image's entrypoint, which makes the root user from
  `MONGO_INITDB_ROOT_PASSWORD` (works as non-root). Socket only:
  `--bind_ip /run/mongodb/mongodb-27017.sock`, `--auth`,
  `--filePermissions 0777`; journal files 20 MB. Ready / Dump / Restore are
  fixed `sh -c` scripts; the password comes from the container's
  environment (mongosh `process.env`, a 0600 tools config in `/tmp`).[^dbengine-go]
* The agent's `POST /tls` chowns the engines' TLS file names present in
  the folder (no protocol change).[^worker-public-go]
* App URL: `mongodb://user:pw@%2Frun%2Fownpanel%2Fdb%2F<db>%2Fmongodb-27017.sock/<name>?authSource=admin`.
  amd64 needs AVX; loading the image needs about twice its size in the
  images area.[^wiki-security]

[^issue-242]: Issue #242: MongoDB engine for databases
[^issue-240]: Issue #240: exposing a database on a public port (design comment on the issue)
[^worker-public-go]: internal/apps/worker/public.go

[^issue-239]: Issue #239: database engines, socket links, readiness, dump and restore (design comment on the issue)
[^dbengine-go]: internal/dbengine/dbengine.go
[^worker-db-go]: internal/apps/worker/db.go

[^issue-147]: Issue #147: persistent data for apps (design comment on the issue)
[^sitekind-go]: internal/panel/sitekind.go
[^issue-216]: Issue #216: change a site's kind between files and app (decisions in a comment)
[^worker-data-go]: internal/apps/worker/data.go

[^issue-32]: Issue #32: apps in containers, with sub-issues #141–#148
[^issue-143]: Issue #143: sites that run as an app (design comment on the issue)
[^appsites-go]: internal/panel/appsites.go
[^appsettings-go]: internal/panel/appsettings.go
[^issue-144]: Issue #144: settings and secrets of a running app
[^wiki-sites]: wiki/Sites-and-Publishing.md
[^wiki-security]: wiki/Security.md
[^deploy-dir]: deploy/ (systemd units, incl. ownpanel-apps-runtime.service)
[^wiki-install]: wiki/Installation.md
[^wiki-config]: wiki/Configuration.md
[^issue-238]: Issue #238: ready-made images as the source of an app
[^appsitesimage-go]: internal/panel/appsitesimage.go
