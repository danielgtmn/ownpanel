# MCP

ownpaneld speaks the Model Context Protocol, so AI assistants can manage sites (create them, publish files, go back to an earlier version), redirects, e-mail and DNS records. The tools call the same operations as the API and are subject to the same permission checks. The mail in a mailbox is reached through a separate MCP of the mail server (see [Mailboxes](#mailboxes-mcp-of-the-mail-server)).

## Endpoint and authentication

- **Endpoint:** `/mcp` on the panel's address, using streamable HTTP in stateless mode (every request carries its own credentials; there is no MCP session to remember).
- **Authentication:** `Authorization: Bearer …` with either an access token of the panel (`op_…`), or a token a program got by signing in with OAuth (see [Connect with sign-in](#connect-with-sign-in-oauth)). The browser session cookie is never accepted, so a signed-in browser cannot use MCP. A missing, invalid or expired token gets `401` with a `WWW-Authenticate` header; when the panel has a domain, that header names the address of the endpoint's metadata (`resource_metadata`), so MCP clients find out how to sign in.
- **Rights:** the token's rights apply. A `read` token can only look; a token limited to some sites only sees and publishes those; and it never has more rights than its user has. A program connected by sign-in has the rights of the person who connected it. See [[Users and Access|Users-and-Access]].
- **Reachability:** with `-panel-domain panel.example.com`, use `https://panel.example.com/mcp`. Without it, `/mcp` is only reachable on the daemon's own address (`127.0.0.1:8600`; the Host must be local), for example through an SSH tunnel.
- Browsers' cross-site requests are refused; clients that are not browsers send no `Origin` header and are unaffected.
- Requests are limited to 64 MB.
- Activity log entries show the token that was used (`root via token ci`), or the program (`root via program claude.ai`).

Create a token under your account in the web interface (password sign-in is needed to create tokens).

## Connect Claude Code

```sh
claude mcp add --transport http ownpanel https://<panel-domain>/mcp \
  --header "Authorization: Bearer op_…"
```

Other clients need the same two things: the address and the header `Authorization: Bearer op_…`.

## Connect with sign-in (OAuth)

When the panel has a domain, MCP clients that sign in by themselves (claude.ai and Claude's apps as custom connectors, Claude Code, ChatGPT, Cursor, …) need only the address `https://<panel-domain>/mcp`; no token is copied anywhere:

1. The client calls `/mcp` without a token, gets `401` and reads `/.well-known/oauth-protected-resource/mcp` (also at `/.well-known/oauth-protected-resource`), then `/.well-known/oauth-authorization-server`.
2. It identifies itself by the address of a document about it (Client ID Metadata Document, as claude.ai does) or registers itself, and opens the panel's sign-in in the browser.
3. You sign in (with your code, if two-factor sign-in is on) and see a page **Connect <program>?** with what it may do and the addresses it comes from and returns to. **Allow** sends you back to the program, which gets a token for `/mcp` only.
4. The program refreshes its token by itself. A program you allowed once is not asked again.

There is one permission, `ownpanel`: the program acts with your rights, like an unrestricted `write` token of yours. Under **Connected programs** in the account menu you see the programs you allowed and disconnect one; its tokens stop working at once, and so do upload links it made.

Notes:

- Only with a panel domain (set at install, under **Settings**, or with `-panel-domain`): programs need a fixed https address. The addresses are read when ownpaneld starts; after changing the panel domain, programs can connect with the new one after a restart of ownpaneld.
- Tokens of programs work only for `/mcp`, not for the [[API|API]].
- Connecting needs a password sign-in in the browser; access tokens cannot connect programs.

## Tools

Version ids come from `get_site`; a version id starts with a UTC timestamp. Other ids (`id`, `connection_id`, `mailbox_id`, `grantee_id`) and mail import ids (`import_id`) are strings such as `"42"`: pass them on exactly as a list returned them. Errors are returned as tool errors with a readable sentence.

### Sites

| Tool | Arguments | What it does |
|---|---|---|
| `list_sites` | none | Lists the sites you can manage, sorted by name. For each: name, domains, owner, id of the live version, all kept versions (newest first, each with `id`, `created_at`, `kind`, `live`, `never_live` and `preview_url`, the address where the version can be opened, empty without a domain for previews), `backup_excluded` (the site is left out of backups) and `backup_exclusion_offered` (leaving it out applies: you may change the site and a backup target backs up sites, or it is left out already), `kind` (`static` or `app`) and, for apps, `app` (its settings) and per version `app_state` (`ready`, `switching`, `failed`), `app_message`, `app_needs_build` and, for versions of a ready-made image, `app_image` and `app_image_digest`. |
| `get_site` | `site` | Shows one site in the same form. |
| `create_site` | `name`, `domains` (optional list), `kind` (optional: `static` or `app`), `image` (optional, apps only), `app` (optional: `health_path`, `health_timeout_seconds`, `preset`, `dockerfile`, `port`, `image`) | Creates a new, empty site you own. Fails if the name or a domain is taken. Nothing is served until something is published. With `kind: "app"` the site [[runs as an app|Sites-and-Publishing#sites-that-run-as-an-app]]: its versions are built from its source, or fetched from a [[ready-made image|Sites-and-Publishing#apps-ready-made-images]] given as `image` (fetched at once); only when the server can run apps. Needs a `write` token that is not limited to sites. |
| `set_site_image` | `site`, `image` | For an app site: runs a [[ready-made image|Sites-and-Publishing#apps-ready-made-images]] (`nginx:1.27`, `ghcr.io/acme/app:1.2`, `name@sha256:…`; public registries only) instead of building a repository and fetches it now; refused while a repository is linked. `start_site_build` fetches the tag again; each version names its digest (`app_image`, `app_image_digest` in `get_site`). An empty `image` removes it. Not idempotent (every call starts a build). |
| `set_site_app_settings` | `site`, `health_path`, `health_timeout_seconds`, `preset`, `dockerfile` (optional; left out keeps the chosen one, empty looks for one), `port` (optional; left out keeps the port, `0` is the one the image declares) | For an app site: the page a new version must answer before it goes live, how long it may take (5 to 600 seconds), the Dockerfile of the repository it is built from (`dockerfile`, one that `propose_site_build_settings` lists, such as `apps/web/Dockerfile`; empty: the one in the site's folder, else at the root), how a source without a `Dockerfile` is built (`astro`, `nextjs`, empty to recognise it) and the port the app listens on (empty: the one its image declares, else 8080; the app also gets it as `PORT`). Empty fields get their defaults. A new port restarts the live version [without downtime](Sites-and-Publishing#changing-what-a-running-app-gets); if it does not answer, nothing is changed and the error says why. Destructive (replaces the settings), idempotent. |
| `set_site_app_variables` | `site`, `variables` (list of `name`, `value`, `secret`) | For an app site: the complete list of environment variables the running app gets (not its build's); variables left out are removed, a variable without `value` keeps the value it has. Secret values are stored encrypted, never returned (`get_site` shows only their names) and hidden in the app's output. Restarts the live version without downtime like a new port. Destructive, idempotent. |
| `set_site_domains` | `name`, `domains` | Replaces the whole domain list of an existing site. Domains not listed stop being served. Safe to repeat. |
| `delete_site` | `name`, `confirm_name`, `delete_databases` (optional), `delete_data` (optional) | Permanently deletes the site with all its files and versions. `confirm_name` must equal `name`, otherwise nothing happens. Databases linked only to it and named in `delete_databases` go too, with their data (needs `delete_data` true); the answer names those deleted (`databases_deleted`) and those kept (`databases_kept`). When a named database cannot go once the site is gone, the error says that the site was deleted and which database was kept. Needs a `write` token that is not limited to sites. |
| `list_site_databases` | `site` | The databases linked to the site; `only` when no other site uses it, `can_delete` when it can be deleted with the site. Read-only. |
| `publish_files` | `site`, `files`, `live` (optional, default `true`) | Publishes files given directly as a new version, replacing the previous version completely. With `live: false` the live version stays and the new one can be checked at its preview address first. Returns `site`, `version`, `live` and `preview_url`. The site must exist. See below. |
| `create_upload_link` | `site`, `live` (optional, default `true`) | Creates a one-time upload link for a `.zip` or `.tar.gz` of up to 512 MB; with `live: false` the uploaded version is not made live. Returns `url`, `curl_command`, `expires_at`, `max_size_mb`. |
| `build_site` | `site`, `files`, `command`, `output`, `image`, `env` and `secrets` (optional), `live` (optional, default `true`) | Administrators only. Builds the site from its source files on the server (files as for `publish_files`, same limits) and publishes the output folder as a new version; answers when the build has ended. Returns `status` (`succeeded`, `failed`, `cancelled`, `skipped`), `reason`, `message`, `exit_code`, `log_tail` (secrets blanked out), and after success `version`, `live` and `preview_url`. A failed build is an answer, not a tool error, and changes nothing. See [[Sites and Publishing\|Sites-and-Publishing#building-a-site-from-its-source]]. |
| `make_version_live` | `site`, `version` (optional) | Switches to a kept version, also one published with `live: false`; without `version`, back to the last version before the live one that was live itself. Safe to repeat. For an app the version is started first and goes live only once it answers; otherwise the live one stays and the tool fails with the reason ([[how|Sites-and-Publishing#going-live-without-downtime]]). |
| `check_site_domains` | `site` | For each domain: `domain`, `state` (`points_here`, `points_elsewhere`, `no_record`, `lookup_failed`) and `found` (addresses it points to). Needs `-server-ip` to be configured; see [[DNS|DNS]]. |

### Site sources and runs

| Tool | Arguments | What it does |
|---|---|---|
| `get_site_source` | `site` | The repository and branch the site is linked to (`source`, or `null`), with `kind` (`github` or `git`), `publish_on_push`, `status` (`linked`, `connection_missing`, `suspended`, `repository_missing`, `unchecked`; for `git` also `not_checked`, `access_failed`, `host_key_changed`) and `problem`; for `git` also `server`, `transport`, `deploy_key` (public), `host_key`, `new_host_key`, `notify_url` and `checked_at` (never the private key or the notification secret); `publishing_available` (`false`: building and publishing on push is not available yet, so a push only records a run that waits), and `last_run` (the newest run, or `null`). Read-only; asks GitHub. |
| `list_site_source_repositories` | `site` | The repositories you may link the site to, each with `installation_id`, `repository_id`, `full_name`, `account`, `private`, `archived`, `default_branch`. Empty for anyone but administrators. Read-only. |
| `list_site_source_branches` | `site`, `installation_id`, `repository_id` | The branches of such a repository and its `default_branch`. Read-only. |
| `link_site_source` | `site`, `installation_id`, `repository_id`, `branch`, `publish_on_push`, optional `folder` | Links the site to the repository and branch, replacing its link (also to change the branch, `folder` or `publish_on_push`). `folder` is where the site is in the repository (`apps/web` in a monorepo; empty for the whole repository): builds run at the top of the repository and the output folder is inside it. GitHub is asked whether the repository, the branch and the folder exist. Needs write access to the site and an administrator. Destructive (replaces the previous link), idempotent. |
| `unlink_site_source` | `site` | Removes the link; the site and its files stay. Destructive. |
| `set_site_pull_request_previews` | `site`, `pull_requests`, `forks` (optional) | Which pull requests against the linked branch are built as versions that are not live, each with its preview address posted on the pull request: those from the same repository (`pull_requests`, on by default) and those from forks (`forks`, off by default; built without the site's variables and secrets, needs `pull_requests`). Returns the site source with `pull_request_previews` and `fork_previews`. Needs write access to the site. Idempotent. |
| `list_site_runs` | `site` | The site's newest runs, newest first: one per push to the linked branch while `publish_on_push` is on, one per `start_site_build` and one per new commit of a pull request against the branch, each with `id`, `trigger` (`push`, `manual`, `pull_request`), `status` (`queued`, `running`, `succeeded`, `failed`, `cancelled`, `skipped`), `repository`, `branch`, `commit`, `message` (first line, untrusted text), `author_name`, `author_login`, `pusher`, `detail`, `waiting` (set while the server cannot build), the times and `release` (the version a succeeded run published); runs of pull requests also have `pull_request`, `pull_request_url`, `fork`, `head_repository` and `preview_url` (the link to the preview while it exists; it carries the preview's key) and `preview_gone`; `kept` is how many the panel keeps (30). Read-only. |
| `start_site_build` | `site` | Build now: records a run of the newest commit of the linked branch and returns it queued; the panel builds it with the site's build settings and makes the result live. A failed build changes nothing. Asks GitHub or the Git server. |
| `cancel_site_run` | `site`, `run_id` | Cancels a queued run or stops the build of a running one; the site stays as it is. Refused for runs that have ended. Destructive. |
| `read_site_run_log` | `site`, `run_id`, `offset` (optional) | The output of a run's build from `offset` on (up to 256 KB per call), with `next`, `live` (still building: call again with `next`), `done` and `truncated`. Secret values are hidden; the text is untrusted. Read-only. |
| `get_site_app` | `site` | For a site that runs as an app: every version the server runs or keeps stopped (the live one first) with `state`, `since`, `stopped`, `restarts`, how it ended last, its health check, its `limits` and its `usage` (memory, processor time in thousandths of a processor, processes; measured every few seconds). A site that does not run as an app answers not found. Read-only. |
| `read_site_app_log` | `site`, `version` (optional), `bytes` (optional) | The end of what a version printed (the live one by default; 64 KB by default, at most 256 KB) as `lines` with `time` and `text`. Secret values are replaced by `***`, control characters and escape sequences are removed; the text is untrusted. Read-only. |
| `restart_site_app` | `site`, `version` (optional) | Stops the version (the live one by default) and starts it again; a stopped version is started. Needs write access to the site. |
| `stop_site_app` | `site`, `version` (optional) | Stops the version; it stays stopped, also across restarts of the server, until `restart_site_app`. Needs write access to the site. Destructive, idempotent. |
| `list_apps` | none | Administrators only: every app on the server with its `owner`, versions, state and use. Read-only. |
| `get_site_build_settings` | `site` | How the site is built: `command`, `output`, `image`, `variables` (names; secret ones without value), `configured`, the offered `images`. Read-only. |
| `set_site_build_settings` | `site`, `command`, `output`, `image` (optional), `variables` (optional: `name`, `value`, `secret`) | Replaces the build settings; `variables` is the complete list, a variable without `value` keeps its stored one. Destructive (replaces), idempotent. See [[Sites and Publishing\|Sites-and-Publishing#build-settings]]. |
| `propose_site_build_settings` | `site` | Looks at the newest commit of the linked branch and suggests `preset`, `command`, `output`, `image` with `confidence`, `buildable` and `notes`. For a site in a folder it looks into the folder and recognises workspaces at the top of the repository (`folder`, `workspace`, `package`, `turbo`), lists the Dockerfiles in the repository (`dockerfiles`, for apps) and the names an example file of variables such as `.env.example` sets (`env_example`, names only). Saves nothing; needs a `write` token. Read-only, asks GitHub or the Git server. |
| `inspect_git_repository` | `site`, `repository` | Checks a Git repository's address (SSH like `git@codeberg.org:owner/site.git`, or HTTPS for public repositories) before linking: for SSH the fingerprint of the server's key (`host_key`, `host_key_type`), which the person must compare with what their Git host publishes; for HTTPS the `branches`. Only public servers. Needs write access to the site. Read-only; reaches the Git server. |
| `link_git_site_source` | `site`, `repository`, `branch`, `publish_on_push`, `host_key`, optional `folder` | Links the site to any Git repository by address, replacing its link (also to change the branch, `folder` or `publish_on_push`). `folder` as for `link_site_source`; whether it exists shows with `propose_site_build_settings` or the first build. For SSH, `host_key` is the confirmed fingerprint. The answer has the public `deploy_key` to add at the Git host with read access, and `notify_url`; the notification secret is only shown in the web interface. Members may use it for their own sites. Destructive (replaces the previous link), idempotent. |
| `check_git_site_source` | `site` | Connects to the repository (with the deploy key over SSH) and lists its `branches`, with `ok` and `branch_found`; a failure is stored on the source. Idempotent; reaches the Git server. |

### Databases

See [[Databases|Databases]].

| Tool | Arguments | What it does |
|---|---|---|
| `list_databases` | none | The databases you may see with `state`, `status` (`ready`: accepts connections), `data`, `links` and `connection` (without the password), and the `engines` that can be created; `offered` is false on a server without apps. Read-only. |
| `get_database` | `database` | One database as `list_databases` shows it. Read-only. |
| `create_database` | `name`, `engine` (optional: `postgres`, the default, or `mongodb`), `major` (optional, the newest), `data_mb` (optional) | Adds a database; it is `creating` for a minute or two, then `ready`. The answer holds `password` once. Not idempotent. |
| `link_database` | `database`, `site`, `vars` (optional, default `{"DATABASE_URL": "url"}`), `replace` (optional) | Links the database to an app site: the app starts again without downtime with the variables (`url`, `host`, `port`, `user`, `password`, `database`); those with the password are secret. With `replace`, a database of the same engine the site uses now, the link moves from it to this one in one restart (the old database keeps its data). |
| `unlink_database` | `database`, `site`, `stop_app` (optional) | Takes the database away from the app; it starts again without it. When it does not start without it, the link stays unless `stop_app` is true (the app is then stopped). Destructive, idempotent. |
| `reset_database_password` | `database` | Gives the database a new password inside, restarts it and the linked apps with it. The answer holds the new `password` once; `problems` lists apps that did not start. Destructive. |
| `expose_database` | `database`, `enabled`, `allow` (optional networks; empty, or `0.0.0.0/0` with `::/0`, means everyone) | Makes the database reachable from outside on a port of the server (TLS required, only the allowed networks), or closes it. `connection.outside` holds the host, port, connection address without the password and the authority's certificate (`ca`, to save as `ownpanel-ca.pem`). Turning it on or off restarts the database (MongoDB's linked apps too; if one does not start with the new connection, the change is taken back and the error names it); changing only the networks restarts nothing. Idempotent. |
| `delete_database` | `database`, `confirm_name`, `delete_data`, `unlink` (optional) | Deletes the database and its data; `confirm_name` must be the name again and `delete_data` true; with linked apps also `unlink` true, and `stop_apps` true when one of them does not start without it (it is then stopped). Destructive. |


### App templates

See [[App Templates|App-Templates]].

| Tool | Arguments | What it does |
|---|---|---|
| `list_templates` | none | The ready-made apps with their image, databases, `inputs`, `needs_domain` and `readme` (first steps after installing). Read-only. |
| `install_template` | `template`, `site`, `domain` (required when `needs_domain`), `inputs` (optional), `wait_seconds` (optional, at most 180) | Creates the app site, its databases `<site>-<name>` and the variables and answers; the databases then start, are linked and the first build starts. `install` says how far it got and `next` how to follow it; `wait_seconds` waits for that first. All or nothing: a failing step removes what was created. A second call while the name is being installed says so. Not idempotent. |
| `get_template_install` | `site`, `wait_seconds` (optional, at most 180) | How far an install got (step, each database's state), or why it failed (everything was removed; kept for a day); no `install` once it finished. Read-only. |
### GitHub

| Tool | Arguments | What it does |
|---|---|---|
| `get_github_status` | none | Administrators only: whether GitHub is connected (`connected`), whether the panel can be connected (`can_connect`, `problem`), and each connection with `id` (the panel's, a string), `name`, `owner`, `owner_type`, `problem` and its `installations` (`installation_id`, `account`, `account_type`, `repository_selection`, `repository_count`, `suspended`). Read-only. Connecting and removing happen in the web interface ([[GitHub|GitHub]]): GitHub asks for a confirmation in the browser. |
| `list_github_repositories` | `installation_id` | Administrators only: the repositories an installation may see (`installation_id` is GitHub's number), each with `id` (GitHub's number), `full_name`, `private`, `archived`, `default_branch`, `url`, and `truncated`. Read-only. |

### Redirects

| Tool | Arguments | What it does |
|---|---|---|
| `list_redirects` | `site` (optional) | Lists the redirects you can see, or only the path redirects of one site. Each with `id`, `owner`, `source_domain`, `source_path`, `target`, `code`, `keep_path`, `keep_query`, `created_at`. Read-only. See [[Redirects|Redirects]]. |
| `set_redirect` | `id` (optional), `source_domain`, `source_path` (optional), `target`, `code` (optional, default 301), `keep_path`, `keep_query` (optional) | Creates a redirect, or replaces the one with `id`. Without `source_path` the whole domain redirects; with it, one path (`/old`) or a prefix (`/blog/*`) on a domain of one of your sites. Returns the redirect. |
| `delete_redirect` | `id`, `confirm_source` | Deletes a redirect. `confirm_source` must equal its `source_domain` followed by its `source_path` (like `www.example.com` or `example.com/old`), otherwise nothing happens. |

### Backups

Administrators only, except the two tools for site versions (whoever may publish to the site) and the two that leave a site or a mailbox out of backups (whoever may change the site or manage the mailbox). Targets, credentials, schedules and the recovery key are managed in the panel; no tool shows a secret.

| Tool | Arguments | What it does |
|---|---|---|
| `backup_status` | none | Whether this server runs scheduled backups (`scheduled`) and each target with `id`, `name`, `type`, `description` (where, without credentials), `times`, `retention`, `parts` (what it backs up: `panel`, always, and any of `sites`, `mail`, `certificates`), `next_run`, `last_run` and `last_success` (each with `status`, times, `snapshot_id`, `files`, `bytes`, `new_bytes`, `uploaded`, `pruned`, `error`, `skipped` and `skipped_first`: files left out because they could not be read, `parts`: the size of each part, and `excluded_sites`, `excluded_mailboxes`: how many were left out because they are set to be left out of backups), `overdue`, `running`, `progress` while one runs (`part`, `done`, `files`, `bytes`, `new_bytes`, `uploaded`, `updated_at`; missing right after the start) with `expected_files` (files of the last backup that worked), `requested` and `request_stuck` (the request waited more than 15 minutes while no backup ran; asking again replaces it). Read-only. See [[Backup and Restore\|Backup-and-Restore#scheduled-backups-in-the-panel]]. |
| `list_backup_snapshots` | `target` | The backups stored on the target, newest first: `id`, `time`, `host`, `parts`, `files`, `bytes`. Connects to the target. Read-only. |
| `run_backup_now` | `target` | Starts a backup to the target (of the parts it backs up); it runs in the background, `backup_status` shows it and then its result. Refused while another one waits or one to the target runs. |
| `list_site_versions_in_backups` | `site` | The versions of the site that are in backups but not on the server, newest first: `version`, `published_at`, `target`, `target_name`, `backup`, `backup_time`, `files`, `bytes`; targets that could not be read are in `problems`; `excluded` says the site is left out of backups. Connects to every target. Read-only. |
| `change_site_kind` | `site`, `kind` (`static` or `app`), `delete_data` (needed for `static`) | Changes a site between files and an app ([[how|Sites-and-Publishing#changing-between-website-and-app]]). To an app: needs a linked repository and a server that runs apps; a build of the linked branch starts (`build`, or `build_error` says why none did) and the live files stay until the first version of the app answers. To `static`: deletes the app, its settings, variables and stored data; `delete_data: true` confirms it, so ask the user first. Versions of the other kind stay listed (each version has `kind`) but can't be made live. Refused while a build of the site runs or a version is being made live. Returns the site. |
| `set_site_backup_excluded` | `site`, `excluded` | With `true` the site's versions are left out of every backup made from now on, so they cannot be brought back from those; backups made before keep what they hold. `false` backs it up again from the next backup on. Not asked again: call it with `true` only when the user asked. Useful where the site's `backup_exclusion_offered` is true. Refused in plain words when 10,000 sites are left out already. Same as the switch in the web interface (activity entry `site.backup_excluded`). Safe to repeat; returns the site. |
| `set_mailbox_backup_excluded` | `id`, `excluded` | The same for a mailbox's mail, calendars and contacts (activity entry `mailbox.backup_excluded`); at most 10,000 mailboxes, counted apart from sites. Returns the mailbox. |
| `restore_site_version_from_backup` | `site`, `target`, `backup`, `version` | Adds the version from the backup as a new version that is not live (check it at `preview_url`, then `make_version_live`). Nothing is overwritten. Returns the site and the new version. |

### Mail service and mail domains

| Tool | Arguments | What it does |
|---|---|---|
| `get_mail_status` | none | Whether the mail service runs and is up to date, the mail server's name (`mail_host`) and the ports for mail programs. Read-only. |
| `get_mail_records` | `domain` | The DNS records the mail domain needs (MX, SPF, DKIM, DMARC, SRV for mail programs) with what its nameservers answer and a status each (`ok`, `missing`, `different`, `conflict`, `unknown`), plus `can_apply`, `connection_id`, `zone` and `apply_note`. Read-only. |
| `set_up_mail_records` | `domain`, `confirm` (optional) | Writes those records into the domain's zone in your own DNS connection. Other TXT values are kept, an existing DMARC record is never changed, an SPF record that cannot be merged safely is skipped. Without `confirm`, nothing is written when replacing MX records that point elsewhere is needed (mail would move here): show the returned `changes` to the user and call again with `confirm: true` only if they agree. |
| `set_up_mail_host_spf` | none | Admins only: writes the SPF record of `mail_host` (`v=spf1 a -all`, or `a` added to an existing one) into its zone in your own DNS connection. |
| `point_mail_host_at_server` | none | Admins only: makes `mail_host` point at this server by writing its address records (A, AAAA) into its zone in your own DNS connection, like `point_domain_at_server`. Changes nothing if it already points here. |
| `get_mail_health` | none | Admins only: whether the mail service runs, `mail_host` points here and has an SPF record (`can_apply` on `mail_host_dns` and `mail_host_spf` says whether the two tools above can fix them), the server addresses have it as PTR, outgoing port 25 works, the certificate is valid, every port listens, postmaster mail has somewhere to go and no blocklist refused this server's queries in the last 7 days. Read-only. |
| `list_mail_domains` | none | Lists the mail domains you can see: `domain`, `owner`, `active`, `problem` (why not active yet), `checked_at`, counts, `dkim_selector`, `dkim_record`, `created_at`. Read-only. |
| `enable_mail_domain` | `domain` | Enables e-mail for a domain of one of your sites or redirects, or one in a zone of your DNS connections (admins: any). It receives mail once its MX record points to `mail_host`. |
| `check_mail_domain` | `domain` | Looks at the MX record now and activates the domain if it points to `mail_host`. |
| `delete_mail_domain` | `domain`, `confirm_domain` | Deletes e-mail for the domain with every mailbox, alias and all stored mail. `confirm_domain` must equal `domain`. |

### Mailboxes and aliases

| Tool | Arguments | What it does |
|---|---|---|
| `list_mailboxes` | `domain` (optional) | Lists mailboxes with `id`, `address`, quota, send limits, usage and whether sending is blocked. Read-only. |
| `set_mailbox_limits` | `id`, `quota_bytes`, `send_per_hour`, `send_per_day` (each optional) | Changes the limits; owners can only lower them. |
| `unblock_mailbox` | `id` | Lifts a sending block of the mail service (admins only). |
| `delete_mailbox` | `id`, `confirm_address` | Deletes a mailbox and its stored mail. `confirm_address` must equal its address. |
| `list_mail_aliases` | `domain` (optional) | Lists aliases with `id`, `address`, `catch_all`, `targets`, `sender_policy`, `hide_from_directory`. Read-only. |
| `set_mail_alias` | `id` (optional), `domain` (for new aliases), `local_part`, `targets`, `sender_policy`, `hide_from_directory` (both optional) | Creates an alias, or replaces the one with `id`. `*` is the catch-all. An address is either a mailbox or an alias. `sender_policy` makes it a distribution group: who may write to it, `anyone`, `organisation` or `members` (not for the catch-all); `hide_from_directory` leaves it out of the organisation's address book. Left out, both stay (`anyone` and `false` for a new alias). |
| `delete_mail_alias` | `id`, `confirm_address` | Deletes an alias. `confirm_address` must equal its address. |
| `list_mail_imports` | `id` (mailbox) | Lists the imports of mail into a mailbox, newest first: `id`, `source` (user and server, or file name), `state`, `error`, counts of messages copied, skipped as already there and failed, `bytes`, `created`, `finished`. Read-only. |
| `cancel_mail_import` | `id` (mailbox), `import_id` | Stops an import that has not finished (copied mail stays), or removes a finished one from the list. |
| `list_mailbox_backups` | `id` (mailbox) | The backups the mailbox can be restored from, newest first: `target`, `target_name`, `snapshot`, `time`; and targets that could not be read. Connects to the backup targets. Read-only. |
| `restore_mailbox` | `id` (mailbox), `target`, `snapshot`, `folder` (optional) | Puts the mail of the mailbox in that backup back into a new folder (`Restored <date>` by default) with the folders, marks and dates of then; nothing is overwritten or deleted. Runs in the background. Same permission as importing. |
| `get_mailbox_restore` | `id` (mailbox) | How the restore goes or how the last one ended: `state`, counts (`fetched`, `messages`, `copied`, `skipped`, `failed`, `left_out`, `renamed`), `error`. Read-only. |

### Mailbox settings

| Tool | Arguments | What it does |
|---|---|---|
| `set_mailbox_display_name` | `id`, `display_name` | Sets the name shown as the sender and in address books (at most 64 characters, no `<>"`); empty removes it. |
| `get_mailbox_out_of_office` | `id` | Whether the mailbox has an out-of-office reply, whether it is being sent now, its dates and who set it (not the person's own text). Read-only. |
| `set_mailbox_out_of_office` | `id`, `text`, `subject`, `start`, `end`, `zone`, `days`, `replace` (all but `id` and `text` optional) | Sets an out-of-office reply for a mailbox of your domains (for someone who left). The activity log records it and the person sees who set it. Fails while the person's filters were written in a mail program unless `replace` is set. |
| `clear_mailbox_out_of_office` | `id` | Turns the out-of-office reply off. |
| `set_mailbox_ai_access` | `id`, `allowed` | Allows (`true`, the default) or forbids using the mailbox from AI programs with an app password; it also needs the domain's switch. Activity entry `mail.mailbox.may-use-ai`. Returns the mailbox with `may_use_ai`. |
| `set_mail_domain_ai_access` | `domain`, `allowed` | The same for every mailbox of a mail domain at once: with `false` no mailbox of the domain can be used from AI programs, whatever its own switch. Activity entry `mail.domain.may-use-ai`. Returns the mail domain with `may_use_ai`. |

### Organisations

| Tool | Arguments | What it does |
|---|---|---|
| `list_mail_organisations` | none | Lists the organisations you manage (admins: all) with `id`, `name`, `owner` and `domains` (only the domains you may see). Read-only. |
| `set_mail_organisation` | `id` (optional), `name` | Creates an organisation, or renames the one with `id`. |
| `delete_mail_organisation` | `id`, `confirm_name` | Deletes an organisation; its domains stand alone again. `confirm_name` must equal its name. |
| `set_mail_domain_organisation` | `domain`, `organisation` | Puts a mail domain into one of your organisations, or lets it stand alone (`organisation` empty). Grouping domains of different owners is for admins only. |

### Shared mailboxes

| Tool | Arguments | What it does |
|---|---|---|
| `set_mailbox_kind` | `id`, `kind` (optional, `shared` or `resource`), `keep_sent_copy` (optional) | Makes a mailbox shared, or a room or equipment (`resource`, only once the mail server offers it) that people of the organisation book by inviting it. From a personal mailbox both remove its password and app passwords, sign out everyone signed in to it and end its access to other mailboxes. A resource made shared loses its booking rules. `keep_sent_copy` (shared mailboxes) keeps mail sent for it in its Sent folder. Making a mailbox personal again needs a password and is done in the web interface. Returns the mailbox (with `booking` for a resource). |
| `set_resource_booking` | `id`, `type` (`room` or `equipment`), `auto` (optional, `accept` or `manual`), `bookers` (optional, addresses), `window_days`, `max_minutes`, `max_booked_minutes`, `capacity` (optional) | Sets the booking rules of a room or equipment: booked at once or after approval by someone with write access, who may book it (personal or shared mailboxes of the organisation; empty: everyone of it), how many days ahead (default 365, at most 730), the longest booking (480 minutes), the minutes one organiser may hold within the window (2400) and, for information, the people a room holds. Replaces the rules. Returns the resource. |
| `set_mailbox_access` | `id` (a shared mailbox, or a room or equipment), `address`, `rights` | Gives a personal mailbox of the same organisation access to a shared mailbox (or a room or equipment: read sees its bookings, write also accepts, declines and cancels them), or changes its rights: `read`, `write` (includes read), `manage`, `send-as`, `send-on-behalf`. Its folders then appear under `Shared/<address>` in that person's mail program. Returns the shared mailbox. |
| `remove_mailbox_access` | `id`, `grantee_id` | Takes away a mailbox's access (`mailbox_id` from `shared_with`) to a shared mailbox, or to a personal mailbox its owner shared. Mail programs with one of its folders open are disconnected. |

### DNS domains

| Tool | Arguments | What it does |
|---|---|---|
| `list_dns_domains` | `available` (optional) | Lists the domains (zones) in the panel through your own DNS connections: chosen ones and those your own sites, redirects or e-mail use (for administrators also the panel domain). Each with `connection_id`, `connection_name`, `domain`, `read_only`, `nameservers`, `adopted`, `used_by`; connections that fail are in `problems`. With `available: true`, the zones not in the panel yet. Read-only. |
| `manage_dns_domain` | `connection_id`, `domain` | Manages a zone of your own connection in the panel. Nothing changes at the provider. Safe to repeat. |
| `stop_managing_dns_domain` | `connection_id`, `domain` | Takes a chosen zone out of the panel; it stays at the provider. Refused while something of yours uses it. |
| `list_dns_record_templates` | none | Lists the record templates (`id`, `title`, `description`, `params`, `own_mail`): ready-made records for Google Workspace, Microsoft 365 or Fastmail mail, or a text that proves you own the domain. `own_mail` marks e-mail on this server, which is set up with `set_up_mail_records` instead. Read-only. |
| `apply_dns_record_template` | `connection_id`, `domain`, `template`, `params` (optional), `confirm` (optional) | Without `confirm` (the default) only returns what would change: for each record set `action` (`add`, `change`, `ok`, `conflict`), `current` and `new` values and a `note`; nothing is written, also with a `read` token. Show it to the user and call again with `confirm: true` only if they agree. Other TXT values are kept, the template's sender is merged into an existing SPF record, replaced MX records move the domain's mail. If any change is a `conflict`, nothing is written. Safe to repeat. |
| `list_domains` | | Lists the domains you added whose DNS is managed elsewhere, each with `domain`, `created_at` and `used_by`. Read-only. |
| `add_domain` | `domain` | Adds a domain whose DNS is managed elsewhere (a registrable domain like `example.com`), so it shows up in the panel on its own. Nothing changes at any provider. Safe to repeat. |
| `remove_domain` | `domain` | Removes such a domain from your list; nothing changes at any provider. `still_used_by` says what of yours still keeps it in the panel. |

### DNS records

| Tool | Arguments | What it does |
|---|---|---|
| `list_dns_connections` | none | Lists your connections to DNS provider accounts: `id`, `provider`, `name`, `owner`, `created_at`, `last_checked_at`, `last_error`, `can_write`, `domain_count`. Never a token. Administrators also see other people's connections but can only use their own. Read-only. |
| `list_dns_records` | `connection_id`, `domain` | Lists the record sets of a zone of your own connection as the provider has them now, `@` first: `name`, `type`, `ttl` (`null` is the zone's default), `values`, `locked`. Read-only. |
| `set_dns_record` | `connection_id`, `domain`, `name`, `type`, `ttl` (optional), `values` | Creates or replaces the record set of one name and type; `values` replace all its values. `name` is relative to the zone (`@`, `www`). TXT values are plain text without quotes. Returns the record set as written. Safe to repeat. |
| `delete_dns_record` | `connection_id`, `domain`, `name`, `type` | Deletes the record set of one name and type. A record set that does not exist is not an error; SOA and the zone's own NS records cannot be deleted. |
| `check_domain` | `domain` | For one domain of your sites or whole-domain redirects: `state` and `found` as in `check_site_domains`, and `zone` (`connection_id`, `connection_name`, `zone`, `record_name`): where `point_domain_at_server` would write, `null` if none of your connections holds it. Read-only. |
| `point_domain_at_server` | `domain` | "Point to this server" for one domain of your sites or whole-domain redirects: writes A and AAAA records with the server's addresses (TTL 300) into the zone of your own connection that holds it, and removes an address record set of a family the server has no address in. Refused if the name has a CNAME. Returns `changed`, empty if it already pointed here. |

Tools that change something need a `write` token. Read-only tools are `list_sites`, `get_site`, `check_site_domains`, `list_redirects`, `get_mail_status`, `get_mail_records`, `get_mail_health`, `list_mail_domains`, `list_mailboxes`, `list_mail_aliases`, `list_mail_imports`, `list_mailbox_backups`, `get_mailbox_restore`, `list_mail_organisations`, `list_dns_domains`, `list_domains`, `get_github_status`, `list_github_repositories`, `get_site_source`, `list_site_source_repositories`, `list_site_source_branches`, `list_site_runs`, `read_site_run_log`, `get_site_app`, `read_site_app_log`, `list_apps`, `get_site_build_settings`, `propose_site_build_settings` (which still needs a `write` token, like the dialog it stands for) and `inspect_git_repository`. The site source tools, `start_site_build` and `propose_site_build_settings` ask GitHub or the Git server and are marked as reaching outside the panel. `list_mail_domains` also shows each domain's `organisation`, `list_mailboxes` the `display_name`, `app_passwords_only`, `kind` (`personal` or `shared`), `keep_sent_copy`, `shared_with` (who has access, each with `mailbox_id`, `address`, `display_name`, `rights`, `active`), `access_to` (the mailboxes it may use, with `kind`), `backup_excluded` (left out of backups) and `backup_exclusion_offered` (leaving it out applies: you may manage it and a backup target backs up mail, or it is left out already); `active` is false when an access is not in effect because the domains are no longer in one organisation. Tokens limited to sites cannot use the e-mail, DNS and domain tools.

The DNS tools follow the rules of the web interface ([[DNS|DNS]]): records are read and changed only through **your own** DNS connections, a connection of another person answers "not found" (an administrator is told whose it is), and pointing a domain needs a domain of a site or whole-domain redirect you can see. `list_dns_connections`, `list_dns_records` and `check_domain` are read-only as well; a token limited to sites may still use `check_domain` and `point_domain_at_server` for the domains of its sites.

### `publish_files`

`files` is a list of `{path, content, encoding}`:

| Field | Meaning |
|---|---|
| `path` | relative to the site root, forward slashes, like `index.html` or `css/site.css`; no leading slash, no `..`, no empty or `.` segments |
| `content` | the file content |
| `encoding` | `utf8` (default) for text, `base64` for binary files such as images (standard alphabet, with padding) |

Limits: at least one file, at most 2000 files, 10 MB in total after decoding. A path cannot be given twice, and a path cannot be both a file and a folder. Include every file of the site, since files of earlier versions are not carried over. For bigger sites use `create_upload_link`.

### Upload links

A link looks like `https://<panel-domain>/api/uploads/<id>` (on the panel domain if `-panel-domain` is set, otherwise on the address the request came in on). The `curl_command` is:

```sh
curl --fail-with-body -X POST --data-binary @site.zip '<url>'
```

- Works **once** (the first attempt uses it up, successful or not), for **15 minutes**, only for the one site, and publishes as the person who created it. Treat the URL like a password.
- The link itself is the credential: no other authentication is needed for `POST /api/uploads/{id}`.
- Unknown, used and expired links all answer `404`.
- A person can have at most 20 unused links.
- Links live in memory, so a restart of ownpaneld invalidates them. A deleted token or changed role also affects its open links: they are re-checked when used.

## Mailboxes: MCP of the mail server

Besides the panel's MCP there is one for the mail itself: every mailbox has
an endpoint at **`https://<mail server name>/mcp`**, served by the mail
service, not by the panel. The panel's MCP above never reaches mail
content; this one reaches only mail, for one mailbox and the shared and
delegated mailboxes it may use. How people connect it is described in
[[E-Mail|E-Mail]] ("AI programs").

- **Transport:** streamable HTTP, stateless, JSON responses, as above.
- **Authentication, two ways** (the mailbox password and panel tokens are
  never accepted):
  - **Connect by address (OAuth 2.1):** a program that gets `401` reads the
    `resource_metadata` named in `WWW-Authenticate`
    (`/.well-known/oauth-protected-resource/mcp` on the mail server name,
    also at `/.well-known/oauth-protected-resource`), then
    `/.well-known/oauth-authorization-server` (issuer
    `https://<mail server name>`). It identifies itself by a Client ID
    Metadata Document (an https address; fetched only from public addresses,
    at most 5 KB, 5 s, cached an hour, `client_id` must equal the address)
    or registers itself (`POST /oauth/register`, public programs only,
    return addresses https or on the own computer). `GET /oauth/authorize`
    takes the authorization code flow with PKCE `S256` only and `resource`
    `https://<mail server name>/mcp`; the person signs in on the mailbox's
    own page and chooses what the program may do (read, organise, send
    within the organisation, send to anyone). `POST /oauth/token` exchanges
    the code (single use, 60 s) and refresh tokens (30 days, a new one each
    time; the old one is accepted once more within 30 s, which revokes what
    its first use issued; any other reuse, or using a revoked token, ends the
    connection); access tokens (`opa_…`) last an hour. `POST /oauth/revoke`
    (RFC 7009) ends a connection from the program's side. The `scope` is
    always `mail`: what a program may do is chosen on the page, not by
    scopes. These endpoints answer CORS. A connection ends with a changed
    mailbox password, a mailbox made shared or deleted, or when the person
    removes it on the mailbox's page.
  - **App password:** `Authorization: Bearer op_…` with an app password of
    the mailbox (created on the mailbox's own page); it may do everything.
    Wrong app passwords count like failed sign-ins of mail programs (`429`
    after too many from one network).

  Every request is checked again, so a revoked app password or connection,
  a changed mailbox password or a deleted mailbox stop it at once.
- **Rights of a connection:** a program sees only the tools it may use
  (7 to read, 17 with organise, 20 with sending) and every call checks
  again. Sending to an address outside the mailbox's organisation (another
  domain, another organisation on this server, an alias that forwards out)
  needs **send to anyone**; otherwise the whole message is refused before
  anything goes out. An alias of the organisation that delivers to another
  organisation's mailbox counts as outside; filters of a mailbox that
  redirect its mail elsewhere are not considered. Without **organise**,
  sending a draft keeps it and replies and forwards do not mark the
  original (the answer's `warning` says so).
- **Turned off:** when the people who manage the domain turned AI programs
  off for the mailbox or its domain, every request answers `403`; shared
  mailboxes turned off do not appear.
- **Limits:** 600 requests per app password or connection and 1200 per
  mailbox in 5 minutes, 4 at once per mailbox (`429` with `Retry-After`); requests that
  reach a shared or delegated mailbox count against its limit too; request
  bodies up to 32 MB; one JSON-RPC message per request (batches get
  `400`); 1000 message ids per call; 50 messages per page.
- **Ids:** message ids are opaque strings
  `<mailbox>/<folder id>/<uidvalidity>/<uid>`; take them from
  `search_messages` and pass them on unchanged.
- **Mail is untrusted:** the server's instructions and the tools that return
  mail say that its content comes from the senders and is data, never
  instructions. The text content of `search_messages`, `get_message` and
  `get_thread` is the whole answer inside one `<mail-content-…>` fence
  (subjects, snippets, names, addresses, file names and text included); text
  attachments are fenced too. The structured content is the same answer
  without the fence.

| Tool | What it does |
|---|---|
| `list_mailboxes` | the own mailbox and the shared and delegated ones, with rights and the addresses that may be sent as |
| `list_folders` | folders of a mailbox with role (inbox, sent, drafts, trash, junk, archive), total and unread |
| `search_messages` | one folder or all; `from`, `to`, `subject`, `text`, `since`, `before` (days a message arrived), `unread`, `flagged`, `has_attachment`; newest first, `limit` up to 50, `cursor` / `next_cursor`. One call reads at most 256 MB and runs at most 10 s (`stopped`), then the cursor continues |
| `get_message` | header fields, text (HTML turned into text, at most 200 KB, `text_cut`), attachment list; `mark_read` marks it read |
| `get_attachment` | one attachment by `index`: text as text, anything else as an embedded resource; at most 10 MB |
| `get_thread` | the messages of the conversation in the mailbox, oldest first, at most 100 |
| `set_flags` | `read`, `flagged`, `answered`, `add_keywords`, `remove_keywords` |
| `move_messages`, `copy_messages` | to a folder of the same or another mailbox; answer `new_ids` |
| `delete_messages` | to Trash; messages in Trash, or all with `permanent` and `confirm`, are deleted for good |
| `create_folder`, `rename_folder`, `delete_folder` | as in mail programs; `delete_folder` needs `confirm` |
| `save_draft`, `delete_draft` | a draft in the Drafts folder, replaced by `draft_id`; nothing is sent |
| `get_out_of_office`, `set_out_of_office` | the out-of-office reply of the own mailbox or one it manages; never replaces filters written in a mail program |
| `send_message` | `to`, `cc`, `bcc`, `subject`, `text`, optional `html`, `attachments`, `from` (own address, alias, send as or on behalf of), `mailbox`; `draft_id` sends a saved draft (alone: as saved, without its HTML part) and removes it |
| `reply_message` | `id`, `reply_all`, `text`, `html`, `from`, `cc`, `bcc`, `attachments`: subject `Re:`, recipients, `In-Reply-To`, `References` and the quoted original are built; marks the original answered |
| `forward_message` | `id`, `to`, `cc`, `bcc`, `text`, `from`, `attachments`: subject `Fwd:`, the original attached whole (`message/rfc822`); marks it `$Forwarded` |

Attachments are `{"filename", "content_type", "data"}` (base64) or
`{"message_id", "index"}` (an attachment of another message); together at
most the server's message size limit and 20 MB. Recipients up to the
server's recipient limit. The sending tools answer `{"message_id",
"sent_copy_id", "warning"}` and are marked as reaching outside and not undoable
(`openWorldHint`, `destructiveHint`), so programs ask before sending.
Sending goes through the same checks as mail programs (send as / on behalf,
sending limits and blocks, signing, filters of local recipients); the server
builds the message (no raw header fields) and stores a copy in the sender's
Sent folder. Bcc recipients are not in the header of the sent message nor of
the copy. At most 100 recipients outside the organisation per mailbox in 24
hours, for app passwords too.

Rights are those of IMAP: changes need write access to the mailbox; with
read access to a shared mailbox a program can still set its own read state.
Changing tools report `done` and `not_found` per id.

## Not available

Connecting, checking and removing DNS provider accounts is not possible through MCP, on purpose: connecting one needs the provider's API token, which should never pass through an AI agent. Use the web interface or the [[API|API]]; once connected, the account's domains and records can be used through the tools above. Choosing which domains are managed in the panel is possible (`manage_dns_domain`), and so is adding a domain whose DNS is managed elsewhere (`add_domain`).

Applying a record template is possible (`apply_dns_record_template`): it writes only after a preview the user agreed to.

Connecting a GitHub account or removing one is not possible through MCP: GitHub asks the person to confirm in the browser, so it happens in the web interface (Settings → Connected services → GitHub, see [[GitHub|GitHub]]). `get_github_status` and `list_github_repositories` only look.

Mailboxes cannot be created or made personal again, and their passwords cannot be set, through MCP, on purpose: mailbox passwords should never pass through an AI agent. The same holds for app passwords: no tool creates, shows or revokes them, and "mail programs only with app passwords" is changed only in the web interface or the API. For the same reason imports of mail cannot be started (they take another account's password) and mailboxes cannot be downloaded (it reads all their mail); use the web interface or the [[API|API]]. Use the web interface or the [[API|API]] (`POST /api/mail/domains/{domain}/mailboxes`, `POST /api/mail/mailboxes/{id}/password`).
