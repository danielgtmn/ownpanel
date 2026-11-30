# Architecture

## Components

| Component | Role |
|---|---|
| **Caddy** | Serves the sites and obtains certificates. Runs as its own process. Its admin API is a Unix socket that only ownpaneld can reach. |
| **ownpaneld** | The panel daemon (Go). Keeps the panel's data in SQLite, builds a complete Caddy config from it and loads it through Caddy's admin API. Serves the API, MCP and the web interface. |
| **SQLite** | `ownpanel.db` in the data directory: users, sessions, access tokens, sites and domains, DNS connections, activity log. Tables of the e-mail feature of older versions stay in the file unused ([[E-Mail|E-Mail#upgrading-from-a-version-with-e-mail]]). Sign-in accounts, password hashes, sessions, attempt counts live in the `auth_*` tables of the same file, managed by the [sesam](https://github.com/danielgtmn/sesam) library on the same [ablage](https://github.com/danielgtmn/ablage) store as the panel's own tables; `users.auth_user_id` references the sign-in account (`auth_users`) of a panel user (id and role), so a sign-in account cannot be removed while a panel user points at it. Stored secrets (DNS tokens, GitHub App keys, deploy keys, secret variables, database passwords) are encrypted with the [panzerschrank](https://github.com/danielgtmn/panzerschrank) library and the key in `secret.key` next to the database. |
| **ownpanel-build** | The build service (`ownpaneld build-worker`), its own service and user. Runs each build of a site in a rootless Podman container with limits; the panel talks to it over a local socket and only through a narrow interface. Root's part (the build disk and the packet filter for builds) is `ownpanel-build-setup.service`. See [[Security|Security#builds]]. |
| **ownpanel-apps** | The app service (`ownpaneld app-service`), its own user. Runs the apps of sites (programs that keep running and answer requests, [#32](https://github.com/danielgtmn/ownpanel/issues/32)), each version in a rootless Podman container with limits and a user id range of its own, published on a loopback port only Caddy may connect to, with health checks. Two units: `ownpanel-apps-runtime.service` holds every process of every app and runs Podman; `ownpanel-apps.service` (the control plane, which the panel talks to over a local socket through a narrow interface) keeps what should run on its own disk, adopts running apps when it starts and can be restarted or updated without stopping them. The panel's database stays the source of truth. Root's part (the app disk, the packet filter and the system call filter for apps) is `ownpanel-apps-setup.service`. See [[Security|Security#apps]]. |
| **ownpanel-backup** | Backups off the server ([[Backup and Restore|Backup-and-Restore#backup-targets]]). `ownpaneld backup-target` and `ownpaneld restore` on the command line, and `ownpanel-backup.service` (a root unit with a timer and a path unit, `ownpaneld backup-worker`) for the schedules and "back up now" set in the panel. Root only starts processes: the data is read by processes running as the owners of each directory, and only a process running as the system user **`ownpanel-backup`** talks to the backup target (S3 or SFTP through the [depot](https://github.com/danielgtmn/depot) library) and encrypts. See [[Security|Security#backups]]. |
| **Web app** | React app built with Vite into `internal/webui/dist`. Embedded into the binary with the `webui` build tag (`make build`, `make build-linux`). A plain `go build` leaves it out and serves only the API. |

Site files are not served by ownpaneld: Caddy reads them from the data directory.

## Desired state and the reconcile loop

The database is the **desired state**: which sites exist, with which domains. The files of each site are immutable versions on disk; a symlink `current` points to the live one.

`Sync` turns this into one **complete Caddy config** and loads it with `POST /load` on the admin API. The whole config is rebuilt on every change instead of patching routes. Caddy applies a load gracefully (no dropped connections) and ignores it when nothing changed, so syncing is safe to repeat.

The config contains:

- if `-panel-domain` is set, a route that proxies that host to the daemon's own address (so the panel gets a certificate like any site),
- one route per site that has domains: its hosts are served from the site's `current` directory with `file_server` (zstd and gzip), or answer `503` until the first version exists,
- a catch-all that answers `404` "Unknown site.",
- TLS settings for the chosen mode (`acme`, `internal`, `off`) and the storage directory `<data>/caddy`.

Sync runs

- right after every change that affects Caddy (creating a site, changing domains, deleting a site, the first publish of a site; later publishes and switching versions are only a symlink change, no Caddy update needed),
- once at start, and then every `-reconcile-interval` (default 30 seconds) in the background, so drift heals by itself, for example when Caddy was restarted,
- every 2 seconds while it is failing, until it works again.

If a change is saved but the sync fails, the API answers `502` with "saved, but the web server could not be updated yet".

## How a request flows

**A visitor** requests `https://example.com/`: Caddy matches the host to the site's route and serves the file from `<data>/sites/<site>/current`. ownpaneld is not involved.

**A person or program** calls the panel:

1. Caddy receives the request on the panel domain and proxies it to ownpaneld (adding `X-Forwarded-For` and `X-Forwarded-Proto`, which ownpaneld trusts only from a loopback peer).
2. ownpaneld routes by path: `/api/` to the HTTP API, `/mcp` to the MCP server, everything else to the web app (the app itself asks `/api/session` whether someone is signed in).
3. The front door **authenticates** the request: the API accepts a bearer token or the session cookie; MCP accepts bearer tokens only. The result is an `Actor`: who, their role, read-only or site-limited.
4. The front door decodes the request and calls `internal/panel`, which **decides permissions** and performs the operation: store, deploy, DNS, sync.
5. Errors from `internal/panel` carry a kind (not found, invalid, conflict, forbidden, ...) that the front doors map to HTTP status codes or MCP tool errors.

## Package map

### Go (`internal/` and `cmd/`)

| Package | Responsibility |
|---|---|
| `cmd/ownpaneld` | Entry point: the `serve`, `backup`, `backup-target`, `backup-worker`, `restore`, `build-worker`, `app-service` and `seccomp-profile` commands, flags, wiring, routing of `/api/`, `/mcp` and the web app |
| `internal/panel` | All operations and **all permission checks**; actors, tokens, sign-in (through sesam's Go API), upload links, DNS rules. Every front door calls this |
| `internal/store` | the panel's data in [ablage](https://github.com/danielgtmn/ablage) repositories on SQLite (`repos.go`), the one-time conversion of databases from before (`legacy.go`), validation of names and domains |
| `internal/caddy` | Caddy config builder and admin API client |
| `internal/deploy` | Versions ("releases"): unpacking archives, activation, going back, pruning |
| `internal/github` | Small GitHub client: creating an App from a manifest, signing in as the App (JWT), installations, short-lived tokens, repositories; `githubtest` is a stand-in for tests and development |
| `internal/gitsource` | Fetching one commit of any Git repository (SSH with a pinned server key and a deploy key, or HTTPS) by speaking Git's fetch protocol itself, never running `git`; checks addresses, keeps to public servers, limits the download and writes the commit's files as a tar.gz for builds; `gitsourcetest` runs Git servers for tests |
| `internal/netcheck` | Which network addresses count as public: the check `internal/gitsource` uses before connecting to a Git server |
| `internal/passwd` | The panel's password rules (length) and argon2id hashing |
| `internal/dns` | Provider interface, zone lookup, "does this domain point here?", lookups at authoritative nameservers; `dns/hetzner` is the Hetzner Cloud client |
| `internal/api` | HTTP API: authentication, then a thin adapter over `internal/panel` |
| `internal/mcp` | MCP server at `/mcp`: the same operations as tools |
| `internal/backup` | Backup archives and the streams the backup parts are read from; `backup/repo` the encrypted, incremental format on a backup target; `backup/target` the target's settings and opening it; `backup/worker` what the panel and the root-side worker share (codes of problems, scrubbing secrets) |
| `internal/build` | What the panel and the build service share (requests, limits, the list of build images) and the panel's client of the build service's socket |
| `internal/build/worker` | The build service: queue and slots, the socket, running a build with Podman, the build disk and its quotas, unpacking sources and packing outputs |
| `internal/apps` | What the panel and the app service share (requests, limits, states) and the panel's client of the app service's socket |
| `internal/apps/worker` | The app service: what should run and its state file, the socket, running and adopting versions through the runtime agent (`agent.go`), restarts with back-off, health checks, stopping everything without the packet filter |
| `internal/sandbox` | What the build and app services need from the server: the quota disk, the test that the packet filter is in place, the delegated control group, Podman with configuration files of its own, and the system call filter without new namespaces |
| `internal/webui` | Serves the web app (embedded with `-tags webui`) |

New API routes: add a file with a method that registers them and list it in `routeGroups` in `internal/api/api.go`.

### Web (`web/src`)

| Folder | Responsibility |
|---|---|
| `app/` | The shell: header with account menu, navigation, hash routing, first-run setup and sign-in screens, global styles |
| `shared/` | Code every module may use: `api/` (requests, errors, shared lookups), `session/` (who is signed in, `useSession()`, name and password rules), `format/` (dates), `routing/`, `hooks/`, `ui/` (small UI pieces) |
| `modules/<name>/` | One area of the panel: `sites`, `dns`, `access` (access tokens), and the admin-only `users` (People) and `activity` |
| `modules/registry.ts` | The list of modules; navigation and routes come only from this list |

## Adding a module to the web app

1. Create `web/src/modules/<name>/` with an `index.ts` that exports a `PanelModule`: `id`, `label`, `basePath`, `page` (loads the page component on demand, `() => import('./MyPage.tsx').then((page) => page.MyPage)`; the component receives the remaining path `segments`) and optionally `visible: (user) => boolean` to hide it (and its address) from some people.
2. Add one line to `web/src/modules/registry.ts`.

Only a module's page is loaded when it is first opened; the rest of its `index.ts` (label, sidebar rows, counts, `visible`) is part of the first download, so keep it light and don't import page components there.

Modules never import from each other; shared code goes into `shared/`. Text shown to people follows the rules in [[Development|Development]].

A new backend capability starts in `internal/panel` (operation and permissions), then gets a thin API route and, if useful, an MCP tool.
