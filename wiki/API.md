# API

The panel's web interface uses the same HTTP API that scripts can use. It is served on the panel's address under `/api/`. Requests and responses are JSON, except archive uploads, which send the raw file as the request body.

## Authentication

| Client | How |
|---|---|
| Programs (scripts, CI) | `Authorization: Bearer op_…` with an access token |
| Browsers | the session cookie `__Host-ownpanel_session` (over plain HTTP: `ownpanel_session`), set by `POST /api/login` or `POST /api/setup` |

- Access tokens are described in [[Users and Access|Users-and-Access]].
- If an `Authorization` header is present it must be `Bearer <token>`; a wrong token is refused right away with `401`. Otherwise the cookie is used. A stale cookie just means nobody is signed in.
- **Cookie requests that change something** (anything but `GET` and `HEAD`) must send the header `X-Ownpanel-Request: 1`, otherwise they get `403`. Token requests do not need it.
- If an `Origin` header is sent on a changing request without a token, its host must equal the request's `Host`, otherwise `403` ("requests from other web sites are not allowed"). The API never allows cross-origin requests (no CORS).
- Tokens and passwords can only be managed when signed in with a password, not with a token.
- Some routes are open: `GET /api/session`, `POST /api/setup` (needs the setup code), `POST /api/login`, `POST /api/logout`, `POST /api/password-reset`, `POST /api/password-reset/confirm` (the link is the credential), and `POST /api/uploads/{id}` (the link is the credential).

```sh
curl -H "Authorization: Bearer op_…" https://panel.example.com/api/sites
```

## Errors

Errors are JSON with a readable sentence:

```json
{"error": "Site not found"}
```

| Status | Meaning |
|---|---|
| `400` | bad input: invalid JSON, name, domain, archive, password, setup code, record |
| `401` | not signed in, wrong credentials, or an invalid token |
| `403` | known, but not allowed (read-only or site-limited token, not an admin, missing header) |
| `404` | missing, or not visible to you (the two look the same); unknown endpoint |
| `422` | a build ran and failed; the answer carries its result |
| `409` | cannot be done in the current state: name taken, nothing to go back to, last admin, user still owns sites, setup already done, another import of the mailbox running |
| `413` | a file or part of an upload is too large |
| `429` | the build service is busy, too many failed sign-in attempts, too many sign-ins at the same moment, Hetzner's or GitHub's request limit was reached, or too many mail imports in an hour |
| `502` | the change is saved but the web server could not be updated yet (the loop retries): then with `"code": "not_applied"`; or, without that code, an outside service such as Hetzner, GitHub or another mail server is unavailable or refused and nothing was changed (for an import: its answer, never the password) |
| `507` | not enough free disk space on the server (mail import) |
| `500` | something went wrong on the server; the details are only in the log |

Responses carry `Cache-Control: no-store`. Request bodies that are JSON are limited to 1 MB; archives to 512 MB.

## Ids

Every id the API returns or takes is a **string**: `"id": "42"`, `"connection_id": "7"`, `"mailbox_id": "12"`, and the same text in paths (`/api/redirects/42`). Treat ids as opaque: do not parse them as numbers, compare them or rely on their order; ids created later may not be digits. Records that existed before keep their number as text. A path id that does not name anything you may see answers `404`. This includes the id of a mail import (`"id": "42"`, newer ones like `"01jx3k5m7n9p1q3r5s7t9v1w3x"`).

## Objects

**Site:** `{"name", "domains": [..], "owner", "kind", "app", "current_release", "releases": [..], "versions": [Version, …], "preview_addresses": bool, "backups": bool, "backup_excluded": bool, "backup_exclusion_offered": bool}`. `backup_excluded`: the site's files are left out of every backup (see [[Backup and Restore|Backup-and-Restore#what-is-backed-up]]). `backup_exclusion_offered`: leaving the site out of backups applies, so the switch is shown: the caller may change the site (not a read-only token) and a backup target backs up `sites`, or the site is left out already (so it can be taken in again); in the answers for one site and in the list. `backups` is only in the answer to `GET /api/sites/{name}`: true when backup targets are set up (also ones that no longer back up sites: their older backups can still hold versions) and the caller may restore versions of the site (not for read-only tokens), so older versions can be looked for in backups. `releases` lists version ids oldest first; `current_release` is empty until a version is live. `versions` lists the same versions newest first with their state; `preview_addresses` tells whether versions can be opened on an address of their own (an admin set a domain for previews). `kind` is `"static"` (files) or `"app"` (a [[site that runs as an app|Sites-and-Publishing#sites-that-run-as-an-app]]); `app` is only there for apps: `{"health_path", "health_timeout_seconds", "preset", "port", "variables": [{"name", "value", "secret"}, …]}`. `port` is `0` when the app's own port is used. `variables` are what the running app gets; a secret variable comes without `value`: its value is never in any answer after it was saved. `variables_unreadable: true` when the stored variables cannot be read (the server's secret key changed): `variables` is then empty, and going live, previews and other settings changes are refused (`409`) until the variables are sent again in full.

**Version:** `{"id", "live": bool, "pending": bool, "preview_url", "pull_request", "restored_from"}`. `restored_from` is the id of the version in a backup this one was restored from (left out for other versions). `pending` is true for a version published without making it live that has not been live since. `preview_url` opens the version (live or not) and works for anyone who has it; `""` without a domain for previews. `pull_request` is the number of the pull request the version is the preview of (left out for other versions); such a version is removed when the pull request is closed, unless it was made live. See [[Sites and Publishing|Sites-and-Publishing#previews-of-pull-requests]]. Versions of apps also have `"app": {"state", "message", "image_gone", "recipe"}`: `state` is `ready`, `switching` (being made live) or `failed` (making it live failed; `message` says why); `image_gone` means it was removed to make room and must be built again before it can go live; `recipe` is `dockerfile` or the preset it was built with.

**Publication** (the answer to publishing): a Site plus `{"published_release", "published_live": bool, "preview_url"}` for the new version. When only the web server could not be updated (`502` with `"code": "not_applied"`), the answer carries the Publication next to `error`: the version exists.

**Build result** (the answer to building a site): `{"status", "reason", "message", "exit_code", "log_tail", "publication"}`. `status` is `succeeded`, `failed`, `cancelled` or `skipped` (a newer build of the site replaced it before it started); `reason` says why it failed: `exit` (the command failed, `exit_code` is set), `timeout`, `memory`, `disk`, `output` (the output folder is missing, holds something that is not a plain file or folder, is too large or cannot be published), `source`, `unprotected` or `internal`. `log_tail` is the end of the build's log with the values of `secrets` replaced by `***`; it is left out when a secret is shorter than 4 characters. `publication` is the Publication after success.

**User:** `{"id", "name", "email", "role", "created_at"}`, role `"admin"` or `"member"`; `email` is `""` when the person has none.

**Token:** `{"id", "name", "access", "sites", "created_at", "last_used_at", "expires_at", "expired"}`. `sites` is `null` for all sites; `expires_at` is `null` for a token that never expires. Creating a token also returns `"token"` (the secret, shown once).

**Activity:** `{"id", "at", "actor", "action", "target", "detail"}`.

**DNS connection:** `{"id", "provider", "name", "owner", "created_at", "last_checked_at", "last_error", "can_write", "zone_count"}`. `can_write` and `zone_count` are `null` while unknown; the token is never returned.

**Record set:** `{"name", "type", "ttl", "values": [..], "locked"}`. `name` is `@` for the zone itself; `ttl` is `null` for the zone default; TXT values are plain text.

**GitHub connection:** `{"id", "app_id", "name", "slug", "owner", "owner_type", "html_url", "settings_url", "created_by", "created_at", "last_checked_at", "last_error", "installations": [{"id", "account", "account_type", "repository_selection", "suspended", "repository_count", "settings_url", "sites"}, …]}`. `sites` lists the sites linked to one of the installation's repositories, `[{"site", "repository", "repository_id", "branch"}, …]` (only in `GET /api/github` and `POST /api/github/refresh`, otherwise empty). `owner_type` and `account_type` are `"user"` or `"organization"`; `repository_selection` is `"all"` or `"selected"`; `repository_count` is `null` until listed. `id` is the panel's id of the connection, a string like every id the panel makes; `app_id`, the installations' `id` and the repositories' `id` are GitHub's own ids and stay numbers. The app's key and secrets are never returned.

**GitHub repository:** `{"id", "installation_id", "owner", "name", "full_name", "private", "archived", "default_branch", "html_url"}`.

**Site source:** `{"site", "source", "publishing_available", "last_run"}`. `source` is `null` when the site is not linked, else `{"kind", "repository", "repository_id", "installation_id", "account", "url", "branch", "publish_on_push", "folder", "status", "problem", "linked_by", "linked_at", "pull_request_previews", "fork_previews"}`: `kind` is `"github"` or `"git"`; `folder` is where the site is in the repository (`apps/web`; `""` for the whole repository): builds run at the top of the repository and the output folder is inside it; for GitHub `repository` is `owner/name` as last seen and `installation_id` is left out once the connection was removed; `status` is `linked`, `connection_missing`, `suspended`, `repository_missing` or `unchecked` (then `problem` says why); `pull_request_previews` (default `true`) and `fork_previews` (default `false`) say which pull requests are built as previews (GitHub only). For `"git"` (a repository by address, [[Git repositories|Git-Repositories]]) `repository` is the address and the source also has `server`, `transport` (`ssh` or `https`), `deploy_key` (the public key to add at the Git host), `host_key` and `host_key_type` (the confirmed server key's fingerprint), `new_host_key` (a different key the server shows now), `notify_url` (or `notify_problem` without a panel domain with HTTPS) and `checked_at`; `status` is `linked`, `not_checked`, `access_failed` or `host_key_changed`. The private key and the notification secret are never part of it. `publishing_available` is `false` on a server without the build environment: pushes are recorded and wait. `last_run` is the site's newest run or `null`. See [[Sites and Publishing|Sites-and-Publishing#source-repository-and-branch]].

**Run:** `{"id", "site", "trigger", "status", "repository", "ref", "branch", "commit", "short_commit", "commit_url", "message", "author_name", "author_login", "pusher", "detail", "waiting", "created_at", "started_at", "finished_at", "release", "pull_request", "pull_request_url", "fork", "head_repository", "preview_url"}`. `id` is a string; `trigger` is `"push"`, `"manual"` (Build now; `pusher` names who) or `"pull_request"` (a pull request against the linked branch, built as a version that is not live: `pull_request` is its number, `pull_request_url` its page, `message` its title, `ref` `refs/pull/<n>/head`; `fork` is true for one from a fork, `head_repository` names the fork; `preview_url` is the link to the preview it published while that exists, with its key, and `preview_gone` is true once it no longer does); `status` is `queued`, `running`, `succeeded` (built and made live), `failed`, `cancelled` or `skipped` (replaced by a newer run before it started); `release` is the version a succeeded run published; `commit` is the full commit id; `commit_url` its page on GitHub; `message` (first line, at most 200 characters), `author_name` and `pusher` come from the repository and are plain text, not markup; `waiting` is set on a queued run while the server cannot build; `detail` says why a run was skipped, failed or cancelled. See [[GitHub|GitHub#what-happens-on-a-push]].

**Run log:** `{"run_id", "status", "text", "offset", "next", "done", "truncated", "live"}`. `text` is the output of the run's build from `offset` (bytes) on, at most 256 KB, with secret values replaced by `***`; it is what the build printed: show it as text. Ask again with `offset=next` to read on. `live` is true while the build runs and its output grows; `done` once the run has ended and `text` reaches the end. `truncated`: the output was longer than the panel keeps (1 MB): its middle is left out.

**App version:** `{"version", "live", "state", "since", "stopped", "started_at", "retry_at", "restarts", "exit_code", "out_of_memory", "message", "health", "health_since", "health_message", "long_unhealthy", "limits": {"memory_bytes", "cpu_millis", "processes", "log_bytes"}, "usage": {"memory_bytes", "cpu_millis", "processes", "at"}}`: one version of a site's app as the server runs it. `state` is `running`, `starting`, `restarting` (it ended by itself and starts again at `retry_at`), `crash_loop` (it ended five times within ten minutes; still started again), `failed` (it could not be started), `stopped`, `paused` (the server stopped every app while the protection of apps is missing) or `unknown`, since `since`; `stopped` is true when someone stopped it. `restarts` counts the starts after it ended by itself; `exit_code`, `out_of_memory` and `message` say how it ended last. `health` is `starting`, `healthy`, `unhealthy` or left out (no health check). `limits` are what it may use (`cpu_millis`: thousandths of a processor); `usage` what it uses now, measured by the kernel for the app and its helpers every 5 seconds (`cpu_millis` averaged since the previous measurement, memory without file contents the kernel may drop), left out while it does not run or before the second measurement.

**Build settings:** `{"site", "configured", "command", "output", "image", "variables": [{"name", "value", "secret"}, …], "updated_by", "updated_at", "images": [..], "builds_available", "folder"}`. `configured` is false until settings were saved. `folder` is the folder of the site's source in its repository (`""` for none): `command` runs at the top of the repository and `output` is inside `folder`. Secret variables never carry a `value`. `images` are the build environments this server offers; `builds_available` whether it builds sites at all.

**Build settings proposal:** `{"site", "branch", "commit", "preset", "name", "confidence", "buildable", "settings": {"command", "output", "image"}, "package_manager", "also": [..], "notes": [..], "folder", "workspace", "package", "turbo"}`: what the files of the newest commit of the linked branch suggest. For a site in a folder, `folder` names it, the command runs at the top of the repository and `output` is inside the folder; `workspace` (`pnpm`, `npm`, `yarn` or `bun`) is set when the folder is a package of a workspace at the top, `package` is its package name and `turbo` whether Turborepo builds it ([[Sites and Publishing|Sites-and-Publishing#sites-in-a-folder-of-a-repository-monorepos]]). `preset` is `next`, `astro`, `eleventy`, `vite`, `hugo`, `jekyll`, `html` or `""`; `confidence` `high`, `medium`, `low` or `none`; `buildable` false when this server cannot build it as proposed (the notes say why).

**Redirect:** `{"id", "owner", "source_domain", "source_path", "target", "code", "keep_path", "keep_query", "created_at"}`. `source_path` is `""` for a whole-domain redirect, otherwise `/exact` or a prefix `/path/*`; `code` is `301`, `302`, `307` or `308`. See [[Redirects|Redirects]].

Domains whose DNS is managed elsewhere: kept in your panel as domains of their own, with nothing at any DNS provider. Each person has their own list; another person's entry answers `404`, also for administrators.

| Method | Path | Who | Request | Response |
|---|---|---|---|---|
| `GET` | `/api/domains` | anyone, not site-limited | | list of Domain, by name |
| `POST` | `/api/domains` | password sign-in or unrestricted write | `{"name": "example.com"}` | Domain. Only registrable domains (no subdomains, no IP addresses, non-ASCII in `xn--` form); `400` otherwise. Adding it again is fine |
| `DELETE` | `/api/domains/{domain}` | same | | `{"name", "used_by"}`. Removes only the entry; nothing changes at any provider. `used_by` lists what of yours still uses a name in the domain, so it stays in the panel through that. `404` if it is not in your list |

**Domain:** `{"name", "created_at", "used_by"}`; `used_by` as for Zone below.

**Zone:** `{"connection_id", "connection_name", "name", "read_only", "nameservers": [..]}`. `nameservers` are the provider's nameservers to enter at the domain's registrar.

**Mail domain:** `{"domain", "owner", "active", "activated_at", "checked_at", "problem", "mailboxes", "aliases", "dkim_selector", "dkim_record", "created_at", "organisation", "may_use_ai"}`. `may_use_ai` (true by default): the domain's mailboxes may be used from AI programs; false turns it off for all of them. `organisation` is `null` when the domain stands alone, else `{"id", "name", "own", "domains": [..]}`: `own` is false when an administrator put the domain into someone else's organisation, `domains` are its other domains you may see. `active` turns true once the domain's MX record (asked at its authoritative nameservers) points to the mail host; only then is mail received for it. `problem` says why it is not active yet. `dkim_record` is the public TXT value for `<dkim_selector>._domainkey.<domain>`; the private key is never returned.

**Mailbox:** `{"id", "address", "domain", "local_part", "owner", "quota_bytes", "send_per_hour", "send_per_day", "created_at", "display_name", "app_passwords_only", "usage", "kind", "keep_sent_copy", "shared_with", "access_to", "backup_excluded", "backup_exclusion_offered", "may_use_ai"}`. `may_use_ai` (true by default): the mailbox may be used from AI programs with an app password; it only works while the mail domain's `may_use_ai` is true too. `quota_bytes` `0` means no limit. `display_name` (may be empty) is shown as the sender's name; with `app_passwords_only` mail programs sign in only with app passwords. `usage` is `{"used_bytes", "messages", "blocked", "blocked_reason", "blocked_at"}` as reported by the mail service, or `null` when it could not be asked. `kind` is `personal` or `shared` (nobody signs in; people with access use it with their own mailbox); `keep_sent_copy` (shared only) keeps mail sent for it in its Sent folder. `shared_with` lists the mailboxes with access to this one, `[{"mailbox_id", "address", "display_name", "rights", "active"}]`; `access_to` those this one may use, `[{"mailbox_id", "address", "kind", "rights", "active"}]`. `backup_excluded`: its mail, calendars and contacts are left out of every backup. `backup_exclusion_offered`: leaving it out applies, so the switch is shown: the caller may manage the mailbox (mail write) and a backup target backs up `mail`, or it is left out already. Rights are `read`, `write` (includes read), `manage`, `send-as` and `send-on-behalf`; `active` is false when the access is not in effect (the two domains are no longer in the same organisation). Password hashes are never returned.

**Organisation:** `{"id", "name", "owner", "domains": [..], "created_at"}`. `domains` are only those you may see (an administrator may have put someone else's domain into your organisation). Groups mail domains; mailboxes share only within one organisation (see [[E-Mail|E-Mail]]).

**App password:** `{"id", "name", "created_at", "last_used_at", "last_used_network"}`. `last_used_network` is the /24 (IPv4) or /48 (IPv6) of the last sign-in, never the full address. Only the answer to creating one also has `"password"`; it is never shown again.

**Alias:** `{"id", "address", "domain", "local_part", "catch_all", "targets": [..], "owner", "created_at", "sender_policy", "hide_from_directory"}`. Local part `*` is the domain's catch-all. `sender_policy` says who may write to it (a distribution group): `anyone`, `organisation` (addresses of the domain's organisation) or `members` (the addresses it delivers to); `hide_from_directory` leaves it out of the organisation's address book (once that exists).

**Mail status:** `{"mail_host", "service_set_up", "reachable", "in_sync", "problem", "listeners": [{"name", "address", "listening", "error"}], "certificate_expires", "queue_length", "client": {"server", "imap_port", "smtp_port", "smtp_starttls_port", "user_name_is_address"}}`.

**Mail records:** `{"domain", "mail_host", "records": [{"kind", "type", "name", "fqdn", "want", "found", "status", "note"}], "can_apply", "connection_id", "zone", "apply_note"}`. `kind` is `mx`, `spf`, `dkim`, `dmarc`, `srv-submissions`, `srv-imaps`, `autoconfig`, `autodiscover`, and, when the mail server name serves calendars and contacts, `srv-caldav`, `txt-caldav`, `srv-carddav` and `txt-carddav` (SRV `_caldavs._tcp`/`_carddavs._tcp` `0 1 443 <mail host>.` and TXT `path=/dav/` at the same names, `"optional": true`, written with the others); `autoconfig` and `autodiscover` are CNAMEs to the mail host with `"optional": true` (recommended, mail works without them), judged by where the name leads: `ok` when it resolves to the server's addresses only (a CNAME to the mail host or A/AAAA records), `missing`, `different` (it leads elsewhere; `found` lists those addresses) or `unknown` (also when the server's addresses are not set). Applying creates the CNAME where the name is unused, replaces a CNAME that leads elsewhere and skips names with other records; `found` are the values the domain's authoritative nameservers answer; `status` is `ok`, `missing`, `different`, `conflict` (needs a person, never changed automatically: several SPF or DMARC records, SPF with `+all`/`?all` or more than 10 lookups) or `unknown` (the lookup failed). For SPF, `want` is the existing record with `mx` added; an existing DMARC record is `ok` whatever it says. `can_apply` is true when the domain lies in a zone of exactly one of **your own** DNS connections with write access (never someone else's, also not for admins) and you may write; `connection_id` and `zone` then name it and `name` is relative to that zone, otherwise `connection_id` and `zone` are empty, `name` is relative to the mail domain and `apply_note` says why.

**Mail record changes:** `{"changes": [{"kind", "type", "name", "action", "old", "new", "needs_confirm", "note", "optional"}], "applied"}`. `action` is `create`, `replace`, `add` (to other TXT values, which stay), `keep` or `skip`. Only replacing MX records that do not point to the mail host has `needs_confirm` (mail would move here). `applied` is `false` only when such a change was not confirmed; nothing was written then.

**Mail health:** `{"mail_host", "checks": [{"id", "state", "found", "expected", "detail", "can_apply"}]}` with the checks `service`, `mail_host_dns`, `mail_host_spf`, `ptr`, `outbound_port`, `certificate`, `listeners`, `postmaster`, `blocklists`, `self_service` in this order; `state` is `ok`, `warning`, `error` or `unknown` (a lookup or the mail service could not be asked). IPv4 addresses without a PTR naming `mail_host` are an error, IPv6 ones a warning. The outbound port check is reused for 10 minutes. `mail_host_spf` looks at the SPF record of `mail_host` itself (bounces and SRS-forwarded mail use it as sender domain): `expected` is `v=spf1 a -all`, or the existing record with `a` added; a missing or unmerged record is a `warning`, an SPF record that cannot be merged safely a `warning` without `expected`. `can_apply` is true on `mail_host_spf` (when it is not `ok`) and on `mail_host_dns` (when it is an `error` and the name has no CNAME record; with one, `detail` says so) when an admin's own DNS connection holds the zone of `mail_host` with write access: `POST /api/mail/host-spf` and `POST /api/mail/host-address` can then write the record. `self_service` says whether mailbox users have their own sign-in page on `mail_host`: a `warning` when `mail_host` equals the panel domain, the mail service has no web socket (`-mail-web`) or there is no certificate yet, an `error` when the mail service could not set up its web socket (`found` says why).

**Record template:** `{"id", "title", "description", "params": [{"id", "label", "description", "placeholder", "optional"}], "own_mail"}`. `own_mail` marks the entry for e-mail on this server, which has no records of its own here: set them up with `POST /api/mail/domains/{domain}/records`. **Template result:** `{"template", "zone", "changes": [{"name", "type", "action", "current", "new", "note"}], "applied"}`; `action` is `add`, `change`, `ok` (already as it should be) or `conflict` (cannot be set up automatically, `note` says why); `current` and `new` are all values of the record set before and after (for TXT including the values that are kept).

## Routes

"Anyone" means any authenticated person or token. "Write" means a token needs `write` access; limited tokens work only on their sites. "Admin" means the admin role with a password sign-in or an unrestricted `write` token. Details are in [[Users and Access|Users-and-Access]].

### Session and account

| Method | Path | Who | Request | Response |
|---|---|---|---|---|
| `GET` | `/api/session` | open | | `{"setup_required": bool, "setup_complete": bool, "user": User or null, "via": "session" or "token" or null, "password_reset": bool}`; `password_reset` tells whether a forgotten password can be reset by e-mail |
| `POST` | `/api/setup` | open, needs setup code | `{"setup_code", "name", "password"}` | `201` User; sets the session cookie. `409` once set up |
| `POST` | `/api/login` | open | `{"name", "password"}`; `name` may be the e-mail address | User; sets the cookie. With two-factor sign-in on: `202 {"code": "two_factor_required", "error"}` and a cookie `__Host-ownpanel_pending` (over plain HTTP: `ownpanel_pending`) that lasts 5 minutes, no session yet; continue with `POST /api/login/two-factor`. `401` wrong credentials, `429` throttled |
| `POST` | `/api/login/two-factor` | open, needs the cookie from `202` | `{"code"}`: a code from the authenticator app or a backup code (dashes, spaces and case do not matter) | User; sets the session cookie and clears the waiting one. `400` no code, `401` with `"code": "invalid_code"` (wrong or used code) or `"sign_in_expired"` (no or expired waiting sign-in: sign in again), `429` too many wrong codes, `502` the codes cannot be checked (see [[Users and Access\|Users-and-Access#two-factor-sign-in]]) |
| `POST` | `/api/password-reset` | open | `{"email"}` | `204` whether or not the address belongs to someone; `400` not an address, `404` the panel cannot send e-mail, `429` too many requests |
| `POST` | `/api/password-reset/confirm` | open | `{"token", "password"}` | `204`; ends all sessions of that person. `400` link invalid, used or expired, or password not allowed |
| `POST` | `/api/logout` | open | | `204`; clears the cookie |
| `PUT` | `/api/account/password` | password sign-in | `{"current", "new"}` | `204`; ends your other sessions |
| `PUT` | `/api/account/email` | password sign-in | `{"email", "current"}`; `""` removes the address; `current` is your current password | User. `400` invalid address or missing or wrong current password, `409` the address belongs to someone else, `429` too many wrong passwords |
| `POST` | `/api/account/logout-everywhere` | password sign-in | | `204`; ends all your sessions, this one included, and clears the cookie. Tokens keep working |
| `GET` | `/api/account/two-factor` | password sign-in | | `{"enabled": bool, "backup_codes_left": n}` |
| `POST` | `/api/account/two-factor/setup` | password sign-in | | `{"secret", "uri", "qr"}`: the key for the app, the `otpauth://` link and that link as a QR code (one string per row, `1` for a dark square). Replaces a key that was not confirmed yet. `409` when it is on already |
| `POST` | `/api/account/two-factor/enable` | password sign-in | `{"code"}` from the app | `{"backup_codes": [10 codes]}`, shown only here. `401` `invalid_code`, `400` no code, `409` not set up or on already, `429` |
| `POST` | `/api/account/two-factor/backup-codes` | password sign-in | `{"code"}` from the app or a backup code | `{"backup_codes": [10 codes]}`; the old ones stop working. `400` no code, `401` `invalid_code`, `409` it is off, `429` |
| `POST` | `/api/account/two-factor/disable` | password sign-in | `{"code"}` from the app or a backup code | `204`. `400` no code, `401` `invalid_code`, `409` it is off, `429` |

### Connected programs (OAuth)

Only when the panel has a domain (see [[MCP|MCP#connect-with-sign-in-oauth]]); otherwise these answer `404`.

| Method | Path | Who | Request | Response |
|---|---|---|---|---|
| `GET` | `/.well-known/oauth-authorization-server` | open, any origin | | the authorization server metadata (RFC 8414) |
| `GET` | `/.well-known/oauth-protected-resource/mcp`, `/.well-known/oauth-protected-resource` | open, any origin | | the metadata of the MCP endpoint (RFC 9728): `resource`, `authorization_servers`, `scopes_supported: ["ownpanel"]` |
| `GET` | `/api/auth/oauth2/authorize` | the browser | OAuth 2.1 authorization request (PKCE S256, `resource` = the MCP address) | redirects to the sign-in page (`/?return_to=…`), the consent page (`/oauth/consent?request=…`) or back to the program |
| `POST` | `/api/auth/oauth2/token`, `/revoke`, `/introspect`, `/register` | open, any origin | as in OAuth 2.1, RFC 7009, RFC 7662 (programs with a secret), RFC 7591; registering is limited to 20 programs an hour per address | tokens are bound to the MCP address and work only there |
| `GET` | `/api/auth/oauth2/request?id=` | password sign-in | | `{"client": {"client_id", "client_name", "kind", …}, "scopes": [{"name", "description"}], "resource", "redirect_uri"}`. `404` expired or not yours |
| `POST` | `/api/auth/oauth2/consent` | password sign-in | `{"request", "accept": bool}` | `{"redirect_to"}`: send the browser there |
| `GET` | `/api/auth/oauth2/consents` | password sign-in | | `{"consents": [{"client", "scopes", "created_at", "updated_at"}]}`: the programs you allowed |
| `POST` | `/api/auth/oauth2/consents/revoke` | password sign-in | `{"client_id"}` | `204`; the program's tokens stop working. `404` no such program |

### Access tokens

| Method | Path | Who | Request | Response |
|---|---|---|---|---|
| `GET` | `/api/tokens` | password sign-in | | list of Token (your own) |
| `POST` | `/api/tokens` | password sign-in | `{"name", "access": "read" or "write", "sites": null or ["name", …], "expires_in_days": null or 1 to 3650}` | `201` Token with `token`. `expires_in_days` missing or `null`: never expires |
| `DELETE` | `/api/tokens/{id}` | password sign-in | | `204` |

### Sites

| Method | Path | Who | Request | Response |
|---|---|---|---|---|
| `GET` | `/api/sites` | anyone | | list of Site you may see |
| `GET` | `/api/sites/{name}` | anyone, own site | | Site |
| `PUT` | `/api/sites/{name}` | write; creating needs an unrestricted token | `{"domains": ["example.com"]}`; to create an app also `"kind": "app"` and optionally `"app": {"health_path", "health_timeout_seconds", "preset", "port"}` | Site. Creates the site if the name is free, otherwise replaces its domains. With `"kind": "app"` it only creates: `409` when the name is taken, `503` when the server cannot run apps right now, `400` for settings that are not valid (`health_path` a path starting with `/`, `health_timeout_seconds` 5 to 600, `preset` `""`, `astro` or `nextjs`, `port` 1 to 65535 or `0`) |
| `PUT` | `/api/sites/{name}/app/settings` | write, own site | `{"health_path", "health_timeout_seconds", "preset", "port"}` (empty fields get their defaults: `/`, 60, recognise; `port` left out keeps the port the app has, `0` is the app's own port) | Site. `404` for a site that does not run as an app. A new check reaches the running version without a restart. A new `port` [restarts the live version without downtime](Sites-and-Publishing#changing-what-a-running-app-gets) and answers once that is done; `409` with `"code": "app_unhealthy"` when it did not answer with the new port: nothing was changed and the old one keeps serving |
| `PUT` | `/api/sites/{name}/app/variables` | write, own site | `{"variables": [{"name": "API_URL", "value": "https://api.example.com"}, {"name": "API_KEY", "value": "…", "secret": true}]}`: the complete list; a variable without `value` keeps the value it has (so secret values need not be sent again), a new one needs one, and so does a secret one sent with `"secret": false` | Site; secret values are never in it. Restarts the live version without downtime like a new `port` (same `409`). `400` for names that are not upper-case letters, digits and `_`, that the server sets (`PORT`, `HOSTNAME`, `HOME`, `PATH`, `GCONV_PATH`, `LD_…`, `OWNPANEL_…`), twice, values with a line break or a zero byte, values over 32 KB, secret values under 4 characters, more than 50 variables or more than 128 KB together. Messages name the variable, never its value |
| `GET` | `/api/apps/offered` | signed in | | `{"offered"}`: whether sites that run as an app can be created on this server (the app service runs and the build service builds their images) |
| `DELETE` | `/api/sites/{name}` | write, unrestricted | | `204` |
| `POST` | `/api/sites/{name}/deployments` | write, own site | raw `.zip` or `.tar.gz` body; `?live=false` adds the version without making it live | `201` Publication |
| `POST` | `/api/sites/{name}/rollback` | write, own site | optional `{"release": "<id>"}`; no body means the last earlier version that was live | Site. For an app it answers once the switch is done ([[without downtime|Sites-and-Publishing#going-live-without-downtime]]), which can take up to the site's `health_timeout_seconds`. `409` with `"code": "app_unhealthy"` when the version did not answer in time (the live one keeps serving) and `"code": "app_rebuild"` for a version that must be built again |
| `PUT` | `/api/sites/{name}/backup` | write, own site | `{"excluded": bool}` | Site. Leaves the site's files out of every backup, or takes them in again; activity entry `site.backup_excluded`. `409` when 10,000 sites are left out already (the most the backups can take): take one in again first, or when the backup settings would grow too large for the backup service |
| `GET` | `/api/sites/{name}/backup-versions` | write, own site | | `{"versions": [{"id", "published_at", "target", "target_name", "backup", "backup_time", "files", "bytes"}, …], "problems": [{"target", "target_name", "error"}, …], "excluded": bool}`: the versions in backups that are not on the server, newest first, each with the newest backup that holds it. Connects to every backup target; one that cannot be read is in `problems`, with what is wrong in plain words (details in the server log), and so is a target that does not back up sites and holds no versions. `excluded`: the site is left out of backups, so backups made since hold none of its versions. Only versions published since the site was created; `409` while the backups of the site are being looked through already. Empty lists without backup targets. See [[Sites and Publishing\|Sites-and-Publishing#getting-an-older-version-back-from-a-backup]] |
| `POST` | `/api/sites/{name}/backup-versions/restore` | write, own site | `{"target", "backup", "version"}` from the list | `201` Publication: the version is added as a new one that is not live (`published_live: false`). `404` when the target, the backup or the version in it is not there (it says so when the site is left out of backups), `409` when the version is on the server already or another version of the site is being restored, `400` when what came back is not a valid version, `503` when the target cannot be reached |
| `GET` | `/api/sites/{name}/icon` | anyone, own site | | the icon of the live version: a `<link rel="icon">` (or `shortcut icon`, `apple-touch-icon`) in `index.html` pointing at a file in the same version or a `data:` URL up to 64 KB, else `favicon.svg`, `favicon.png`, `favicon.ico` or `apple-touch-icon.png`; PNG, ICO, SVG, WebP, GIF or JPEG up to 256 KB. Nothing is fetched from elsewhere. `404` if there is none |
| `POST` | `/api/sites/{name}/builds` | admins (signed in, or an unrestricted write token) | `multipart/form-data` with two parts in this order: `settings` (JSON `{"command", "output", "image", "env": {..}, "secrets": {..}, "live"}`) and `source` (the source tree as `.tar.gz`, up to 512 MB) | `201` Build result once the build has ended. A build that ran and failed answers `422` with `"code": "build_failed"` next to the result; one replaced by a newer build of the site before it started `409` with `"code": "build_replaced"`. `429` when the build service is busy, `502` when it is unavailable. See [[Sites and Publishing\|Sites-and-Publishing#building-a-site-from-its-source]] |
| `GET` | `/api/sites/{name}/source` | anyone, own site | | Site source. Asks GitHub (through the list kept for a minute) whether the repository is still there and refreshes its name |
| `PUT` | `/api/sites/{name}/source` | write, own site, and the repository must be usable by you (administrators only) | `{"installation_id", "repository_id", "branch", "publish_on_push", "folder"}` (`folder` optional, e.g. `apps/web`) | Site source. Links the site, replacing its link. `400` for an invalid branch name or a branch the repository does not have, and for a folder that is not valid or not on the branch; `404` for a repository you may not use, one the connection does not see, or a site you may not see |
| `DELETE` | `/api/sites/{name}/source` | write, own site | | `204`; `404` if the site is not linked |
| `PUT` | `/api/sites/{name}/source/previews` | write, own site | `{"pull_requests", "forks"}` | Site source. Which pull requests against the linked branch are built as previews: those from the same repository (`pull_requests`) and those from forks (`forks`, needs `pull_requests`; built without the site's variables). `400` for `forks` without `pull_requests`; `409` when the site is not linked to a GitHub repository. Linking anew keeps the setting |
| `GET` | `/api/sites/{name}/source/repositories` | anyone, own site | | `{"connected", "repositories": [GitHub repository with "account", …], "problems": [..], "truncated"}`: the repositories you may link the site to. Empty (and `connected` false) for anyone but administrators. `problems` lists accounts that could not be listed |
| `GET` | `/api/sites/{name}/source/branches?installation_id=…&repository_id=…` | own site, repository usable by you | | `{"branches": [..], "default_branch", "truncated"}` |
| `POST` | `/api/sites/{name}/source/git/inspect` | write, own site | `{"repository": "git@codeberg.org:owner/site.git"}` | `{"repository", "server", "transport", "host_key", "host_key_type", "pinned", "branches", "default_branch", "truncated"}`: the address in its canonical form; for SSH the fingerprint (`SHA256:…`) of the server's key to confirm (`pinned`: the site already trusts it), for HTTPS the branches of the public repository. `400` for an address that is refused, `502` when the server cannot be reached, `429` too many checks. See [[Git repositories\|Git-Repositories]] |
| `PUT` | `/api/sites/{name}/source/git` | write, own site | `{"repository", "branch", "publish_on_push", "host_key", "folder"}` (`host_key`: the confirmed fingerprint, SSH only; `folder` optional, checked for its form only: whether it exists shows with the proposal or the first build) | Site source. Links the site to the repository by address, replacing its link; keeps the deploy key and notification address of an earlier link by address. The answer carries `notify_secret` when the notification address was made now; it is never shown again. `409` when the server now shows another key than `host_key` |
| `POST` | `/api/sites/{name}/source/git/check` | write, own site | | Site source with `{"ok", "branches", "default_branch", "truncated", "branch_found"}`: connects with the deploy key and lists the branches; a failure is stored on the source (`status` `access_failed` or `host_key_changed`) |
| `POST` | `/api/sites/{name}/source/git/host-key` | write, own site | `{"host_key": "SHA256:…"}` | Site source. Trusts the key the server shows now if its fingerprint is the given one; `409` otherwise |
| `POST` | `/api/sites/{name}/source/git/deploy-key` | write, own site | | Site source with a new deploy key; the old one stops working for the site at once. `409` for HTTPS sources |
| `POST` | `/api/sites/{name}/source/git/notify-secret` | write, own site | | Site source with a new notification address and `notify_secret`, shown only here |
| `GET` | `/api/sites/{name}/runs` | anyone, own site | | `{"site", "runs": [Run, …], "kept", "publishing_available"}`: the newest runs, newest first; `kept` is how many the panel keeps per site (30) |
| `POST` | `/api/sites/{name}/runs` | write, own site | | `201` Run (queued): Build now. Builds the newest commit of the linked branch with the site's build settings and makes it live. `409` without build settings, without a usable link or when the branch is gone; `503` on a server without the build environment |
| `POST` | `/api/sites/{name}/runs/{id}/cancel` | write, own site | | Run. Cancels a queued run, or stops the build of a running one (waits up to 15 s for it to end). `409` for a run that has ended; `404` for a run of another site |
| `GET` | `/api/sites/{name}/runs/{id}/log?offset=…` | anyone, own site | | Run log |
| `GET` | `/api/sites/{name}/build-settings` | anyone, own site | | Build settings |
| `PUT` | `/api/sites/{name}/build-settings` | write, own site | `{"command", "output", "image", "variables": [{"name", "value", "secret"}, …]}` | Build settings. Replaces them; `variables` is the complete list. A variable without `value` keeps its stored value (so secret values need not be sent again); a new one needs one, and so does a secret one sent with `"secret": false` (a stored secret is never shown). `400` with a message that names the variable, never its value. See [[Sites and Publishing\|Sites-and-Publishing#build-settings]] |
| `GET` | `/api/sites/{name}/build-settings/proposal` | write, own site | | Build settings proposal. Downloads the newest commit of the linked branch from GitHub (up to 256 MB, 2 minutes). `409` when the site is not linked, the link is not usable or the site's folder is not in the commit |
| `GET` | `/api/sites/{name}/app` | anyone, own site | | `{"site", "versions": [App version, …]}`: the site's app, the live version first. `404` when the site does not run as an app (like a missing site), also when the server has no app service or it does not answer |
| `GET` | `/api/sites/{name}/app/log?version=…&bytes=…` | anyone, own site | | `{"site", "version", "lines": [{"time", "text"}, …]}`: the end of what a version printed (`version` empty: the live one), `bytes` default 64 KB, at most 256 KB. The values of the app's secret variables are replaced by `***`; control characters, terminal escape sequences and characters that change the direction of text are removed, invalid UTF-8 is replaced and lines are cut at 16 KB. The text is still untrusted: show it as text |
| `GET` | `/api/sites/{name}/app/log/live?version=…&bytes=…` | anyone, own site | | Server-sent events: `version` (the version followed, as JSON), then one `line` event per line (`{"time", "text"}`, the end of the log first, then new lines as they come), comments every 20 s, and `end` (JSON: why, or `""`) when the version is removed, the app service goes away, 30 minutes passed, or (checked every 2 minutes) you may no longer read it, e.g. your token was deleted or you signed out; open it again then. At most 6 live logs per person and 64 on the server (`429`). Errors before the first event are JSON |
| `POST` | `/api/sites/{name}/app/restart` | write, own site | empty, or `{"version"}` | App version: stops the version (the live one without `version`) and starts it again; a stopped version starts |
| `POST` | `/api/sites/{name}/app/stop` | write, own site | empty, or `{"version"}` | App version: stops it; it stays stopped, also when the server restarts, until it is started again |
| `POST` | `/api/uploads/{id}` | open (upload link) | raw archive body | `201` Publication (made live or not, as the link was created); `404` for unknown, used or expired links |
| `GET` | `/api/previews/certificate-allowed?domain=<name>` | only the web server on this machine | | `200` if the name is the preview address of a kept version, else `404`. Asked by Caddy before it obtains a certificate for a preview ([[Security|Security#previews]]) |

### Users and activity

| Method | Path | Who | Request | Response |
|---|---|---|---|---|
| `GET` | `/api/users` | admin | | list of User |
| `POST` | `/api/users` | admin | `{"name", "email", "password", "role"}`; `email` optional | `201` User. `409` name or address taken |
| `PUT` | `/api/users/{id}` | admin | any of `{"role", "email", "password"}`; `""` removes the address | User; a new password ends all of that person's sessions |
| `DELETE` | `/api/users/{id}` | admin | | `204`; `409` for the last admin or a user who owns sites, domain redirects or mail domains |
| `DELETE` | `/api/users/{id}/two-factor` | admin | | User; turns two-factor sign-in off for someone who lost their app and backup codes. Check who asks first. `403` for your own account (use `/api/account/two-factor/disable`) |
| `GET` | `/api/activity?limit=50` | admin | `limit` 1 to 200 (default 50) | list of Activity, newest first |

### Server and DNS

| Method | Path | Who | Request | Response |
|---|---|---|---|---|
| `GET` | `/api/server` | anyone | | `{"ips": [..]}`: the addresses given with `-server-ip` |
| `GET` | `/api/apps` | admins (signed in, or an unrestricted token) | | `[{"site", "owner", "known", "versions": [App version, …]}, …]`: every app on the server with what it uses; `known` is false for an app whose site is gone (it is being removed). `503` when the app service does not answer |
| `GET` | `/api/apps/status` | admins (signed in, or an unrestricted token) | | `{"available", "reason", "detail", "apps", "max_apps", "running", "failing", "unhealthy", "max_memory_bytes", "max_cpu_millis", "default_memory_bytes", "default_cpu_millis", "app_bytes", "disk_bytes", "free_bytes"}`: whether this server can run apps. `running` counts the versions that run, `failing` those that keep crashing or cannot start, `unhealthy` those that run but fail their health check. Without `available`, `reason` is one of `off`, `system`, `runtime`, `install`, `limits`, `disk`, `network`, `preparing`, `worker`, `not_configured`, and `detail` the technical cause ([[Installation\|Installation#running-apps]]) |
| `GET` | `/api/builds/status` | admins (signed in, or an unrestricted token) | | `{"available", "reason", "detail", "slots", "running", "waiting", "max_memory_bytes", "max_cpu_millis", "max_seconds", "workspace_bytes", "cache_bytes", "disk_bytes", "free_bytes", "images": [..]}`: whether this server can build sites. Without `available`, `reason` is one of `off`, `system`, `runtime`, `install`, `limits`, `disk`, `network`, `images`, `offline`, `preparing`, `worker`, `not_configured`, and `detail` the technical cause ([[Installation\|Installation#building-sites]]) |
| `GET` | `/api/dns/connections` | anyone, not site-limited | | list of DNS connection (yours; admins see all) |
| `POST` | `/api/dns/connections` | password sign-in or unrestricted write | `{"provider": "hetzner", "name", "token"}` | `201` DNS connection |
| `POST` | `/api/dns/connections/{id}/check` | password sign-in or unrestricted write, your own | | DNS connection; the outcome is in `last_error` |
| `DELETE` | `/api/dns/connections/{id}` | same as above; admins may remove anyone's | | `204` |
| `GET` | `/api/dns/zones` | anyone, not site-limited | | `{"zones": [Zone, …], "problems": [{"connection_id", "connection_name", "error"}]}`: the zones of your connections that are in the panel (chosen, or used by your own site, redirect or mail domain, or for administrators the panel domain) |
| `GET` | `/api/dns/zones/available` | same | | the same shape: the zones of your connections that are not in the panel yet |
| `PUT` | `/api/dns/connections/{id}/zones/{zone}/managed` | password sign-in or unrestricted write, your own connection | | Zone. Manages the zone in the panel; nothing changes at the provider. Repeating is fine. `404` if the connection has no such zone |
| `DELETE` | `/api/dns/connections/{id}/zones/{zone}/managed` | same | | `204`. Stops managing it; nothing is deleted at the provider. `409` while something of yours uses it, `404` if it was not chosen |
| `GET` | `/api/dns/connections/{id}/zones/{zone}/records` | anyone, not site-limited, your own connection | | list of Record set |
| `PUT` | `/api/dns/connections/{id}/zones/{zone}/records/{name}/{type}` | write, unrestricted, your own connection | `{"ttl": 3600 or null, "values": [..]}` | Record set as written |
| `DELETE` | `/api/dns/connections/{id}/zones/{zone}/records/{name}/{type}` | same | | `204`; deleting a missing record set is fine |
| `GET` | `/api/dns/templates` | anyone, not site-limited | | list of Record template |
| `POST` | `/api/dns/connections/{id}/zones/{zone}/templates/{template}` | preview: anyone, not site-limited, your own connection; with `confirm`: write, unrestricted | `{"params": {"value": "…"}, "confirm": false}` (empty body is the same) | Template result. Without `confirm` nothing is written. With `confirm` every `add` and `change` is written; `409` (nothing written) if a change is a `conflict` or the zone is read-only, `400` for missing or invalid parameters and for the template `own-mail` |
| `GET` | `/api/sites/{name}/domains/status` | anyone, own site | | list of `{"domain", "state", "found": [..], "zone": null or {"connection_id", "connection_name", "zone", "record_name"}}`; `state` is `points_here`, `points_elsewhere`, `no_record` or `lookup_failed`. `409` if no `-server-ip` is set |
| `POST` | `/api/sites/{name}/domains/{domain}/point` | write, own site | | `{"changed": [Record set, …]}` |
| `GET` | `/api/dns/domain-status?domain=<domain>` | anyone; a domain of a site you may see or of a domain redirect you may see | | one element of the site domain status list above. `404` for other domains |
| `POST` | `/api/dns/point` | write; same domains | `{"domain": "www.example.com"}` | `{"changed": [Record set, …]}`, like the site route |
| `POST` | `/api/dns/connections/{id}/zones` | password sign-in or unrestricted write, your own connection | `{"name": "example.com"}` | `201` Zone, managed in the panel right away. Only registrable domains (no subdomains). `409` if it exists already |
| `DELETE` | `/api/dns/connections/{id}/zones/{zone}` | same | `{"confirm": "<zone name>"}` | `204`. `400` if `confirm` does not match; `409` while a site, redirect, mail domain or the panel domain (of anyone) uses a domain in the zone, listing them, or if the zone is protected at the provider |

**Zone:** `{"connection_id", "connection_name", "name", "read_only", "nameservers", "adopted", "used_by"}`. `adopted` is true when you chose to manage it here; `used_by` describes what of yours uses a domain in it and so keeps it in the panel; things of other people do not count here (they only block deleting the zone).

### Redirects

| Method | Path | Who | Request | Response |
|---|---|---|---|---|
| `GET` | `/api/redirects` | anyone | | list of Redirect you may see (admins: all), sorted by domain and path |
| `GET` | `/api/sites/{name}/redirects` | anyone, own site | | list of the path redirects on the site's domains |
| `POST` | `/api/redirects` | write; domain redirects need a token that is not limited to sites | `{"source_domain", "source_path", "target", "code", "keep_path", "keep_query"}` | `201` Redirect |
| `PUT` | `/api/redirects/{id}` | write; owner, admin, or (path redirects) whoever may change the site | same as `POST` | Redirect |
| `DELETE` | `/api/redirects/{id}` | same | | `204` |

### Backups

Scheduled backups to S3 or SFTP ([[Backup and Restore|Backup-and-Restore#scheduled-backups-in-the-panel]]). Admins only (a password sign-in or an unrestricted `write` token); members and other tokens get `403` (`404` for the recovery key).

| Method | Path | Request | Response |
|---|---|---|---|
| `GET` | `/api/backups` | | `{"scheduled", "can_connect", "recovery_key_set", "recovery_key_unconfirmed", "targets": [Backup target, …]}`. `recovery_key_set`: targets use a recovery key (a failed first try does not count); `recovery_key_unconfirmed`: nobody confirmed yet that it is kept safe, so the page can fetch it again. `scheduled` is false when the server was not installed with `install.sh`: then nothing runs on a schedule and "back up now" answers `409` |
| `POST` | `/api/backups/test` | Target settings | `{"ok", "state", "error"}`: writes, reads and deletes a small object. `state` is `empty` (nothing set up there), `ours` (backups this server's recovery key opens) or `other` (backups made with another key). A failed connection is `200` with `ok: false` and `error`, in plain words (details in the server log) |
| `POST` | `/api/backups/targets` | `{"name", "settings": Target settings, "schedule": Schedule (optional), "retention": Retention (optional), "parts": ["panel", "mail"] (optional, default all)}` | `201` `{"target": Backup target, "recovery_key"}`. Sets the target up. `recovery_key` is there until an admin confirms it is kept safe (below), and only for a password sign-in: with an access token it is left out and shown at an administrator's next password sign-in. After it was confirmed it is never shown again. `409` for a name in use, a place with backups made with another key or when the backup settings would grow too large for the backup service, `503` when the target cannot be reached |
| `GET` | `/api/backups/targets/{id}` | | Backup target |
| `PATCH` | `/api/backups/targets/{id}` | `{"name"}` and/or `{"settings": Target settings}` and/or `{"parts": [..]}` | Backup target. Secret settings left empty keep the stored ones (as long as the type stays). New settings are tested and must lead to the same backups (`409` otherwise). `parts` as for adding. `409` when the backup settings would grow too large for the backup service |
| `DELETE` | `/api/backups/targets/{id}` | | `204`. The backups on the target stay |
| `POST` | `/api/backups/targets/{id}/test` | | `{"ok", "state", "error"}` as above; `ok` only when the target's own backups are there. The result is kept in `checked_at`, `check_error` |
| `PUT` | `/api/backups/targets/{id}/schedule` | Schedule | Backup target. `409` when the backup settings would grow too large for the backup service |
| `PUT` | `/api/backups/targets/{id}/retention` | Retention | Backup target. `409` when the backup settings would grow too large for the backup service |
| `POST` | `/api/backups/targets/{id}/run` | | `202` Backup target with `requested: true`. `409` while another "back up now" waits or a backup to this target runs. A request that waited more than 15 minutes while no backup ran (`request_stuck`) is replaced |
| `GET` | `/api/backups/targets/{id}/runs?limit=20` | `limit` 1 to 100 | `{"runs": [Backup run, …]}`, newest first |
| `GET` | `/api/backups/recovery-key` | | `{"recovery_key"}` while nobody confirmed it is kept safe; `404` before the first target and after it was confirmed (and for anyone but an admin). Only for a password sign-in: an access token gets `403`, like managing access tokens. Every time the key is handed out, the activity log gets an entry `backup.recovery_key_shown` (without the key) |
| `POST` | `/api/backups/recovery-key/confirm` | | `204`. An admin keeps the key safe: it is not handed out again. Confirming again changes nothing; `404` before there is a key. Only for a password sign-in (`403` for an access token), since only those can see the key |
| `GET` | `/api/backups/targets/{id}/snapshots` | | `{"snapshots": [{"id", "time", "host", "parts", "files", "bytes", "error"}, …]}`, newest first; connects to the target. `409` while a clean-up holds it |

**Target settings:** `{"type": "s3" or "sftp", …}` with the fields of the settings file ([[Backup and Restore|Backup-and-Restore#settings]]), except that an SFTP key is given as `private_key` (its text) instead of `private_key_file`. `secret_access_key`, `password`, `private_key` and `private_key_passphrase` are only ever written, never returned.

**Schedule:** `{"times": ["03:00", "15:30"], "alert_after_days": 3}`: daily times in the server's time zone (empty: only when asked); mail the admins when no backup worked for that many days (0: never). Default for a new target: `03:00`, 3 days.

**Retention:** `{"last": 0, "daily": 7, "weekly": 4, "monthly": 6}` (the default): keep the newest `last`, and the newest of each of the last `daily` days, `weekly` weeks and `monthly` months. At least one must be above 0.

**Parts** of a backup: `panel` (the database and `secret.key`; always backed up), `sites`, `mail`, `certificates` (Caddy's storage and `mail-tls`). `panel` is added when it is missing; an unknown name is `400`.

**Backup target:** `{"id", "name", "type", "description", "settings", "credentials_set", "repository_id", "schedule", "retention", "parts", "next_run", "last_run", "last_success", "overdue", "running", "requested", "request_stuck", "checked_at", "check_error", "created_by", "created_at", "updated_at"}`. `settings` has no secrets; `credentials_set` names the stored ones (`["secret_access_key"]`). `parts` is what the target backs up, always with `panel`, in the order above. `running` is `{"trigger", "started_at", "progress", "expected_files"}` or `null`: `progress` is `{"part", "done": [..], "files", "bytes", "new_bytes", "uploaded", "updated_at"}` (the part being backed up, the parts done before it, the counts so far; updated at most every two seconds) or `null` right after the start, `expected_files` the files of the last backup that worked or `null`; `requested` means "back up now" waits for the worker; `request_stuck` means it waited more than 15 minutes while no backup ran (the server's backup service does not take it up), and asking again replaces it.

**Backup run:** `{"id", "trigger", "status", "started_at", "finished_at", "snapshot_id", "files", "bytes", "new_bytes", "uploaded", "pruned", "error", "skipped", "skipped_first": [{"path", "reason"}, …], "parts": [{"name", "files", "bytes", "new_bytes"}, …], "excluded_sites", "excluded_mailboxes"}`. `parts` are the sizes of the parts it backed up (empty for a failed run and runs from before this was recorded); `excluded_sites` and `excluded_mailboxes` how many sites and mailboxes it left out because they are set to be left out of backups (they are not in `skipped`). `trigger` is `schedule` or `manual`, `status` `succeeded` or `failed`; `error` on a run that succeeded says what went wrong after the backup (removing old ones). `error` describes the problem in plain words (the address cannot be reached, the sign-in was refused, the host key does not match, the bucket does not exist, …); the technical details are in the server log. `skipped` counts the files the backup left out because they could not be read (or are special files such as sockets), `skipped_first` names the first five; the rest of the backup is complete.

### GitHub

Connecting an account is a browser flow with a stop at GitHub ([[GitHub|GitHub]]). "Admin, signed in" means an administrator with a password sign-in; those steps are bound to that very sign-in. "Admin" also allows an unrestricted `write` token; "admin read" also a read-only token. Members get `403`.

| Method | Path | Who | Request | Response |
|---|---|---|---|---|
| `GET` | `/api/github` | admin read | | `{"ready", "problem", "apps": [GitHub connection, …], "sites_without_connection": [{"site", "repository", "repository_id", "branch"}, …]}`. `ready` is false (and `problem` says why) without a panel domain with HTTPS; `sites_without_connection` are sites linked to a repository whose connection or installation was removed |
| `POST` | `/api/github/apps` | admin, signed in | `{"organization": "my-org"}` (`""` for your own account) | `{"url"}`: the panel's page (`/api/github/manifest?state=…`) to open in the browser; it sends you on to GitHub. `409` without a panel domain with HTTPS or when the organisation is already connected |
| `GET` | `/api/github/manifest?state=…` | admin, signed in, same sign-in | | an HTML page with the form that creates the app on GitHub, with its own content security policy |
| `GET` | `/api/github/app-created?code=…&state=…` | open (GitHub sends the browser here) | | `303` to `/#/settings?github=created&code=…&state=…`, or `github=failed` for malformed values. Changes nothing |
| `POST` | `/api/github/apps/finish` | admin, signed in, same sign-in as the start | `{"code", "state"}` | `201` GitHub connection. `400` for a used, expired, foreign or malformed `state`, or a code GitHub does not accept |
| `POST` | `/api/github/apps/{id}/install` | admin, signed in | | `{"url"}`: GitHub's page where the app is installed and the repositories are chosen |
| `GET` | `/api/github/installed?installation_id=…&state=…` | open (GitHub sends the browser here) | | `303` to `/#/settings?github=installed&installation_id=…&state=…` (`github=requested` when an organisation owner must approve first). Changes nothing |
| `POST` | `/api/github/installations` | admin, signed in, same sign-in as the start | `{"installation_id", "state"}` | GitHub connection. `400` for a bad `state`; `404` if GitHub, asked as that app, does not know the installation |
| `GET` | `/api/github/installations/{id}/repositories` | admin read | | `{"repositories": [GitHub repository, …], "truncated"}` (at most 3000; kept for a minute) |
| `POST` | `/api/github/refresh` | admin | | the same as `GET /api/github`, after asking GitHub afresh where each app is installed; problems go into `last_error` |
| `DELETE` | `/api/github/apps/{id}` | admin | | `{"name", "settings_url"}`: the stored key and secrets are gone; `settings_url` is where the app is deleted on GitHub |
| `POST` | `/api/github/webhook` | GitHub (signed with the app's secret; no session or token) | a GitHub delivery, `application/json`, at most 5 MB | `{"result", "runs"}`: `result` is `handled`, `ignored` (nothing to do) or `duplicate` (this delivery id was seen before), `runs` how many runs it created (pushes and pull requests). Anything that is not a valid, signed delivery of a connected app gets the same `400` `{"error": "The delivery was not accepted"}`; `413` too large; `429` too many deliveries. See [[GitHub|GitHub#what-happens-on-a-push]] and [[Security|Security#github]] |
| `POST` | `/api/git/notify/{id}` | a Git host (proven with the address' secret; no session or token) | a push notification of GitHub, GitLab, Gitea, Forgejo, Gogs or Bitbucket, `application/json`, at most 5 MB | `{"result", "runs"}`: `accepted` (the panel asks the repository where the branch points and records a run of that commit a moment later), `ignored` or `duplicate`. A delivery id is required. Anything that is not a valid, proven notification of a known address gets the same `400`; `413` too large; `429` too many. See [[Git repositories\|Git-Repositories#what-happens-on-a-push]] and [[Security\|Security#git-repositories]] |

### E-mail

"Mail read" is anyone except tokens limited to sites; "mail write" additionally needs write access and a person (a password sign-in or a `write` token not limited to sites). Members see and change the mail domains they own; admins all. See [[E-Mail architecture|E-Mail-Architecture]].

| Method | Path | Who | Request | Response |
|---|---|---|---|---|
| `GET` | `/api/mail/status` | mail read | | Mail status (includes the settings for mail programs) |
| `POST` | `/api/mail/checks/outbound` | admin (also read-only token) | | `{"ok", "target", "error"}`: whether the mail service can reach port 25 elsewhere |
| `GET` | `/api/mail/health` | admin (also read-only token) | | Mail health; checks run in parallel within 10 seconds |
| `GET` | `/api/mail/readiness?host=` | admin (also read-only token) | | Only the reverse-name (`ptr`) and outgoing-port (`outbound_port`) checks, for `host` (not saved; empty means the saved mail server name); same answer shape as `/api/mail/health`. The first-run setup uses it while the name is typed |
| `POST` | `/api/mail/host-spf` | admin, and the zone of the mail host in one of your own DNS connections | | Mail record changes for the `mail-host-spf` record (written at once). `409` if the mail host is not set or no own connection holds its zone |
| `POST` | `/api/mail/host-address` | admin, and the zone of the mail host in one of your own DNS connections | | `{"changed": [record sets]}`: points the mail host at this server like `POST /api/dns/point` (A and AAAA with the server's addresses, an address record of a kind the server has no address for removed); empty when it already pointed here. `409` if the mail host or the server's addresses are not set, no own connection holds its zone, or the name has a CNAME |
| `GET` | `/api/mail/domains` | mail read | | list of Mail domain you may see, sorted by name |
| `POST` | `/api/mail/domains` | mail write; members only for a domain of their site or domain redirect, or in a zone of their own DNS connection; admins any domain | `{"domain": "example.com"}` | `201` Mail domain. `400` if another person's site or redirect uses the domain (not naming it), if another user's sign-in address is in it or below it, or for the mail host itself, `403` for a domain you do not control, `409` if e-mail is already enabled for it or you have 20 mail domains |
| `GET` | `/api/mail/domains/{domain}` | mail read, own | | Mail domain |
| `POST` | `/api/mail/domains/{domain}/check` | mail read, own | | Mail domain, after looking at the MX record again (at most every 5 seconds) |
| `POST` | `/api/mail/domains/{domain}/activate` | admin (signed in or unrestricted write token) | | Mail domain, receiving mail at once without waiting for its MX record (for a gateway in front of the server, split DNS or tests) |
| `GET` | `/api/mail/domains/{domain}/records` | mail read, own | | Mail records; `409` until the mail host is set |
| `POST` | `/api/mail/domains/{domain}/records` | mail write, own, and the domain's zone in exactly one of your own DNS connections | `{"confirm": false}` (empty body is the same) | Mail record changes. Without `confirm`, nothing is written if a change needs confirmation; otherwise every `create`, `replace` and `add` is written through the DNS provider and the domain is checked for activation. `409` if no (or more than one) own connection holds the zone or the mail host is not set |
| `DELETE` | `/api/mail/domains/{domain}` | mail write, own | `{"confirm": "<domain>"}` | `204`; deletes all mailboxes, aliases and stored mail of the domain |
| `GET` | `/api/mail/domains/{domain}/mailboxes` | mail read, own | | list of Mailbox, in the order they were created |
| `POST` | `/api/mail/domains/{domain}/mailboxes` | mail write, own | `{"local_part", "kind", "keep_sent_copy", "password", "display_name", "quota_bytes", "send_per_hour", "send_per_day"}` (kind, display name and limits optional; `"kind": "shared"` takes no password) | `201` Mailbox. Defaults: personal, 5 GiB, 100 per hour, 500 per day; members can only choose lower values. `409` if the address is taken (also by an alias) or you have 200 mailboxes |
| `GET` | `/api/mail/mailboxes` | mail read | | list of every Mailbox you may see |
| `GET` | `/api/mail/mailboxes/{id}` | mail read, own | | Mailbox |
| `PATCH` | `/api/mail/mailboxes/{id}` | mail write, own; only admins raise limits | `{"quota_bytes", "send_per_hour", "send_per_day", "display_name", "app_passwords_only"}`, missing fields stay. Display name: at most 64 characters, no line breaks, none of `<>"`; `""` removes it | Mailbox |
| `POST` | `/api/mail/mailboxes/{id}/password` | mail write, own | `{"password"}` (10 to 200 characters; one that looks like an app password is refused) | `204`. `400` for a shared mailbox (as are app passwords and `app_passwords_only`) |
| `PUT` | `/api/mail/mailboxes/{id}/kind` | mail write, own | `{"kind": "shared"}` or `{"kind": "personal", "password"}` | Mailbox. Shared: password, app passwords and `app_passwords_only` are dropped, every session ends and the mailbox's access to other mailboxes is removed. Personal: needs a new password, turns `keep_sent_copy` off; access others have stays |
| `PUT` | `/api/mail/mailboxes/{id}/keep-sent-copy` | mail write, own | `{"keep_sent_copy": bool}` | Mailbox. `400` for a personal mailbox |
| `PUT` | `/api/mail/mailboxes/{id}/backup` | mail write, own | `{"excluded": bool}` | Mailbox. Leaves the mailbox's mail, calendars and contacts out of every backup, or takes them in again; activity entry `mailbox.backup_excluded`. `409` when 10,000 mailboxes are left out already (counted apart from sites), or when the backup settings would grow too large for the backup service |
| `PUT` | `/api/mail/mailboxes/{id}/grants` | mail write, own; shared mailboxes only | `{"address", "rights": ["read", …]}` | Mailbox; gives the personal mailbox `address` access or changes its rights. `400` for a personal mailbox `{id}`, an address that is no personal mailbox of the domain's organisation, the mailbox itself, a shared mailbox, or no or unknown rights; `409` at 100 mailboxes with access |
| `DELETE` | `/api/mail/mailboxes/{id}/grants/{grantee_mailbox_id}` | mail write, own | | Mailbox; removes access to a shared mailbox, or a share the person made of their personal mailbox (those are added only by the person). Mail programs with one of its folders open are disconnected |
| `GET` | `/api/mail/mailboxes/{id}/app-passwords` | mail read, own | | list of App password, oldest first |
| `POST` | `/api/mail/mailboxes/{id}/app-passwords` | mail write, own | `{"name": "Phone"}` (the device or program, at most 64 characters) | `201` App password with `"password"`, shown this once. `409` at 50 app passwords. Also `201` when the mail server could not be updated yet (it is retried) |
| `DELETE` | `/api/mail/mailboxes/{id}/app-passwords/{app_id}` | mail write, own | | `204`; mail programs using it are signed out at once |
| `POST` | `/api/mail/mailboxes/{id}/unblock` | admin | | `204`; lifts a sending block of the mail service |
| `GET` | `/api/mail/mailboxes/{id}/rules` | mail read, own | | `{"out_of_office": {"enabled", "on", "start", "end", "set_by", "set_at", "subject", "text", "days"}, "forwarding": {"enabled", "to", "keep_copy", "set_by", "set_at"}, "hand_written", "may_forward"}`. Subject, text and the forwarding address only when they were set from the panel (`set_by` not empty); what the person set themselves shows only as on or off |
| `PUT` | `/api/mail/mailboxes/{id}/out-of-office` | mail write, own | `{"enabled", "subject", "text", "start", "end", "zone", "days", "replace"}`: dates `YYYY-MM-DD` (optional), zone `+hhmm`, days 1 to 90 (default 7); `enabled: false` clears it | the same object. `409` when the person's filters were written in a mail program and `replace` is not set. Recorded in the activity log (without the text); the person sees who set it |
| `PUT` | `/api/mail/mailboxes/{id}/forwarding` | mail write, own | `{"enabled", "to", "keep_copy", "replace"}` | the same object; `409` as above, or when the mailbox may not forward |
| `PUT` | `/api/mail/mailboxes/{id}/may-forward` | mail write, own | `{"allowed"}` (allowed by default) | `204`; whether the mailbox's filters may forward mail |
| `PUT` | `/api/mail/mailboxes/{id}/may-use-ai` | mail write, own | `{"allowed": bool}` (allowed by default; required) | Mailbox. Whether the mailbox may be used from AI programs; activity entry `mail.mailbox.may-use-ai` (`allowed` / `turned off`) |
| `PUT` | `/api/mail/domains/{domain}/may-use-ai` | mail write, own | `{"allowed": bool}` (allowed by default; required) | Mail domain. With `false` no mailbox of the domain may be used from AI programs, whatever its own switch; activity entry `mail.domain.may-use-ai` |
| `GET` | `/api/mail/mailboxes/{id}/apple-profile` | mail read, own | | An unsigned configuration profile (`application/x-apple-aspen-config`, attachment `<address>.mobileconfig`) with one IMAP/SMTP account (`com.apple.mail.managed`) for the mailbox; no password inside. Its identifiers are stable, so installing it again replaces it |
| `DELETE` | `/api/mail/mailboxes/{id}` | mail write, own | | `204`; the mail service deletes the stored mail (retried later if it cannot be reached) |
| `PUT` | `/api/mail/domains/{domain}/organisation` | mail write, own; the organisation must be yours (admins: any) | `{"organisation": "<id>"}`, `""` lets the domain stand alone | Mail domain. `403` for members when the organisation or its domains belong to someone else: only admins group domains of different owners (recorded as such) |
| `GET` | `/api/mail/organisations` | mail read | | list of Organisation you manage (admins: all), by name |
| `POST` | `/api/mail/organisations` | mail write | `{"name"}` | `201` Organisation, yours. `409` at 20 organisations (members) |
| `PATCH` | `/api/mail/organisations/{id}` | mail write, own | `{"name"}` | Organisation |
| `DELETE` | `/api/mail/organisations/{id}` | mail write, own | | `204`; its domains stand alone again |
| `GET` | `/api/mail/domains/{domain}/aliases` | mail read, own | | list of Alias |
| `POST` | `/api/mail/domains/{domain}/aliases` | mail write, own | `{"local_part", "targets": ["a@example.com", …], "sender_policy", "hide_from_directory"}` (the last two optional, default `anyone` and `false`; not for the catch-all) | `201` Alias. 1 to 50 targets; `409` if the address is a mailbox or an alias already |
| `GET` | `/api/mail/aliases` | mail read | | list of every Alias you may see |
| `GET` | `/api/mail/aliases/{id}` | mail read, own | | Alias |
| `PUT` | `/api/mail/aliases/{id}` | mail write, own | same as `POST`; missing `sender_policy` and `hide_from_directory` stay | Alias (stays in its domain) |
| `DELETE` | `/api/mail/aliases/{id}` | mail write, own | | `204` |

**Moving mail in and out** of a mailbox (see [[E-Mail|E-Mail]] and "Import and export" in [[E-Mail architecture|E-Mail-Architecture]]). The mailbox is addressed by its domain and local part. Importing and exporting need mail write (a password sign-in or an unrestricted `write` token) and owning the mail domain or being an admin; listing imports needs mail read (read tokens too). Another person's mailbox answers `404`. Passwords of other accounts are passed to the mail service only, never stored, logged, returned or written to the activity log. Each person and each mailbox may begin 10 checks, starts and uploads per hour.

**Import:** `{"id", "address", "kind", "state", "error", "host", "port", "username", "file_name", "file_size", "received", "check", "choices", "folders", "messages", "copied", "skipped", "failed", "bytes", "created", "started", "finished", "failures"}`. `kind` is `imap` or `file`; `state` is `uploading`, `checking`, `ready` (a file was read; start it), `waiting`, `running`, `paused` (the other server limits downloads), `interrupted` (the mail service restarted; IMAP imports need the password again), `done`, `failed` or `cancelled`. `folders` lists `{"remote", "local", "copied", "skipped", "failed", "done"}`; `failures` (only from `GET …/imports/{id}`, at most 1000) `{"folder", "date", "subject", "reason"}`. **Import check:** `{"folders": [{"remote", "local", "special_use", "messages", "bytes", "selected", "note"}], "messages", "bytes", "quota_bytes", "used_bytes", "quota_left", "skipped_entries", "own_export"}`; `note` is `junk`, `trash`, `starred`, `important`, `all-mail` or `too-many`; `quota_left` `-1` means no limit; `own_export` is true for a zip from "Download all mail" (the web interface then also selects Junk and Trash). **Choices:** `{"folders": ["INBOX", …], "include_junk", "include_trash"}`; with `folders`, exactly those are copied, otherwise the default ones plus junk and trash as the flags say.

| Method | Path below `/api/mail/domains/{domain}/mailboxes/{local_part}` | Who | Body | Answer |
|---|---|---|---|---|
| `POST` | `/imports/check` | mail write, own | `{"host", "port", "username", "password"}`; `port` 993 (default) or 143 | Import check, after signing in to the other account; nothing is copied. `502` with the other server's reason (sign-in refused, certificate, unreachable) |
| `POST` | `/imports` | mail write, own | the same plus `"choices"` | `201` Import (`waiting`) |
| `POST` | `/uploads` | mail write, own | `{"name", "size"}`, at most 20 GiB | `201` Import (`uploading`) |
| `PUT` | `/uploads/{id}?offset=N` | mail write, own | the bytes from `N` on, at most 256 MiB, `Content-Length` required | `{"received"}`. `N` must be what the server has (`received` of the import); otherwise `409`, then read the import and go on from there. After the last part the file is read (`checking`, then `ready` with `check`) |
| `POST` | `/imports/{id}/start` | mail write, own | `{"choices"}` for a `ready` file; `{"password"}` to continue a `paused` or `interrupted` IMAP import (empty body: default choices) | Import |
| `GET` | `/imports` | mail read, own | | list of Import, newest first, without `failures` |
| `GET` | `/imports/{id}` | mail read, own | | Import with `failures` |
| `DELETE` | `/imports/{id}` | mail write, own | | `204`; cancels an unfinished import (copied mail stays) or removes a finished one from the list |
| `GET` | `/export` | mail write, own | | `application/zip`, attachment `mail-<address>-<date>.zip`, streamed: `manifest.json` and one mboxrd file per folder. One export per mailbox at a time (`409`), four in the service (`429`). A connection cut before the end means the zip is incomplete |

**Restoring a mailbox from a backup** (see [[Backup and Restore|Backup-and-Restore#restore-one-mailbox]]): mail write and owning the mail domain or being an admin, like importing; another person's mailbox answers `404`. **Mailbox backups:** `{"backups": [{"target", "target_name", "snapshot", "time"}], "unavailable": [{"target", "target_name", "error"}]}`, newest first. **Restore:** `{"id", "address", "state", "target", "target_name", "snapshot", "snapshot_time", "folder", "fetched", "fetched_bytes", "size", "sent", "import", "messages", "copied", "skipped", "failed", "left_out", "renamed", "no_index", "error", "started_by", "started_at", "finished_at"}`; `state` is `fetching` (from the backup), `handover` (to the mail server, `sent` of `size` bytes), `importing`, `done`, `failed` or `cancelled`; `import` is the mail server's Import once there is one.

| Method | Path below `/api/mail/domains/{domain}/mailboxes/{local_part}` | Who | Body | Answer |
|---|---|---|---|---|
| `GET` | `/backups` | mail write, own | | Mailbox backups: the backups with mail made after the mailbox was created. Reads every target |
| `POST` | `/restore` | mail write, own | `{"target", "snapshot", "folder"}`; `folder` (no `/`, not INBOX, at most 100 characters) defaults to `Restored <date>` | `202` Restore. `409` while one runs for the mailbox or when restoring is not available, `429` when two run on the server already |
| `GET` | `/restore` | mail read, own | | the Restore under way or the last one, `null` when there was none since the panel started |
| `DELETE` | `/restore` | mail write, own | | `204`; stops it (mail put back so far stays). `404` when none runs |

A change that is saved but could not be sent to the mail service answers `502` with "saved, but the mail server could not be updated yet" and `"code": "not_applied"`; the panel keeps retrying. Without a mail service (`-mail-admin` not set) everything is stored, and `GET /api/mail/status` says the service is not set up.

The panel settings (`GET`/`PUT /api/settings`, admin) carry `preview_domain` (empty: versions have no preview address; see [[Configuration|Configuration]]). `GET /api/settings/checks` includes `preview_dns`: `{"name": "*.<preview domain>", "state", "found", "expected", "zone": null or {"connection_id", "connection_name", "zone", "record_name"}}`; `zone` is set when the record can be written into a zone of your DNS connections with `POST /api/settings/preview-domain/point` (admin; answers `{"changed": [Record set, …]}`).

The panel settings also carry `mail_host`, `mail_host_locked` and `postmaster_address`; see [[Configuration|Configuration]]. The spam checks are `mail_blocklists` (list of DNS blocklist zones, at most 10; `[]` turns them off; zones with a Spamhaus key, `<key>.….dq.spamhaus.net`, are answered as `••••.….dq.spamhaus.net`, and sending the masked name back keeps the stored zone), `mail_blocklists_default` (`true` uses the default list and ignores `mail_blocklists`), `mail_junk_score` (1–50, default 5) and `mail_greylisting` (default `false`). Omitted fields stay unchanged.

**Settings for mail programs (public, outside `/api/`).** Mail programs ask before they have a password, so these need no sign-in. They answer only for active mail domains, the same for every address (never whether a mailbox exists), and `404` for everything else:

| Method | Path | Host | Answer |
|---|---|---|---|
| `GET` | `/mail/config-v1.1.xml` | `autoconfig.<domain>` | client configuration 1.1 (Thunderbird): IMAP 993 SSL, SMTP 465 SSL and 587 STARTTLS, user name `%EMAILADDRESS%` |
| `GET` | `/.well-known/autoconfig/mail/config-v1.1.xml` | `<domain>` (a site of this panel) or `autoconfig.<domain>` | the same |
| `POST` | `/autodiscover/autodiscover.xml` | `autodiscover.<domain>` | Outlook "plain old XML" answer with IMAP and SMTP for the request's `EMailAddress`, which must be an address of `<domain>`. Requests over 8 KiB answer `413`, malformed ones `400`, requests for the mobile (ActiveSync) schema `404` |

Paths match regardless of case. Caddy passes them to the panel only for `autoconfig.`/`autodiscover.` names the panel has seen point to this server, and the well-known path on site domains that are active mail domains.

**The mailbox's own API (mail server name, outside the panel's API).** On `https://<mail server name>/account/api/` the mail service answers the mailbox's own page ([[E-Mail|E-Mail]], "Your mailbox's own page"). It does not take panel sessions or access tokens: a mailbox signs in with its address and mailbox password (app passwords are refused) and gets the cookie `__Host-ownpanel_mailbox`. Changing requests need `X-Ownpanel-Request: 1`; bodies are JSON, at most 16 KiB (256 KiB for filters); errors are `{"error": "…"}` in plain words. `401` means the session ended (sign in again).

**Me:** `{"address", "display_name", "used_bytes", "messages", "quota_bytes", "app_passwords": [{"id", "name", "created_at", "last_used_at", "last_used_network"}], "app_passwords_only", "app_passwords_available", "uses_known_days", "client": {"server", "imap_port", "smtp_port", "smtp_starttls_port", "user_name_is_address", "dav_url"}, "shared_with": [{"address", "display_name", "rights"}], "access": [{"address", "display_name", "shared", "rights", "folder"}], "ai_programs": {"allowed", "url"}, "free_busy_shown", "notify_invitations"}`. `free_busy_shown`: others in the organisation can see when the person is busy (on by default; user data of the mail service, not reported to the panel). `notify_invitations`: the person gets a mail when an invitation, a change that reschedules or a cancellation from inside the organisation reaches their calendar (on by default; user data like `free_busy_shown`). `quota_bytes` `0` means no limit (`used_bytes` includes calendars and contacts); `last_used_at` is `null` when the app password was not used within `uses_known_days`; `dav_url` is where calendar and contacts programs connect (`https://<mail server name>/dav/`). `shared_with` are the mailboxes this one is shared with; `access` the mailboxes it may use (`shared`: a shared mailbox), with `folder` where their folders show up in mail programs (`Shared/<address>`). Shared mailboxes cannot sign in here. `ai_programs.url` is the mailbox's endpoint for AI programs (`https://<mail server name>/mcp`, see [[MCP|MCP]]); `allowed` is false when the people who manage the domain turned it off for the mailbox or its domain.

| Method | Path below `/account/api` | Body | Answer |
|---|---|---|---|
| `POST` | `/session` | `{"address", "password"}` | Me, sets the cookie. `401` wrong address or password, `429` too many failures |
| `DELETE` | `/session` | | `204`, signs out |
| `GET` | `/me` | | Me |
| `PUT` | `/password` | `{"current_password", "new_password", "revoke_app_passwords"}` | Me. Other sessions of the mailbox end; with `revoke_app_passwords` every app password is revoked. If the password was changed but some app passwords could not be revoked, the answer is still `200` with Me and a `warning` saying so (they are still listed) |
| `PUT` | `/display-name` | `{"display_name"}` (`""` removes it) | Me |
| `PUT` | `/app-passwords-only` | `{"app_passwords_only"}` | Me |
| `PUT` | `/free-busy` | `{"shown"}` | Me. Whether others in the organisation can see when the person is busy (calendar programs ask when they invite). `400` without `shown` |
| `PUT` | `/invitation-mail` | `{"on"}` | Me. Whether the person gets a mail about invitations, changes and cancellations from inside the organisation (the event reaches their calendar either way). `400` without `on` |
| `POST` | `/app-passwords` | `{"name"}` | `201` `{"app_password", "password"}`; the password is returned only here. `409` at 50 app passwords |
| `DELETE` | `/app-passwords/{id}` | | `204` |
| `GET` | `/apple-setup` | | the setup for Apple devices, as in the panel, with the mail account and calendars and contacts |
| `PUT` | `/delegations` | `{"grants": [{"address", "rights": ["read", …]}]}`, the full list (`[]`: nobody) | Me. `400` with a sentence for yourself, an address that is not a mailbox of your organisation, a shared mailbox, no rights, an address listed twice, or more than 100. The panel's activity log shows `mail.mailbox.grants-changed` by the mailbox |
| `GET` | `/collections` | | `{"collections": [{"kind", "name", "display_name", "color", "objects", "bytes", "shares"}], "max_file_bytes", "max_shares"}`: the mailbox's calendars (`kind` `calendar`) and address books (`addressbook`); the default ones are created on first use. `shares` as in `…/shares` below |
| `GET` | `/collections/{kind}/{name}/shares` | | `{"shares": [{"address", "display_name", "access", "active"}]}`: who the calendar or address book is shared with, `access` `read` or `read-write`; `active: false` for a share that is kept but not in effect (no longer the same organisation, a shared mailbox; `address` `""` for a deleted mailbox) |
| `PUT` | `/collections/{kind}/{name}/shares` | `{"shares": [{"address", "access"}]}`, the full list (`[]`: nobody) | the list as above. `400` with a sentence for yourself, an address that is not a personal mailbox of your organisation (a share made before may stay in the list while it is not in effect), an unknown `access`, an address listed twice, or more than 100; `409` when a person has 200 shared calendars and address books in effect already; `404` unknown collection. The receivers' own names and colours stay |
| `GET` | `/collections/received` | | `{"received": [{"id", "kind", "display_name", "name", "color", "owner_address", "owner_display_name", "access"}]}`: what others shared with the mailbox and is in effect; `display_name` is what programs show |
| `DELETE` | `/collections/received/{id}` | | `204`: removes the share from the mailbox's list; the owner's calendar or address book stays. `404` unknown |
| `GET` | `/collections/people` | | `{"people": [{"address", "display_name"}]}`: the personal mailboxes of the organisation a collection may be shared with (suggestions) |
| `GET` | `/collections/{kind}/{name}/export` | | the calendar as one `.ics` file or the address book as one `.vcf` file |
| `POST` | `/collections/{kind}/{name}/import` | the `.ics` or `.vcf` file itself (any `Content-Type`, at most 10 MB) | `{"added", "replaced", "skipped"}`: entries with a UID that is there already replace it. `400` the file can't be read, `413` too large, `507` the mailbox is full (with the counts so far and `error`) |
| `GET` | `/filters` | | `{"rules": {"managed", "out_of_office", "forwarding", "filters", "active_script", "script"}, "folders", "may_forward", "mailbox"}`. `managed` is false when filters written in a mail program are active: then `script` is their text and the settings are empty. With `?mailbox=<address>` (here and on the three `PUT` routes below) the settings are those of another mailbox the signed-in one has the Manage right on, for example a shared one; `mailbox` then names it, changes of the out-of-office reply and forwarding record the signed-in mailbox as `set_by`, and a mailbox without the right answers `404` |
| `PUT` | `/out-of-office` | `{"out_of_office": {"enabled", "subject", "text", "start", "end", "zone", "days"}, "replace"}` | as `GET /filters`. `409` when filters written in a mail program are active and `replace` is not set |
| `PUT` | `/forwarding` | `{"forwarding": {"enabled", "to", "keep_copy"}, "replace"}` | as `GET /filters`; `400` when the mailbox may not forward |
| `PUT` | `/filters` | `{"filters": [{"name", "match_any", "conditions": [{"field": "from"\|"to"\|"subject"\|"list", "op": "contains"\|"is", "value"}], "folder", "mark_read", "forward_to", "delete"}], "replace"}` (at most 50 rules of 10 conditions; body up to 256 KiB) | as `GET /filters` |
| `GET` | `/connect/{request}` | | No sign-in needed. `{"program": {"name", "self_reported", "host", "redirect_host"}, "expires_at"}`: the AI program asking to be connected (the request id comes from `/?connect=<request>`, where `/oauth/authorize` sends the browser). `self_reported`: the program gave this name itself. `404` when the request is unknown or older than 10 minutes |
| `POST` | `/connect/{request}` | `{"accept": true, "rights": ["read", "organise", "send-inside", "send-outside"]}` (`read` is always included, `send-outside` includes `send-inside`) | `{"redirect_to"}`: where to send the browser, back to the program with a code, or with `error=access_denied` for `"accept": false`. `403` when AI programs are turned off for the mailbox or its domain, `409` at 20 connected programs, `404` expired |
| `GET` | `/connected-programs` | | `{"programs": [{"id", "name", "self_reported", "host", "rights", "created_at", "last_used_at"}]}`; `last_used_at` is `null` until the program used it |
| `DELETE` | `/connected-programs/{id}` | | `204`: the program's tokens stop working at once. `404` unknown |
| `GET` | `/health` | | `{"status": "ok"}`, no sign-in |

For record routes, `{name}` is `@` for the zone itself, and `{type}` is for example `A` or `TXT`. See [[DNS|DNS]] for what is allowed.

Any other path under `/api/` answers `404` with `{"error": "No such API endpoint"}`.

## Example: publish from CI

```sh
curl --fail-with-body -X POST \
  -H "Authorization: Bearer $OWNPANEL_TOKEN" \
  --data-binary @site.tar.gz \
  https://panel.example.com/api/sites/demo/deployments
```

Use a `write` token limited to the one site, so a leaked token can publish to that site but cannot create or delete sites.

The request is synchronous: the `201` answer comes after the new version is live, and its `published_release` (and `current_release`) is the new version's id. With `?live=false` the live version stays, and `preview_url` is where the new one can be opened. On GitHub Actions, the [[GitHub Action|GitHub-Action]] does this for you.
