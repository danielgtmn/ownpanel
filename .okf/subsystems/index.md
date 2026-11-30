# Subsystems

* [Apps runtime](apps-runtime.md) - Sites that run as a server process; each app version runs isolated in rootless Podman under ownpanel-apps, reachable only through Caddy.
* [Backups and restore](backup.md) - Local archives plus encrypted, deduplicated offsite snapshots to S3-compatible storage or SFTP, run by a root worker with an unprivileged child, with restore of a server, a site version, an app's data or a database.
* [Databases](databases.md) - PostgreSQL databases as a resource of the panel next to sites, run by the app service, linked to app sites over a socket folder and variables, backed up as dumps.
* [Build isolation](build-isolation.md) - Untrusted build code runs in rootless Podman under the ownpanel-build user, behind a narrow socket, a packet filter, a quota disk and a seccomp profile.
* [Git sources, runs and builds](git-sources-and-runs.md) - A site can be linked to a GitHub repository (via a GitHub App) or any Git host (via a deploy key); pushes create runs that build and publish through the normal publish path.
* [Mail service and groupware](mail-service.md) - Deprecated: e-mail moved to OwnMail. Was ownpanel's own mail server (ownpaneld mail) for receiving, sending, filtering and sharing mail plus calendars and contacts, configured by the panel over an admin socket.
* [MCP server](mcp-server.md) - The MCP server at /mcp exposes panel operations to AI agents with access tokens, one file and one test file per area, without its own permission logic.
* [Store on ablage](store-ablage.md) - internal/store keeps all tables as typed ablage repositories with string ids, no joins and Go-side validation; old databases are converted once and one-way.
* [Install, updates and root workers](updates-and-install.md) - install.sh and update.sh do everything that needs root; the unprivileged panel only drops validated request files for root workers.
* [Web UI](web-ui.md) - The React app embedded in ownpaneld, its module layout, lazy-loaded pages, strict CSP, and the self-reload after an update.
