# Groupware architecture

Status: **G0–G5b and G7 built** (each phase below has a "Built" section on
how it turned out); **G6** (webmail, [#30](https://github.com/danielgtmn/ownpanel/issues/30)) is planned. Tracked in [#84](https://github.com/danielgtmn/ownpanel/issues/84). It builds on [[E-Mail architecture|E-Mail-Architecture]] and
follows the same rules: self-built in Go on top of libraries, inside the
mail service `ownpanel-mail`, no ready-made groupware product.

## Goal in one paragraph

Teams using ownpanel mail should get what they use Exchange for, as far as
open protocols carry it:
- **shared mailboxes** (info@, support@) that several people read with their own sign-in;
- **sending as**, or **on behalf of**, such an address;
- **distribution groups**;
- **filters and an out-of-office reply**;
- **calendars and address books** that sync to phones and desktop programs, can be shared, and come with a company directory;
- later, **invitations, free/busy and rooms**.

It all works with standard programs: Thunderbird, Apple Mail/Calendar/Contacts, iOS, Android with DAVx5, and Outlook with limits. Exchange's own protocols are **not** in scope, see [Not doing](#not-doing).

## Starting point (before G1)

What the plan started from; G1 and later changed it (see their sections):

- A **mailbox** is an address with a password, an argon2id hash that the
  panel keeps and pushes to the mail service. Mailbox users have no other
  identity: they sign in to IMAP/SMTP, nothing else.
- **Panel users** (admins and members) own mail domains and manage
  mailboxes. They are operators, not necessarily the people who read the
  mail; a member may host several customers.
- The mail service owns all mail data. The panel owns the desired state and
  pushes it as one configuration that carries no owner information.

## Decisions

1. **The mailbox is the person.** No new user directory. A personal mailbox
   (anna@example.com) is the identity for everything groupware: IMAP, DAV,
   sharing and the self-service area. Sign-in is always the full address. Mailboxes get a
   **display name** (G1), which invitations, out-of-office replies and the
   directory need.
2. **The sharing boundary is the organisation, not the panel user.** By
   default every **mail domain is its own organisation**. A domain owner can
   group several of their domains into one organisation, for example a company
   with `example.com` and `example.de`. Grants, self-delegation, calendar
   and address-book sharing, free/busy and the directory never cross an
   organisation. Admins cannot cross it either: they can only regroup
   domains, and that is logged. A member's customers are separate
   organisations, so they never see each other.
3. **The mail service enforces the boundary itself.** The configuration
   carries an opaque `Organisation` id per domain. The mail service checks
   it on every access, not only when a share is created. At config load it
   disables shares that no longer fit: a domain moved to another
   organisation, a mailbox deleted, a personal mailbox made shared.
4. **Two kinds of state, as today:**
   - **Administered** state lives in the panel database and is pushed in the configuration:
     organisations, mailbox kind (personal, shared, resource), display name,
     grants on shared mailboxes, distribution groups, app-password records.
   - **User data** lives in the mail service (`mail.db` and files): filter scripts,
     out-of-office, calendars, events, address books, contacts, sharing of
     calendars and address books, and per-user read state. The panel never stores it;
     backups include it with the mail data.
5. **Everything groupware runs in the mail service**, like mail. It has the
   data, the sign-in throttle and the backup path, and it runs without the
   panel: calendars keep syncing while the panel is stopped.
6. **Self-service data is served by the mail service** and authenticated by
   its own sign-in. The trust model: the panel serves only the self-service
   **web app** (static files) and keeps no mailbox sessions for data. The
   mail service's `/account/…` API authenticates the mailbox itself, so a
   scoping bug in the panel cannot reach another mailbox. Changes to
   administered state (password, app passwords, display name) are made
   there too: the mail service checks the request, applies the change at
   once and reports it as an **event** with the new hash, never the
   password. The panel already polls events; it records the change in its
   database and in the activity log, so the next configuration push keeps
   it. Until the panel has seen the event, a push still carries the old
   value, so the mail service keeps changes until the panel's
   configuration includes them, compared by a per-mailbox change counter.
   No socket is needed from the mail service to the panel.
7. **One web address for the people who read mail: the mail server name**
   (`https://mail.example.com`). It serves the self-service area, DAV and,
   later, webmail. **Groupware requires `mail_host` ≠ the panel domain**;
   the settings refuse to turn groupware on otherwise. See
   [G0](#g0--web-entry-point-on-the-mail-host).

## Phases

| Phase | Content | Size | Depends on | Issue |
|---|---|---|---|---|
| G0 | Web entry point on the mail host: Caddy site, certificate, routing, DAV socket (built) | S | — | [#85](https://github.com/danielgtmn/ownpanel/issues/85) |
| G1 | Mailbox accounts: display name, self-service area, app passwords, organisations (built) | M | G0 | [#86](https://github.com/danielgtmn/ownpanel/issues/86) |
| G2 | Filters and out-of-office (Sieve, ManageSieve) (built) | L | G1 | [#87](https://github.com/danielgtmn/ownpanel/issues/87) |
| G3 | Shared mailboxes, send as / on behalf, distribution groups (built) | XL | G1 | [#88](https://github.com/danielgtmn/ownpanel/issues/88) |
| G4a | Own calendars and contacts, discovery, sync, directory (built) | XL | G1 | [#89](https://github.com/danielgtmn/ownpanel/issues/89) |
| G4b | Sharing calendars and address books (built) | M | G4a | [#90](https://github.com/danielgtmn/ownpanel/issues/90) |
| G5a | Free/busy, sending invitations, accepting replies (built) | L | G4a | [#91](https://github.com/danielgtmn/ownpanel/issues/91) |
| G5b | Server-side scheduling between mailboxes, rooms (built) | XL | G5a | [#92](https://github.com/danielgtmn/ownpanel/issues/92) |
| G6 | Webmail, web calendar and contacts (planned) | XL | G1–G4, G7 | [#30](https://github.com/danielgtmn/ownpanel/issues/30) |
| G7a | MCP access per mailbox: endpoint, app passwords as tokens, read and organise tools (built) | L | G1, G3 | [#205](https://github.com/danielgtmn/ownpanel/issues/205) |
| G7b | MCP with OAuth and consent, sending (submission pipeline factored out) (built) | L | G7a | [#205](https://github.com/danielgtmn/ownpanel/issues/205) |

Each phase is its own PR or a few, and each ships alone. G2, G3 and G4a can
run in parallel after G1; G4b and G7a run in parallel. G5a and G7b both
need the submission pipeline as a function; the first of them factors it out. Before building G2, G4a and G5, a **library
spike** decides library vs. own code (see [Libraries](#libraries)).

## G0 — Web entry point on the mail host

- **Caddy gets a site for the mail host**:
  - `/dav/…`, `/.well-known/caldav`, `/.well-known/carddav` and `/account/api/…` go to the mail service's **web socket** (a Unix socket);
  - everything else goes to the panel, which serves only the self-service web app (and webmail later).

  The panel's own API and admin pages are not routed on this host. Routing is
  by host, so the panel domain never answers `/account/api` either.
- **The web socket is not the admin socket:** it lives in
  `/run/ownpanel-mail-web/web.sock`, in its own directory and group, which
  Caddy's user joins. Caddy can reach DAV and the account API but never
  `admin.sock` in `/run/ownpanel-mail` (0750, group `ownpanel-mail`). The
  mail service trusts `X-Forwarded-For` only on that socket, for its
  sign-in throttle.
- **Certificate:** the mail service keeps getting the mail host's
  certificate (autocert, as today), and Caddy **loads that same
  certificate** (`tls.certificates.load_pem`, automation off for the name)
  instead of requesting a second one. The panel pushes the PEM when it
  renews. This keeps the E-Mail plan's rule that only one ACME client owns
  the name; that page is updated to describe the new `:443` matcher.
- **Request limits:** request-size limits in Caddy. Rate limits live in the
  mail service, because standard Caddy has no rate-limit module.

**Built (G0)** — how it turned out:

- The mail service opens the web socket with `ownpaneld mail -web
  unix:///run/ownpanel-mail-web/web.sock` (package `internal/mail/web`):
  `GET /account/api/health` answers `{"status":"ok"}`; `/dav/…` answers
  501 and `/.well-known/caldav|carddav` 404 until G4. Limits: 10 s for
  headers, 2 min per request, 64 KB of headers, 16 MB of body.
- **Hooks for G1:** `server.Options.AccountHandler` (an `http.Handler`)
  serves everything below `/account/api/` except `health`, with the full
  path. `web.ClientIP(r)` returns the client's address: the right-most
  `X-Forwarded-For` entry, the hop Caddy appended (Caddy replaces what the
  client sent). It is set only on the web socket; `ok == false` means
  unknown, never trusted.
- `ownpanel-mail.service` lists both runtime directories
  (`RuntimeDirectory=ownpanel-mail ownpanel-mail-web`, 0750). systemd
  resets their owner and mode before every command it starts, so the
  service itself hands `/run/ownpanel-mail-web` and `web.sock` to the group
  `ownpanel-mail-web` (`-web-group`); it is a member through
  `SupplementaryGroups=`, and `caddy` is the only other member.
- If the web socket cannot be set up (the group is missing, handing it
  over fails, another file is in the way) or stops, the mail service logs
  it, records a `listener.failed` event and runs on without it: SMTP and
  IMAP never depend on it. `/status` reports it as `web` (`listening`,
  `error`), and the Mail health check `self_service` turns into an error.
- The panel learns the socket from `-mail-web` and adds the Caddy site only
  when `mail_host` differs from the panel domain and the certificate is
  there. Request limits in Caddy: 16 MB to the mail service, 64 KB to the
  web app.
- The panel answers requests for `mail_host` with the web app only (`/api`
  and `/mcp` are 404 there too). `index.html` then carries
  `<meta name="ownpanel-mail-host">`, which makes the app show the account
  area (`web/src/account/`) instead of the panel.
- The settings do not refuse `mail_host` = panel domain yet (there is no
  groupware switch to refuse); Mail health has the check `self_service`,
  a warning in that case.

## G1 — Mailbox accounts

**Display name** per mailbox: set by the domain owner and changeable by the
person.

**Organisations:** grouping domains (see Decisions). This lives in the panel
UI on the mail domains. The activity log records it.

**Self-service area** at `https://<mail host>/`: a mailbox signs in with its
address and password and can

- change its password (old password required; the panel's strength rules apply),
- see its storage use and limits,
- set out-of-office and filters (G2), delegations (G3), and sharing (G4b),
- create and revoke **app passwords**,
- download the setup for Apple devices and see the settings for mail programs.

There is **no password reset by e-mail**; the domain owner or an admin
resets it, as today.

**Sign-in and sessions** (in the mail service):
- A cookie `__Host-ownpanel_mailbox` on the mail host only, with its own sessions
  table in `mail.db`, CSRF protection like the panel, and a short idle timeout.
- The throttle is per address and per network: IPv4 per address, IPv6 per /48, as in
  `internal/mail/signin`. Self-service sign-ins have their own password-check
  slots, so a flood against mailboxes cannot slow IMAP or the panel's
  admin sign-in.
- **All sessions of a mailbox end** on a password change or reset, on conversion to shared,
  or when the mailbox is deleted. A password change offers "also revoke all app passwords".

**App passwords**:
- Generated, high-entropy tokens (`op_<id>_<secret>`), shown once,
  one per device.
- Stored as HMAC-SHA-256 with a server key, looked up by `<id>`: checking one costs a single fast hash, not N argon2id runs, and the
  timing reveals nothing about how many exist.
- Valid for IMAP, SMTP, DAV and ManageSieve, never for the self-service area.
- The sign-in cache key includes the credential id, and `signin.Valid` checks
  app passwords as well: a revoked app password stops working at once,
  including in open IMAP and DAV sessions.
- The last use (time and network) is shown per app password.
- Per mailbox option **"mail programs only with app passwords"**: the main
  password then works only in the self-service area. This is the prerequisite
  for a later two-factor sign-in there (TOTP), which the main password
  could otherwise bypass.
- The activity log records creation and revocation with the device name, never the token.
- No MCP tool ever creates or shows app passwords.

**Groundwork (built):** display names, organisations, app passwords and
"mail programs only with app passwords" exist in the panel and the mail
service. How it is built, where it is more precise than the plan above:

- **Configuration:** `Domain.Organisation` (an opaque id: `org-<random>`
  for a group, never the owner; empty for a domain that stands alone, which
  the mail service then treats as its own organisation `dom-<domain>`, so
  even a domain name of 253 characters fits), `Mailbox.DisplayName`, `Mailbox.AppPasswords []{ID, Name, MAC,
  Created}`, `Mailbox.AppPasswordsOnly`, `Mailbox.Revision` and
  `Config.AppPasswordKey`.
- **App password key:** one server key (32 random bytes), made by the panel
  once, kept sealed with `secret.key` and pushed in the configuration, which
  already carries secrets. The MAC is HMAC-SHA-256 under it of the secret
  together with the mailbox's storage id and the app password's id, so a MAC
  is worth nothing for another mailbox or id. The panel needs the key to
  create app passwords; the mail service will need it for the self-service
  area. Tokens are `op_` + 16 base32 characters of id + `_` + 32 of secret
  (160 bits); anything of that form is only ever checked as an app password,
  so the panel refuses main passwords of that form.
- **Revisions (Decision 6):** the counter belongs to the mail service. Each
  change a mailbox makes there gets `max(pushed revision, own revision) + 1`
  and is kept as an **overlay** per field (password, display name, the
  switch, app passwords added, app passwords revoked), each part with its own
  revision, in `mail.db`, written in the same transaction as the event. The
  panel applies an event only if its revision is higher than the mailbox's,
  stores that revision and pushes it; the mail service drops every part of
  the overlay the pushed revision reaches. Changes the panel makes itself do
  not touch the counter. If the panel changed the same field (password,
  display name or switch) itself at or after the moment of the mailbox's
  change, the panel's value wins (the activity log says so) and the overlay
  part is dropped by the next push; the panel keeps one such time per
  field, so an admin renaming a mailbox never undoes the mailbox's own
  password change. App passwords added or revoked always count.
- **Admin changes take effect at once:** before the panel saves a password
  reset, a display name or the switch, it records the mail service's
  pending events, so the push that follows carries a revision that
  includes the mailbox's own changes. The push also carries when the panel
  set each field (`Mailbox.PasswordSetAt`, `DisplayNameSetAt`,
  `AppPasswordsOnlySetAt`, Unix seconds); overlay parts keep the time of
  their event, and the mail service drops a part of the same field that is
  not newer, even before the panel saw the event. Both sides compare the
  same two times, so they agree on who won.
- **Events that cannot be recorded** (the panel's database failed) do not
  stop the others: such an event and every later account event of the same
  mailbox wait in the setting `mail_events_pending` and are tried again,
  in order, first on every round; events of other mailboxes and all other
  events go on. Until then the mail service keeps the mailbox's change.
- **Events:** `mailbox.password-changed`, `mailbox.display-name-changed`,
  `mailbox.app-passwords-only`, `mailbox.app-password-created`,
  `mailbox.app-password-revoked` (each with `Event.Account`: revision and the
  new hash, name, switch, app password with MAC, or revoked id) and
  `mailbox.app-password-used` (id and network, at most once an hour per app
  password, revision 0).
- **One mailbox never stops the push:** an app password the mail service
  reports for a mailbox that already has 50 (one was made in the panel at
  the same time) is not recorded, but its revision is, so the mail service
  drops it too; the activity log notes it. Before every push the panel
  leaves out, or cuts down, any domain, mailbox or alias the mail service
  would refuse (`config.DropInvalid`: app passwords beyond 50, invalid DKIM
  keys, invalid alias targets, a damaged password hash, …) and logs it, so
  the configuration of everyone else still loads.
- **Organisations** are owned by one panel user. An admin who groups
  domains of different owners does it with an organisation of their own or
  of one of the owners; the activity log notes "domains of different
  owners". A member sees an organisation an admin put their domain into only
  by name, and can take the domain out.

**Built (self-service area):** how it turned out, and where it differs
from the plan:

- **Package `internal/mail/account`** serves `/account/api/` on the web
  socket (wired in `cmd/ownpaneld/mail.go` through
  `server.Options.AccountHandler`): `POST`/`DELETE session`, `GET me`,
  `PUT password`, `PUT display-name`, `PUT app-passwords-only`,
  `POST app-passwords`, `DELETE app-passwords/{id}`, `GET apple-setup`
  (wiki/API.md). Changes go through `server.ApplyAccountChange`, so they
  are overlays with revisions and events as described above.
- **Sign-in:** `signin.Checker.CheckMain` on a Checker of its own (own
  tables, one hashing slot of its own, no cache): only the main password,
  `AppPasswordsOnly` ignored, anything of the form of an app password fails
  after the same work as a wrong password. Throttle as for mail programs:
  per (network, address) and per network, IPv4 per address, IPv6 per /48,
  fail closed when the tables are full. Clients whose address is unknown
  (no `X-Forwarded-For` from Caddy) share one bucket.
- **Sessions** in `mail.db` (migration 7, `account_sessions`): SHA-256 of a
  256-bit id, the storage id, the address and a fingerprint (SHA-256) of
  the password hash at sign-in; at most 20 per mailbox. Every request checks
  the session against the directory (storage id, address, password hash),
  so a reset by the panel, a password change on another device or a
  deleted mailbox end it at once, and so does a conversion to shared (G3:
  the check refuses shared mailboxes). The session that
  changes the password gets the new fingerprint and stays; the mailbox's
  other sessions are deleted. Idle 30 minutes, at most 12 hours; ended
  sessions are pruned every 10 minutes.
- **CSRF:** changing requests need `X-Ownpanel-Request: 1`; a
  `Sec-Fetch-Site` other than `same-origin`, or an `Origin` that is not
  `https://` + the request's host, is refused; requests for another host
  than the mail host answer 404. 30 changes per session in 15 minutes.
- **Last use of app passwords** comes from the mail service's own
  `mailbox.app-password-used` events (kept 30 days), so the page shows
  uses of the last 30 days; the panel keeps the full history.
- **Shared code:** the Apple profile and the client settings moved to
  `internal/mailsetup`, the password rules to `passwd.CheckNew` and
  `config.CheckNewPassword`; the panel and the mail service use the same.
- **Not built:** organisation name on the page (the mail service only has
  the opaque id), a second sign-in step (TOTP), and a list of the
  mailbox's sessions.

**Known limits:** the new Outlook syncs IMAP through Microsoft's cloud, so
many people share a few Microsoft addresses. The per-network throttle counts
those addresses higher, and the docs mention it.

## G2 — Filters and out-of-office

**Where Sieve runs:** at **every local delivery**, which happens in two places:
port 25 (`smtpd`) and submission (mail between colleagues, so out-of-office also answers internal mail).
It runs once per recipient mailbox, after spam checks.
- `envelope :to` is the original recipient (an alias, if mail came through
  one). The mailbox's own address is available as the `:addresses` set and
  through `variables`.
- **Junk:** the implicit keep goes to Junk; an explicit `fileinto` can move
  mail out of it. `redirect` and `vacation` never run for mail judged as
  Junk or failing DMARC.
- Delivery into a shared mailbox runs that mailbox's script (G3; managed by
  holders of the Manage right).

**Extensions:** `fileinto`, `mailbox`, `envelope`, `imap4flags`, `body`
(size-limited), `copy`, `variables`, `relational`, `date` and `currentdate`
(RFC 5260, needed for out-of-office date ranges), `vacation` (RFC 5230),
`vacation-seconds`, `include` (RFC 6609; personal scripts only, `:global`
refused), `duplicate` (RFC 7352), and `spamtest` (RFC 5235, mapped to our
score). `regex` (an expired draft) is offered with a capped pattern length;
Go's RE2 runs in linear time. `subaddress` comes only once plus-addressing
exists. **`reject`/`ereject` are not offered** in v1: one reply to DATA
covers every recipient and there is no LMTP, so a per-recipient reject
would become a bounce sent after the fact (backscatter).

**Out-of-office** follows RFC 5230 and RFC 3834. It replies only when:
- one of the mailbox's own addresses (including aliases that deliver to it) appears in To or Cc;
- there is no `Auto-Submitted` header other than `no`;
- there is no `Precedence: bulk/list/junk` and no `List-*` header;
- the sender is not empty, `MAILER-DAEMON`, `owner-*`, `*-request` or `LISTSERV`, and not our own address;
- the message is not Junk and has no failed SPF or DKIM.

The reply goes to each sender at most once per period. Replies are tracked per (sender, handle) in `mail.db`, the minimum period is 1 day and the default 7. It uses the null sender,
`Auto-Submitted: auto-replied`, In-Reply-To and References, and a DKIM signature. `:from` must
pass the send-as check, and replies count against the sending limit.

**Redirect** is forwarding, with SRS and the domain's sending limit, at most
5 targets per script run, and only for mailboxes allowed to forward (a
domain-owner setting, on by default). Loop protection (RFC 5228 §2.10.3):
- our own `X-Ownpanel-Loop` header,
- a hop limit,
- no redirect to the mailbox's own addresses,
- `Delivered-To` checked at delivery, so two mailboxes that redirect to each other stop.

**ManageSieve** (RFC 5804) on port 4190, STARTTLS only (there is no
implicit-TLS variant), with the same sign-in as IMAP. The installer opens it
in the firewall and Mail health checks that it listens. The self-service area
has a **simple filter editor** and the **out-of-office form**. Both write a
marked section of the active script that advanced users can see.

**For staff who left:** a domain owner can set or clear out-of-office and forwarding for a
mailbox of their domain. The activity log records it, and the person sees
"set by …".

**Limits:** at most 10 scripts per mailbox, 64 KiB each; step and time
limits at runtime; scripts are parsed and checked when saved.

**Library spike (G2):** `github.com/foxcpp/go-sieve` (fetched at
`v0.0.0-20260523221512-9ae51b269e52` and read) is a clean RFC 5228
interpreter with envelope, fileinto, imap4flags, variables, relational,
copy, body, subaddress, environment and reject/ereject. It has **no**
vacation, date/currentdate, include, duplicate, spamtest or mailbox
(`mailboxexists`, `:create`), and no step or time limits (a run is bounded
only by the script). Adding six extensions plus limits to a pre-1.0
library we would have to fork was more work than writing exactly the
subset: **own interpreter**, as expected.

**Built (G2)** — how it turned out, and where it differs from the plan:

- **`internal/mail/sieve`**: lexer, parser (nesting ≤ 32, lists ≤ 1024
  strings, valid UTF-8, ≤ 64 KiB), a checking compiler into typed commands
  and tests (`Compile`, errors with line numbers), and the runner
  (`Script.Run`). Extensions: `fileinto`, `mailbox` (`mailboxexists`,
  `:create`), `envelope`, `imap4flags`, `body` (`:raw`, `:text`,
  `:content`), `copy`, `variables` (all modifiers, `string`), `relational`,
  `date`/`currentdate` (every date part, `:zone`, `:originalzone`),
  `vacation`, `vacation-seconds`, `include` (`:personal`, `:once`,
  `:optional`, `return`, `global`; `:global` refused; depth ≤ 5, cycles
  are errors), `duplicate` (`:handle`, `:header`, `:uniqueid`, `:seconds`,
  `:last`; ≤ 30 days), `spamtest` and `spamtestplus` (`:percent`),
  `regex` (≤ 1 KiB, Go RE2, captures as `${0}`…`${9}`), comparators
  `i;octet`, `i;ascii-casemap`, `i;ascii-numeric`. `reject`/`ereject`
  answer that they are not offered. Limits per run: 50,000 steps (commands,
  tests, comparisons; long values cost more), 2 s, 100 actions, 512
  variables of ≤ 16 KiB, one vacation; `:matches` has a work budget. The
  parser and runner are fuzzed (`FuzzCompile`).
- **Deviation:** the mailbox's own address is **not** offered "through
  variables" (that needs the `environment` extension, which is not in the
  list); it is in vacation's `:addresses` set implicitly, with the aliases
  that deliver to the mailbox.
- **`internal/mail/deliver`** runs the active script once per recipient
  mailbox, after the spam checks, on port 25 (`smtpd`) and in submission
  (mail between mailboxes). `envelope :to` is the RCPT that reached the
  mailbox; spamtest maps the content score (1 clean … 10 junk; `:percent`
  is score/threshold). Junk: keep and the implicit keep go to Junk, an
  explicit `fileinto` moves it. A failed run, a missing folder (without
  `:create`) or a redirect that may not happen keeps the message: filters
  never lose mail. Compiled scripts are cached by content hash.
- **Redirect:** never for Junk or DMARC failures (any policy), only when
  the mailbox may forward (`config.Mailbox.NoForwarding`, set by the domain
  owner, default allowed), at most 5 addresses per message, never to the
  mailbox's own addresses. Loops: the copy gets `Delivered-To: <mailbox>`
  and `X-Ownpanel-Loop: <opaque mark>` (a hash of host and storage id, not
  the address); a message that already carries this mailbox's mark or
  Delivered-To, 5 loop marks, more than 30 `Received` or a nesting of 5
  is not redirected. Local targets are delivered directly (their filters
  run), outside targets through the queue with SRS (a verified sender of
  ours is kept) and the domain's hourly limit; refusals are
  `delivery.not-forwarded` events.
- **Two steps:** every recipient mailbox stores first (`Deliverer.Store`,
  local forward targets included); forwards outside, replies and the
  `duplicate` ids (RFC 7352: only for delivered mail) follow only once the
  message is accepted (`Pending.Finish`), else reservations are taken back
  (`Abort`). A local forward target that cannot store refuses the whole
  message temporarily. Filters and port 25 read the header with the same
  tolerant parser (`internal/mail/header`).
- **Deviation (stricter):** out-of-office replies go only to confirmed
  senders: SPF pass for the envelope sender's domain, or a passing DKIM
  signature of the same organisational domain (mail between mailboxes
  counts as confirmed). SPF none/neutral/softfail without such a signature
  gets no reply, so forged senders of domains without SPF or DMARC get no
  backscatter. Redirects and replies are refused while sending is blocked
  for the mailbox, and forwards count against the mailbox's hourly and
  daily limits as well as the domain's. `vacation :mime` keeps only the
  `Content-*` fields of the reason. Regular expressions: values are cut to
  64 KiB for `:regex`/`:matches`, programs over 2000 instructions and
  repetitions over 50 are refused, and a match costs value × program size
  steps. ManageSieve sign-ins count towards the sign-in network limit like
  submission's. The simple settings are written with a compare-and-set
  on the active script, and a generated script whose settings do not pass
  the checks is not editable.
- **Vacation** replies exactly under the rules listed above; once per
  (sender, handle) and period in `mail.db` (`sieve_replies`; 1 to 90 days,
  default 7; the record is taken back if the reply could not be queued).
  Replies come from the mailbox's address (or `:from` if the mailbox may
  send as it) with its display name, null sender, `Auto-Submitted:
  auto-replied`, `In-Reply-To`, `References`, DKIM-signed for the From
  domain, and are counted against the mailbox's and the domain's sending
  limits. **Deviation:** reaching a limit skips the reply silently and does
  not count as a limit hit, so outside mail cannot get a mailbox blocked.
  Replies to mailboxes here go straight to their INBOX.
- **Simple settings** (`internal/mail/rules`): out-of-office, forwarding
  and filter rules generate the script `ownpanel`, which carries its
  settings as JSON on one comment line; it can be edited as long as it is
  exactly what its settings generate. Any other active script (or an
  edited `ownpanel`) makes the page read-only and offers to replace it.
  **Deviation:** instead of marked sections inside the person's own
  script, there is one generated script; a hand-written script stays
  stored (inactive) when replaced. Order: out-of-office, forwarding (without
  a copy it stops the rest), then the rules (each ends with `stop`).
- **ManageSieve** (`internal/mail/managesieve`, `-managesieve :4190`, the
  listener `managesieve` in `/status` and Mail health): STARTTLS only;
  before it only CAPABILITY, STARTTLS, NOOP and LOGOUT (others get `NO
  (ENCRYPT-NEEDED)`), and data sent together with STARTTLS closes the
  connection. AUTHENTICATE PLAIN only, through the IMAP sign-in
  (`signin.Checker.Check`: app passwords, "only app passwords", throttle →
  `NO (TRYLATER)`), re-checked before every command (a revoked app password
  ends the session). All RFC 5804 commands listed above; PUTSCRIPT and
  CHECKSCRIPT compile and answer `NO "line N: …"`; PUTSCRIPT never
  activates. Limits: lines 8 KiB, scripts 64 KiB (larger literals up to
  1 MiB are drained, beyond that the connection ends), 10 scripts, 3 failed
  sign-ins, 20 commands before sign-in, 30 s / 5 min idle, connections per
  IP as for SMTP and 500 in total. Not built: UNAUTHENTICATE and a
  `_sieve._tcp` SRV record.
- **Mail service API:** self-service `GET /account/api/filters`, `PUT
  /account/api/out-of-office|forwarding|filters` (wiki/API.md); admin socket
  `GET /mailboxes/{sid}/rules`, `PUT …/out-of-office`, `PUT …/forwarding`
  (`config/rules.go`). `Status.Mailboxes[].OutOfOffice` tells whether a
  reply is on now (only for the generated script).
- **Panel:** `internal/panel/mailrules.go` (permission checks there:
  mail read to see, mail write to change, own domains), API routes
  `/api/mail/mailboxes/{id}/rules|out-of-office|forwarding|may-forward`,
  MCP tools `get_/set_/clear_mailbox_out_of_office`, table
  `mailbox_no_forwarding` (migration 0017, after G3's 0015/0016). The panel sees whether a reply
  is on and its dates; text and forwarding address only if a panel user set
  them. Activity: `mail.mailbox.out-of-office`, `mail.mailbox.forwarding`,
  `mail.mailbox.may-forward` (never the text).
- **mail.db:** G2's tables (`sieve_scripts`, `sieve_replies`,
  `sieve_duplicates`) are migration 10, after G3's 8 and G4a's 9.

**Built with G3 (the Manage right):**

- **Self-service:** the four filter routes take `?mailbox=<address>`
  (`account/filters.go`, `rulesTarget`): the signed-in mailbox, or one it
  has Manage on per `directory.Rights` (shared, or personal through
  self-delegation), checked on every request; grants across organisations
  never reach `Rights`. Anything else is `404`. The answer carries
  `mailbox`; out-of-office and forwarding record the managing mailbox as
  `set_by` with the time. The page shows a choice "Your mailbox / …" above
  the three sections (`AccountFilters`, `managedMailboxes` from `/me`'s
  `access`).
- **ManageSieve:** the PLAIN authorization identity may name a mailbox the
  user has Manage on; the session then works on that mailbox's scripts.
  Checked after the password (no hint whether the mailbox exists) and
  again before every command (losing the right ends the session with BYE).
- **Delivery:** a shared mailbox runs its own script like any mailbox.
  **Decision:** `\Seen` from a filter (`imap4flags`, `keep`/`fileinto
  :flags`) is dropped when storing into a shared mailbox (`deliver.store`),
  because the read state there is per reader (`shared_seen`) and a stored
  `\Seen` is nobody's; it would only reappear if the mailbox became
  personal. Other flags are kept.
- **Out-of-office from a shared mailbox:** `From` is the shared address;
  `:from` accepts only the shared mailbox's own address and aliases
  (`MaySendAs` of that mailbox), never the address of a holder.
- **Panel:** unchanged; the domain owner manages a shared mailbox's
  out-of-office and forwarding like any other.

## G3 — Shared mailboxes, delegation, distribution groups

**Shared mailbox:** a mailbox of kind `shared`. It has no password and
cannot sign in. It receives mail and has a quota, folders and its own Sieve
script. The domain owner grants access to **personal mailboxes of the same
organisation**:

| Right | Effect | RFC 4314 letters |
|---|---|---|
| Read | see folders and messages; own read state | `lrs` |
| Write | flags, move, delete, create folders | `lrswitekx` |
| Manage | filters and out-of-office of the shared mailbox | — |
| Send as | From = the shared address (and its aliases) | — |
| Send on behalf | From = shared address, Sender = own address | — |

A personal mailbox can also **delegate itself** (an assistant reads the
boss's mail) from the self-service area, with the same rights.

**IMAP (the largest change):**
- **Sessions become multi-mailbox.** A resolver maps a folder name to
  (storage id, folder), and a session holds a watch per granted mailbox.
  Grants are re-checked on every config change: a revoked grant loses its
  selected shared folder immediately (`BYE` for that selection, or
  `NO [NOPERM]`).
- **Folder listing:**
  - Shared folders appear as `Shared/info@example.com/…` in a plain
    `LIST "" "*"` and are subscribed automatically, because iOS and Outlook
    ignore `NAMESPACE`. `NAMESPACE` announces `Shared/` for the programs that use it.
  - The person's view of shared folders **never carries `\Sent`,
    `\Drafts`, `\Trash` or `\Junk`**, so no program adopts them as the person's own.
- **Rights without the ACL extension:** go-imap v2's server dispatches a fixed
  set of commands, so `GETACL`/`MYRIGHTS` cannot be added without forking it.
  v1 therefore **does not announce `ACL`**. Read-only grants select folders
  `READ-ONLY`, and forbidden actions answer `NO [NOPERM]`. The ACL commands
  come later with a vendored, extended server, if programs need them.
- **Per-user `\Seen`** in shared mailboxes means each reader has their own read state; other flags are shared.
  It touches unread counts in SQL, SEARCH SEEN/UNSEEN, FETCH FLAGS, the
  implicit `\Seen` when a body is fetched, STORE, IDLE updates (another
  reader's `\Seen` is not broadcast), and `imap4flags` at delivery.
- **COPY/MOVE across mailboxes** (today only within one): quota is charged to the destination,
  and the Write right is needed on both sides.

**Sending (submission):**
- **Send as:** the shared address and its aliases are allowed as From and as MAIL FROM.
- **On behalf** is a **separate rule**, not an extension of "may send as". From may be the
  shared address only if `Sender:` is present and is the signed-in mailbox's own address.
  MAIL FROM is the shared address, so bounces reach the team.
- DKIM signs with the From domain, so DMARC stays aligned.
- Optional per shared mailbox: **keep a copy of sent mail** in its Sent folder, de-duplicated by
  Message-ID against copies the program already saved there.
- Limits count for the shared mailbox and for the sender.

**Distribution groups:** aliases with members, plus a **sender restriction**:
anyone, the organisation only, or members only (checked at port 25 with an
aligned SPF/DKIM pass, at submission against the signed-in mailbox). An option
**hides a group from the directory**.

**Configuration:** `Domain.Organisation`, `Mailbox.Kind`, `Mailbox.DisplayName`,
`Mailbox.Grants []{StorageID, Rights}`, `Mailbox.KeepSentCopy`,
`Alias.SenderPolicy`, `Alias.HideFromDirectory`. Validated: the same
organisation only, no grant to itself, no grant held by a shared mailbox.
MCP tools for kinds, grants and groups follow AGENTS.md.

**Converting:** a personal mailbox can become shared (its password and app passwords are dropped,
and its sessions end) and back (a password is set). Import (exists) works for shared mailboxes too.

**Built (G3)** — how it turned out:

- **Configuration** (`internal/mail/config/sharing.go`): `Mailbox.Kind`
  (`""` = personal, `"shared"`), `Mailbox.Grants []{StorageID, Rights}`,
  `Mailbox.KeepSentCopy`, `Alias.SenderPolicy` (`""`, `anyone`,
  `organisation`, `members`) and `Alias.HideFromDirectory`, all
  `omitempty`, so configurations without them hash as before. `Validate`
  refuses a shared mailbox with a password or app passwords, keeping copies
  on a personal one, an unknown kind or right, grants to itself, twice,
  without rights, to a missing or shared mailbox or across organisations,
  more than 100 grants, and a policy on the catch-all or an unknown one.
  `DropInvalid` leaves out only the bad grants (the mailbox stays), turns
  keep-sent-copy off on personal mailboxes and makes an invalid sender
  policy `members` (the stricter choice).
- **Rights** are `read`, `write` (implies read), `manage`, `send-as` and
  `send-on-behalf`, on the grant's owner: a grant on a shared mailbox is
  set by the domain owner or an admin; a grant on a personal mailbox is the
  person's own sharing, set in the self-service area (`PUT
  /account/api/delegations`, event `mailbox.grants-changed` with a revision
  like the G1 account events). Domain owners and admins see those and may
  remove them, but not add them. At most 100 grants per mailbox.
- **Converting:** to shared drops the password, app passwords and
  "mail programs only with app passwords", ends IMAP, SMTP and
  self-service sessions (sign-in treats a shared mailbox like an unknown
  address) and removes the access it had to other mailboxes (only personal
  mailboxes hold grants). To personal
  needs a new password and turns keep-sent-copy off; the mailbox's grants
  stay and then count as the person's own sharing.
- **The mail service checks again** (Decision 3): `internal/mail/directory`
  re-applies the rules on every configuration load and ignores grants that
  no longer fit (domain moved to another organisation, mailbox deleted or
  made shared), logged as `mail: grant ignored`. The panel keeps them,
  shows them with `active: false` ("not in effect") and leaves them out of
  the push (logged as "left out of the push"); they work again once the
  domains are grouped again.
- **IMAP** (`internal/mail/imapd/shared.go`): folders under
  `Shared/<address>/…`, listed in a plain `LIST` and always subscribed;
  `UNSUBSCRIBE` is accepted and changes nothing. `Shared` and
  `Shared/<address>` are `\Noselect` parents; `NAMESPACE` announces
  `Shared/`. Own folder names `Shared/<something with @>/…` are reserved:
  CREATE and RENAME refuse them, also for folders below a renamed parent.
  Own folders of such names from before (an import, another server) are
  kept, listed and reachable as long as no mailbox of that address is
  shared with the person; then the shared mailbox's folder of the same name
  wins. COPY/MOVE across mailboxes work: copying out needs Read,
  copying or moving in needs Write on the destination, moving out needs
  Write; quota is charged to the destination. RENAME across mailboxes is
  refused. Removing a grant while one of its folders is selected, or
  changing that mailbox's kind, ends that connection (`BYE Access to this
  shared mailbox was removed or changed`); removing Write makes the
  selected folder read-only, and CLOSE then closes it without expunging.
  Each session applies configuration changes in order, always the latest.
  New mail in a shared folder reaches IDLE sessions.
- **Per-user `\Seen`** in `mail.db` migration 8, table `shared_seen`.
  Deviation: the plan keyed it by (storage id, folder, uid, reader); it is
  keyed by the message row and the reader instead, so the read state moves
  with a message and goes with it. Unread counts, SEARCH, FETCH FLAGS, the
  implicit `\Seen`, STORE and IDLE updates are per reader. Read-only
  readers may still set and clear their own `\Seen` (not after EXAMINE).
  Migration 8 also adds `messages.msgid` for de-duplicating sent copies.
- **Submission** (`internal/mail/submission/session.go`): send-as allows
  the shared address and its aliases as From and MAIL FROM; an alias
  counts only when it delivers to that mailbox alone (send-as on one member
  does not cover a group). On behalf
  allows From = exactly the shared address only with a `Sender` holding
  the signed-in mailbox's own address or one of its aliases; MAIL FROM may
  be the shared address or stay the person's own. Both sending limits
  count (one message once for each; the domain once), and so do those of
  every other mailbox named in From or held as Sender through send-as; a
  blocked mailbox among them cannot be sent for. **Keep a copy** stores the message in the
  shared mailbox's `\Sent` folder, marked read for the sender, and skips a
  later APPEND (or a repeated send) with the same Message-ID there.
- **Distribution groups:** the policy of the addressed alias is checked at
  submission against the signed-in mailbox and the mailbox it sends for,
  and on port 25 against the envelope sender, which then needs SPF or DKIM
  to pass for exactly its domain (stricter than the relaxed alignment for
  other mail of our domains, so a sibling domain cannot speak for it;
  loopback exempt). `members` counts the alias's targets, aliases of
  member mailboxes and a member sending as a shared mailbox. Refusal:
  `550 5.7.1 This address accepts mail only from certain senders`; the null
  sender is refused for restricted groups.
- **Panel:** migrations `0015_shared_mailboxes.sql` and
  `0016_mailbox_grants_at.sql` (when the panel last changed a mailbox's
  grants: pushed as `Mailbox.GrantsSetAt`, so an older self-delegation
  reported late neither comes back in the panel nor stays in the mail
  service's overlay, like a password reset). Late password or app password
  changes of a mailbox that became shared are ignored, and `DropInvalid`
  strips sign-in data from a shared mailbox instead of leaving it out; API and MCP tools as in
  [[API|API]] and [[MCP|MCP]] (`set_mailbox_kind` only makes mailboxes
  shared: making one personal needs a password). Activity actions
  `mail.mailbox.kind`, `mail.mailbox.keep-sent-copy`, `mail.mailbox.grant`,
  `mail.mailbox.grant-change`, `mail.mailbox.grant-remove` and
  `mail.mailbox.grants-changed` (by the mailbox).
- **Limits and deviations:**
  - No ACL extension, as planned.
  - Per-user `\Seen` only in shared mailboxes. In a delegated personal
    mailbox everyone shares the owner's read state (like Exchange
    delegates), so Read alone there is really read-only.
  - Messages already read before a mailbox became shared, and imported
    messages, are unread for each reader: the stored flag is nobody's read
    state there.
  - `manage` opens the mailbox's filters and out-of-office on the holder's
    own page and through ManageSieve (see G2, "Built with G3"); a `\Seen`
    set by a filter at delivery into a shared mailbox is dropped.
  - Subscriptions of shared folders are fixed.
  - `HideFromDirectory` is stored and pushed; it takes effect with the
    address book (G4a).
  - Only the addressed alias's policy is checked, not that of aliases it
    expands to.
  - "Own address" in `Sender` for on behalf accepts the person's aliases
    too.

## G4a — Calendars, contacts, directory

**Protocols:** CalDAV (RFC 4791) and CardDAV (RFC 6352) over WebDAV, plus sync
(RFC 6578) at `https://<mail host>/dav/`.

**Discovery** is mandatory, because Apple and DAVx5 look at the **address's**
domain, whose website is often hosted elsewhere:
- default records per mail domain: SRV `_caldavs._tcp` and `_carddavs._tcp` plus TXT `path=/dav/`;
- `/.well-known/caldav` and `/.well-known/carddav` answer PROPFIND with a 301;
- the principal exposes `current-user-principal`, `calendar-home-set`,
  `addressbook-home-set` and `calendar-user-address-set` (mailto: its own address and aliases);
- the Apple setup profile gains CalDAV and CardDAV payloads; it is the reliable route on Apple devices.

**Protocol surface we build ourselves**, whatever library is used for the XML:
- `sync-collection` with tokens;
- `getctag`;
- `current-user-privilege-set`, without which read-only shares look editable in Apple and then fail with 403;
- quota properties (RFC 4331);
- `calendar-query` with time ranges;
- VTIMEZONE and floating times.

**Storage:**
- Objects are files under the mailbox's data, like messages: written, fsynced, then indexed.
- `mail.db` holds the index: collection, UID, ETag, time range, recurrence end.
- Recurrence expansion is bounded by a horizon.
- Deletion records are kept 90 days for sync; an older token gets 403 `valid-sync-token`, which forces a full resync.
- **A restore starts a new sync epoch:** all tokens become invalid and ETags and ctags change, like UIDVALIDITY for mail.
- Default collections ("Calendar", "Contacts") are created **on first use**.
- The data counts towards the mailbox quota.

**Directory (global address list):** a read-only address book per
organisation in every mailbox's home. It lists the display names and
addresses of mailboxes, shared mailboxes and groups, except those hidden.
Programs use it for autocomplete.

**Limits:** object size (1 MiB per event, 1 MiB per vCard including photo),
100 collections per mailbox, 100 000 objects per collection, request size,
request rate per sign-in, and XML depth and size limits (untrusted input).

**Outlook:** no native CalDAV; the documented route is the free CalDav
Synchronizer add-on.

**Import/export:**
- `.ics` and `.vcf` upload and download per collection in the self-service area,
  with their own size limits.
- The whole-mailbox export gains `calendars/` and `contacts/`.
- Migration guides: Google via `.ics`/`.vcf` export or a CalDAV pull with an app password;
  Microsoft 365 via `.ics` and CSV export.

**Built (G4a):** how it turned out, and where it differs from the plan:

- **Packages:** `internal/mail/dav` (the HTTP handler: tree, sign-in,
  PROPFIND/PROPPATCH/REPORT/MKCALENDAR/MKCOL/GET/PUT/DELETE, the
  directory, import/export helpers), `internal/mail/davobj` (iCalendar and
  vCard: checks, index spans, filters, time zones, splitting and joining
  files) and `internal/mail/storage/dav.go` (collections, objects,
  deletions; migration 8). Hooks: `web.Options.DAV` and
  `server.Options.DAVHandler` (wired in `cmd/ownpaneld/mail.go`),
  `server.SignIn()`, `mailsetup.ClientSettings.DAVURL`/`WithDAV`, the panel's
  record list and three account API routes.
- **Tree:** `/dav/principals/<address>/`, `/dav/calendars/<address>/<calendar>/<object>`,
  `/dav/addressbooks/<address>/<book>/<object>`, the directory at
  `/dav/addressbooks/<address>/directory/` (a reserved name).
  `/.well-known/caldav|carddav` answer `GET`, `HEAD`, `PROPFIND` and
  `OPTIONS` with `301` to `/dav/`. `OPTIONS` needs no sign-in; the `DAV`
  header is `1, 3, access-control, calendar-access, addressbook,
  extended-mkcol` (no locking).
- **Sign-in:** HTTP Basic on every request through the mail programs'
  `signin.Checker` (`Check`: main password unless AppPasswordsOnly, or an
  app password; its cache makes repeated requests one HMAC). Requests for
  another host than the mail host answer 404. 3000 requests per mailbox in
  5 minutes, then `429` with `Retry-After`.
- **Authorisation:** `dav.Authorizer` (`Home`, `Collection` returning a
  privilege set) decides on every request; G4a's `OwnOnly` gives a mailbox
  all privileges on its own homes and nothing on others (404). G4b
  replaced the interface (see "Built (G4b)"). The directory is always
  read-only.
- **Storage:** files under `dav/<storage_id>/<collection id>/` in the mail
  data directory with the same durability as messages (temporary file,
  fsync, rename, fsync of the directory, then the index commit); replaced
  and deleted files go through `trash/` like messages. Tables
  `dav_collections` (seq, pruned_seq), `dav_objects` (UID, component,
  size, `start_at`/`end_at`, file, seq) and `dav_deletions`. Every change
  takes the collection's next sequence number. ETags, ctags and sync tokens
  are derived from the **DAV epoch** (`meta.dav_epoch`), the collection and
  that number, not stored: the start-up check sets a new epoch when it
  found rows without files or indexed stray files, or the `restored` marker
  exists, which changes all of them at once. Files without a row are
  removed (a write that crashed before its commit, never acknowledged, so
  the client's retry works); only after a restore are they indexed again,
  when they are a valid object of an existing collection whose UID is not
  taken, under the name the UID gives (`<uid>.ics` when simple).
  Deletions older than 90 days are pruned hourly (`dav.Handler.Run`); a
  token older than the kept deletions, of another collection or epoch, or
  not ours answers `403 valid-sync-token`.
- **Quota:** DAV bytes, plus 512 bytes per object and 128 per kept
  deletion record for their index rows, are added to
  `mailboxes.used_bytes` (not to the message count). At most 10 000
  deletion records are kept per collection; trimming the oldest raises
  `pruned_seq`, so older tokens get `403 valid-sync-token`. IMAP
  appends, delivery and the self-service page see the total; a PUT that would pass the quota answers `507` with
  `quota-not-exceeded`. `quota-used-bytes`/`quota-available-bytes` on homes
  and collections.
- **Default collections** ("Calendar" `calendar`, "Contacts" `contacts`)
  are created on the first DAV or self-service request when the mailbox has
  no collection of that kind; deleting the last calendar brings a new
  empty one back on the next request.
- **Objects:** one VEVENT or VTODO (with its overrides, same UID) per
  calendar resource, or one vCard with a UID; VJOURNAL and others are
  refused (`supported-calendar-component`). Data is stored byte for byte,
  so the ETag of a PUT is valid. Limits as planned: 1 MiB per object (413
  with `max-resource-size`), 100 collections per mailbox and 100 000
  objects per collection (`507`), XML bodies 1 MiB / depth 32 / 20 000
  elements, content lines with more than 8 KiB of parameters refused.
- **Time ranges:** the index keeps the span of all occurrences; queries
  pre-filter on it and then evaluate the full filter. Recurrence is
  expanded with rrule-go up to 20 000 occurrences and **20 years** after
  the start (a rule that may go on is open-ended in the index and matches
  ranges beyond the horizon). TZIDs resolve as an IANA name (also at the
  end of Mozilla/Citadel ids), the VTIMEZONE's X-LIC-LOCATION, a list of
  common Windows names, the VTIMEZONE's standard offset as a fixed zone
  (approximate), else UTC; floating times, dates and approximated zones
  are widened by 14 hours in both directions, so no reader's zone misses
  them (clients filter again). The Go time zone database is built in.
- **Reports:** calendar-query (comp/prop/param filters, text-match,
  time-range), calendar-multiget, addressbook-query (with `limit`),
  addressbook-multiget, sync-collection (level 1; `limit` ignored),
  expand-property (answered like PROPFIND of the named properties, not
  expanded), principal-property-search and principal-search-property-set
  (empty until G5). `calendar-data`/`address-data` are returned whole:
  `<expand>`, `<limit-recurrence-set>` and partial retrieval are ignored.
- **PROPPATCH:** displayname, description and Apple's calendar-color are
  kept; Apple's calendar-order, calendar-timezone and
  schedule-calendar-transp are accepted and not kept; anything else fails
  the request (403/424). MKCALENDAR takes displayname, description, colour
  and the component set (VEVENT, VTODO); address books come with extended
  MKCOL (RFC 5689). COPY, MOVE and LOCK are not offered.
- **Directory:** vCard 3.0 cards of the organisation's mailboxes (FN and N
  from the display name) and aliases (not the catch-all, not addresses
  that are mailboxes), generated per configuration and cached; a field
  `HideFromDirectory` on mailboxes or aliases (G3) is honoured when present
  (looked up by name). Its ETags are hashes of the cards; its sync token
  is a hash of all of them: the current token gives no changes, any other
  one `403 valid-sync-token` (a full sync, which is small).
- **Discovery records:** SRV `_caldavs._tcp`/`_carddavs._tcp` `0 1 443
  <mail host>.` and TXT `path=/dav/` per mail domain, optional
  (recommended), listed and written with the others only when the mail
  host serves the web socket (`selfServiceProblem() == ""`).
- **Apple profile:** `com.apple.caldav.account` and
  `com.apple.carddav.account` payloads (host, 443, SSL, user name, principal
  URL, no password) when `ClientSettings.DAVURL` is set: always on the
  self-service page, in the panel when the mail host serves the web socket.
- **Thunderbird:** autoconfig cannot carry calendars; Thunderbird 115+
  finds them from the address or the mail host through the SRV/TXT records
  and `/.well-known` (documented in [[E-Mail|E-Mail]]).
- **Self-service:** `GET /account/api/collections`, `GET
  …/collections/{kind}/{name}/export`, `POST …/import` (10 MB, UID-based
  replace); the page lists calendars and address books with import and
  download and shows the settings for programs.
- **Export and backup:** the mailbox export zip gains
  `calendars/<name>.ics` and `contacts/<name>.vcf`, listed under `dav` in `manifest.json` (the zip import skips exactly those entries; mail folders of any name come
  back); the backup copies `dav/` with the rest of the data directory;
  deleting a mailbox deletes its collections.
- **Libraries (spike):** `emersion/go-webdav` was read and **not used**:
  its CalDAV/CardDAV servers own the request handling (fixed `Backend`
  interfaces, no sync-collection in the server, no privilege sets, no
  quota, PROPPATCH unimplemented, path layout and well-known redirect
  fixed, XML types internal), so using it would have meant working around
  most of it. The handler and the XML (encoding/xml with our own limits)
  are ours. Used: `emersion/go-ical` (parsing iCalendar, which pulls in
  `teambition/rrule-go` for RRULE expansion) and `emersion/go-vcard`
  (parsing vCards). Time zones, recurrence sets, filters and writing
  files are ours; go-ical's own time zone lookup (`time.LoadLocation` of
  the TZID only) and its encoder (no line folding) are not used.
- **Not built:** sharing (G4b), scheduling and free/busy (G5), COPY/MOVE,
  partial retrieval and server-side expansion, sync `limit`, a web
  calendar (G6).

## G4b — Sharing calendars and address books

A person shares a collection with mailboxes of the same organisation, read
or read-write, from the self-service area. Shared collections appear
**inside the receiver's home**, so every program shows them without special
support.

- **Shares are user data** (Decision 4): a table `dav_shares` in `mail.db`
  (collection, owner storage id, receiver storage id, `read` or
  `read-write`, the receiver's own name and colour, created). At most 100
  shares per collection and 200 received per mailbox.
- **Who can receive:** personal mailboxes of the owner's organisation, never
  the owner, never a shared mailbox (it cannot sign in). Like grants
  (Decision 3), the mail service checks the organisation on **every
  request** through the directory; a share that no longer fits (domain
  moved, mailbox deleted or made shared) is ignored, kept and shown as "not
  in effect" to the owner.
- **Paths:** a received collection is
  `/dav/calendars/<receiver>/shared~<share id>/` (address books the same
  under `addressbooks`), a team collection of a shared mailbox
  `shared~<storage id>~<name>`; `~` cannot appear in names created today
  (G4a's name check), so no existing collection collides, and MKCALENDAR and
  MKCOL keep refusing it.
- **The authorisation interface is replaced:** G4a's `dav.Authorizer`
  resolves a URL to the owner and builds every href from the owner. G4b
  replaces it with `Collection(user, home, name) → (owner, collection,
  privileges, view path)` and `List(user, kind)` for the home listing;
  resources carry the **view path** (the receiver's URL) separately from the
  storage owner, so every href, multiget and sync-collection answer uses the
  receiver's URL, and every write goes to the owner's storage. Its `displayname` is the receiver's own name for it, by
  default "<collection name> (<owner display name>)". A PROPPATCH of
  displayname or colour by the receiver changes only the receiver's copy of
  these two; other properties are read-only for the receiver.
- **Privileges** (`current-user-privilege-set` tells the truth):
  - `read`: `read`, `read-current-user-privilege-set`, `read-free-busy`;
  - `read-write`: plus `write-content`, `bind`, `unbind` and
    `write-properties` (which changes only the receiver's name and colour),
    so `DAV:write` is reported and true;
  - never `write-acl`.
  The owner's principal is not visible to receivers (`owner` is left out),
  nor the owner's quota (`quota-available-bytes` is omitted on received
  collections; a full quota answers 507).
- **The receiver's DELETE** of the collection removes the share row on its
  own code path, never the owner's data. The owner sees the share
  disappear. Deleting a collection or a mailbox deletes its shares, sent and
  received.
- **Quota:** objects written by the receiver count against the **owner's**
  quota (507 when full); the owner's limits on objects per collection apply.
- **Sync:** tokens, ETags and ctags are the owner's collection's (the token
  carries the collection id), so they stay valid when the receiver's view
  changes; a share removed or made read-only takes effect on the next
  request (404, or 403 with `need-privileges`).
- **Shared mailboxes** get a calendar and an address book too (team
  calendar, team contacts), created on first use. They are not shared
  through `dav_shares` but through the mailbox's grants (G3): Read gives
  `read`, Write gives `read-write`. They appear in each holder's home as
  `shared-<storage id>-<name>`. Holders with Manage may create and delete
  further collections of the shared mailbox (self-service only).
- **Self-service:** a "Share" dialog per collection on the account page
  (list, add by address with autocomplete from the directory, change, remove)
  and a list "shared with me" with "remove from my list". API:
  `GET/PUT /account/api/collections/{kind}/{name}/shares`,
  `GET /account/api/collections/received`,
  `DELETE /account/api/collections/received/{share id}`. Sharing is not an
  administered state: the panel neither stores nor changes it, and nothing
  is pushed.
- **Not doing:** Apple's and CalendarServer's sharing invitations
  (`CS:invite`, `share-resource`), calendar-proxy delegation, sharing with
  addresses outside the organisation, public read-only links. Programs see
  shares only as collections in their home.

**Built (G4b)** — how it turned out, and where it differs from the plan:

- **Storage** (`internal/mail/storage/dav_shares.go`): an ablage repository
  `dav_shares` (collection id with cascade, owner, receiver, access `read`
  or `read-write`, the receiver's display name and colour, created; unique
  per collection and receiver). `SetDAVShares` replaces a collection's list
  and keeps the receivers' names and colours; at most 100 per collection
  and 200 received per mailbox, counting only the receiver's shares in
  effect (those it sees and can remove; the others are never shown to it,
  as that would show something of other organisations). Whether a new
  share may be made is decided inside the write transaction
  (`directory.MayShareCollection` passed in), so a share removed by a
  concurrent request is not made anew for a mailbox that may no longer
  receive; shares kept while not in effect stay. Deleting a collection deletes its shares
  (cascade); deleting a mailbox deletes the shares it made and received.
  No events, nothing pushed, no activity entries: shares are user data.
- **Who can receive** (`directory.MayShareCollection`): both mailboxes
  exist, are personal, differ and belong to one organisation, checked on
  every DAV and account request. Deviation: a share whose **owner** became
  a shared mailbox is not in effect either (its collections then reach
  people through grants as team collections).
- **Authorizer** (`internal/mail/dav/authz.go`): replaced by
  `Collection(ctx, store, dir, user, kind, name) → (View, ok, err)` and
  `List(ctx, store, dir, user, kind) → []View`; a `View` carries the view
  name (the URL segment in the receiver's home), the owner, the owner's
  collection, the privileges and the share or team flag. Homes are only
  ever one's own (G4a's `Home` and `OwnOnly` are gone; `Shares` is the
  only implementation). Every href (PROPFIND, multiget, queries,
  sync-collection, `no-uid-conflict`) is built from the receiver's
  collection URL; every write takes the owner's collection, so data,
  quota (507 when the owner's is full), object limits, ETags, ctags and
  sync tokens are the owner's and the same on both URLs.
- **Names:** `shared~<share id>` and `shared~<storage id>~<name>`.
  Deviations: the plan's G4b paragraph on shared mailboxes says
  `shared-…-…`; the `~` form is used for both. And `~` *is* allowed by
  G4a's name check: MKCALENDAR and MKCOL now refuse names starting with
  `shared~` (any case); an own collection of such a name made before stays
  reachable unless its name resolves to a share or team collection, which
  wins (ids are random, so this is theoretical).
- **Privileges:** read shares report `read`,
  `read-current-user-privilege-set`, `read-free-busy`; read-write adds
  `write`, `write-content`, `write-properties`, `bind`, `unbind`; `all` and
  `write-acl` never (a new internal `PrivOwner` bit keeps `all` to the
  owner). `owner`, `quota-used-bytes` and `quota-available-bytes` are left
  out on received and team collections (both quota properties, not only
  the available bytes), and `owner` on their objects.
- **PROPPATCH by a receiver** (read-write only): `displayname` and
  `calendar-color` change the share row; Apple's calendar-order and the
  other accepted-and-ignored properties stay accepted; anything else is
  403. Read-only receivers get 403 for every property. Address books have
  no colour property (as in G4a).
- **DELETE** of a received collection, read-only or not, removes only the
  share row (`DeleteReceivedDAVShare`); the owner's collection stays.
- **Team collections:** created on first use (default calendar and address
  book) for **shared mailboxes only**, listed for holders of Read (`read`)
  or Write (`read-write`) through `directory.Rights`; a delegated personal
  mailbox's calendars are not shown to its delegates. Their display name
  is "<name> (<team>)"; a Write holder's PROPPATCH changes the team
  collection itself (shared by all holders), and a name set back loses the
  " (<team>)" suffix. Holders cannot delete a team collection over DAV
  (403). **Not built:** creating and deleting further team collections by
  Manage holders in the self-service area.
- **Account API** (`internal/mail/account/shares.go`, session and CSRF
  rules as the other routes): `GET/PUT /account/api/collections/{kind}/{name}/shares`,
  `GET /account/api/collections/received`,
  `DELETE /account/api/collections/received/{id}`, plus
  `GET /account/api/collections/people` (the organisation's personal
  mailboxes) for the suggestions — the plan's "autocomplete from the
  directory" uses this list, not the directory address book. `GET
  /collections` lists each collection's shares with `active`. A share kept
  but not in effect may stay in a `PUT` list; new ones must fit. An
  address outside the organisation, unknown or a shared mailbox of another
  organisation, gets the same "There is no mailbox … in your
  organisation"; only a shared mailbox of the own organisation is named
  as such. The received list shows only shares in effect; team
  collections are not in it.
- **Web** (`web/src/account/CalendarsSection.tsx`,
  `CollectionShareDialog.tsx`): each calendar and address book shows who
  it is shared with ("Only you", "Shared with …", a badge when some
  sharing is not in effect) and a **Share** button; the dialog edits the
  whole list (add by address with suggestions, Enter adds, "Can view" /
  "Can view and change", remove, "Not in effect" with a hint) and saves
  it at once. **Shared with you** lists received collections with
  **Remove from my list** (confirmed).

## G5a — Free/busy and invitations to and from outside

- **Free/busy within the organisation:** every personal mailbox's busy times
  (never titles or details) can be read by mailboxes of the same
  organisation, unless the person turns that off in the self-service area
  ("Others in my organisation can see when I'm busy", on by default). Asked
  through the scheduling outbox (`POST` of a VFREEBUSY REQUEST, RFC 6638
  §5), which Apple and Thunderbird send when attendees are added, and
  through `free-busy-query` (RFC 4791 §7.10) on collections the asker may
  read. Busy time counts events that are not `TRANSP:TRANSPARENT` or
  `STATUS:CANCELLED`, expanded with the same bounds as the index, at most
  one year per request. Addresses outside the organisation answer
  `3.7;Invalid calendar user` per recipient.
- **Scheduling is announced:** the DAV header gains `calendar-auto-schedule`,
  principals get `schedule-inbox-URL` and `schedule-outbox-URL`, so
  programs leave sending invitations **and replies** to the server instead
  of sending their own mail (RFC 6638 §3.2). Programs that still want to send
  themselves set `SCHEDULE-AGENT=CLIENT`, which the server honours.
  Announcing it obliges the server to the whole of RFC 6638's implicit
  scheduling for both organiser and attendee, so G5a does both sides (by
  iMIP), and `schedule-tag` with `If-Schedule-Tag-Match` (RFC 6638 §3.2.10,
  §3.3) comes with it, not with G5b.
- **Stored data may differ from what was sent:** when scheduling changes an
  object (raised `SEQUENCE`, `SCHEDULE-STATUS` per attendee), the PUT answer
  carries **no ETag** (RFC 4791 §5.3.4), only the `Schedule-Tag`, and the
  program fetches the object again. Unchanged objects keep G4a's
  byte-for-byte rule. `SCHEDULE-AGENT`, `SCHEDULE-STATUS` and
  `SCHEDULE-FORCE-SEND` never leave in iMIP.
- **Outgoing invitations (iMIP, RFC 6047):** when a PUT or DELETE changes an
  event whose `ORGANIZER` is one of the mailbox's addresses
  (`calendar-user-address-set`), the server compares it with the stored
  version and sends:
  - `REQUEST` to new attendees, and to all when date, time, recurrence,
    location or summary changed (raising `SEQUENCE` if the program did not);
  - `CANCEL` to removed attendees, and to all when the event is deleted or
    cancelled.
  One message per change, to all affected attendees, from the organiser's
  address with display name, DKIM-signed, through the normal queue, counted
  against the mailbox's and the domain's sending limits. `text/calendar;
  method=…` with a short text part. Attendees inside the organisation get the
  same mail by local delivery until G5b replaces that.
  An event whose `ORGANIZER` is not the mailbox's own never sends anything
  as organiser. **Changes are compared by UID across all of the organiser's
  calendars**, so moving an event (PUT in the new calendar, DELETE in the
  old one; COPY/MOVE are not offered) sends nothing. Deleting a whole
  collection, importing, restoring and deleting a mailbox never send.
- **Writes by others:** a holder of a read-write share (G4b) who changes an
  event organised by the owner sends nothing; the attendees affected get
  `SCHEDULE-STATUS:5.3` (documented). In a team calendar of a shared
  mailbox, a holder with send as or send on behalf schedules as the shared
  mailbox (on behalf: `Sender` is the holder), counted against both limits.
- **Attendee side:** a PUT by an attendee (one of the mailbox's addresses
  among the `ATTENDEE`s) that changes their `PARTSTAT`, on an event
  organised outside, sends an iMIP `REPLY` to the organiser; a DELETE of such
  an event sends `REPLY` with `DECLINED` unless the event was already
  cancelled. Events organised inside the organisation are handled the same
  way by mail until G5b.
- **Incoming replies:** a message with `text/calendar; method=REPLY` updates
  the organiser's event only when all of these hold: the UID matches an event
  in one of the mailbox's calendars whose organiser is the mailbox; the
  replying `ATTENDEE` is listed in it; the `From` address equals that
  attendee; and the message is **From-aligned**: SPF or DKIM passed for
  exactly the From domain, as G3's group check does (a new delivery result
  `FromAligned` next to `DMARCFail`; a domain without a DMARC record is not
  enough), or it came from a mailbox here. A reply whose `SEQUENCE` or
  `DTSTAMP` is older than the stored one is ignored. Only `PARTSTAT` (and `SCHEDULE-STATUS`) of
  that attendee change, for the whole event or the replied occurrence; the
  mail is still delivered. A `REPLY` that does not fit changes nothing.
- **Events from outside are never added automatically.** Incoming
  invitations stay mails, which programs offer to accept; the program then
  sends the reply itself (by mail through submission).
- **Limits:** at most 100 attendees per event that the server writes to,
  5 changes per event per minute; a change that would pass the sending limit
  is stored and its invitations are skipped (the program gets the usual
  `201`/`204`, the event gets `SCHEDULE-STATUS:5.1` on those attendees).
  The outbox POST checks that the Originator is one of the mailbox's
  addresses (`originator-allowed`) and takes at most 100 recipients.
- **Finding attendees:** `principal-property-search` (empty since G4a) gets
  `displayname` and `calendar-user-address-set` within the organisation,
  which Apple's attendee lookup uses.
- **Sending** uses the submission pipeline factored out in G7b; whichever
  of G5a and G7b is built first does the factoring.

**Built (G5a):** how it turned out, and where it differs from the plan:

- **Packages:** `internal/mail/sched` (what a change sends: `PlanOrganizer`,
  `PlanAttendee`; the iMIP message, `Message`; replies, `ApplyReply`,
  `FindReply`, `HandleReply`; busy times, `Busy`, `BusyIn`,
  `FreeBusyCalendar`, `ResolveFreeBusy`), `internal/mail/dav/schedule.go`
  (PUT and DELETE), `outbox.go` (inbox, outbox, `POST`,
  `free-busy-query`), `principals.go` (search), `davobj/freebusy.go`
  (expansion of busy times, `EncodeCalendar`). `dav.Backend` gained
  `Sender() *submission.Pipeline` (`server.Server` has it since G7b).
- **Calendar user addresses** (`sched.Addresses`, also
  `calendar-user-address-set`): the mailbox's address and the aliases that
  lead to it alone, never a group such as `all@` that also reaches others
  (G4a listed every alias the mailbox may send as). They decide who
  organises, which attendee is the mailbox, who may be the originator of a
  free/busy question, and whose events a reply may change; an invitation
  to a group is not the member's own.
- **Announced:** the DAV header has `calendar-auto-schedule`; principals
  have `schedule-inbox-URL` and `schedule-outbox-URL`. **Deviation in
  naming:** the boxes are `/dav/calendars/<address>/~inbox/` and `~outbox/`
  (MKCALENDAR refuses a leading `~`, so no calendar can collide); they are
  listed in the calendar home. The inbox is empty (sync-collection answers
  a fixed token, `schedule-default-calendar-URL` names the default
  calendar); the outbox reports `schedule-send` and takes only free/busy
  questions (other iTIP bodies: `403 valid-scheduling-message`).
- **Schedule-Tag:** a column `dav_objects.sched_seq` (added by ablage) keeps
  the sequence number of the last change by a client of an object with an
  ORGANIZER; the tag is derived from it like the ETag. Changes the server
  makes on its own (a reply applied, a `5.1` written after a failed send)
  keep it. `Schedule-Tag` on GET and PUT, `schedule-tag` in PROPFIND;
  `If-Schedule-Tag-Match` on PUT and DELETE answers `412` when it does not
  match (also for objects without a tag), checked again in the write
  transaction. A PUT whose data the server changed answers without ETag.
- **Merging (RFC 6638 §3.2.10, `sched.Reconcile`):** every PUT of an event
  with an ORGANIZER takes the server's own attendee parameters
  (`X-OWNPANEL-…`) from the stored version only; ones a program sets are
  dropped. When an attendee's reply was applied after the program last
  read the event (the reply stamp it sends differs from the stored one),
  that attendee's PARTSTAT and SCHEDULE-STATUS stay the stored ones, so a
  program writing an older copy (its Schedule-Tag still matches) does not
  undo replies; a change that reschedules the event takes the program's
  values.
- **Organiser side:** compared with the object at the URL, else the
  owner's object of the same UID in another calendar (a move sends nothing:
  PUT in the new calendar, then DELETE in the old one; a program that
  deletes first and creates later sends a cancellation and a new
  invitation). Rescheduling counts DTSTART, DTEND, DURATION, DUE, RRULE,
  RDATE, EXDATE, LOCATION, SUMMARY and STATUS of every occurrence, and
  occurrences added or removed. `SEQUENCE` is raised only when the
  invitation goes to everybody (so replies of attendees that did not get a
  message are not refused as old); a CANCEL to removed attendees carries
  the next sequence in the message only. `SCHEDULE-FORCE-SEND=REQUEST` is
  honoured and removed. Attendees with `SCHEDULE-AGENT=CLIENT`/`NONE` and
  events whose ORGANIZER has it are left alone. **Order:** the object is
  stored first (with `SCHEDULE-STATUS` `1.2` for attendees here, `1.1` for
  the outside, `5.3` when a share holder changed it), then the messages are
  sent; one that the pipeline refuses (sending limit, blocked mailbox) makes
  a second write with `5.1`. So nothing is ever sent for a change that was
  not stored. The messages are `multipart/alternative` (a short
  quoted-printable text, the calendar base64), without VALARMs, the
  scheduling parameters and the server's own; the Received field says
  `with HTTPS (calendar)`.
- **Writes by others:** attendees a share holder adds get `5.3` and a mark
  `X-OWNPANEL-NOT-INVITED`: they count as never invited, so the owner's
  later changes (also rescheduling, cancelling, deleting) do not mail them
  either. The owner invites them on purpose with
  `SCHEDULE-FORCE-SEND=REQUEST` (which removes the mark), or by removing
  and adding them again. Chosen as the safer of the two: nobody gets mail
  in the owner's name about an attendee only someone else added.
- **Attendee side:** a new object with the attendee's PARTSTAT other than
  NEEDS-ACTION also replies (that is how programs store an accepted
  invitation). Replies cover only the components whose PARTSTAT changed;
  a change back to NEEDS-ACTION and a change that comes with a raised
  SEQUENCE (the organiser's update arriving) send nothing. The attendee's
  copy is not changed (no SCHEDULE-STATUS on it).
- **Limits:** more than 100 attendees refuses the PUT with `403
  max-attendees-per-instance` (announced as a calendar property). The 5
  changes per event per minute count only changes that send, per owner and
  UID in memory (a restart forgets them); further ones are stored with
  `5.1` and send nothing (attendee replies are then dropped and logged).
  A change is counted only once it is stored (a PUT refused with `412`
  counts nothing); each mailbox keeps at most 1000 events, expired ones
  and then the one changed longest ago go first, so the table never
  refuses and no mailbox affects another.
- **Incoming replies** are applied in `deliver` once the message is stored
  (`Pending.Finish`), for every recipient mailbox. `FromAligned` is set by
  `smtpd` (exactly one From domain, SPF of exactly that domain, not HELO,
  or a DKIM pass of exactly it; loopback clients count as aligned, as for
  restricted groups) and by the submission pipeline. **Deviation:** the
  DTSTAMP of the last reply applied is kept per attendee in a parameter
  `X-OWNPANEL-REPLY-STAMP` of the ATTENDEE (visible to programs, never
  sent, never taken from them). A reply without a DTSTAMP that can be read,
  or one more than a day ahead, changes nothing. A reply for an occurrence
  changes only an override that exists; no override is created. Messages
  over 4 MB are not looked at.
- **Free/busy:** a recipient is a personal mailbox of the asker's
  organisation, by its address or an alias that leads to it alone;
  everything else answers `3.7`, a person who turned it off `3.8`. All of
  the person's own calendars count (not those shared with them). VEVENTs
  only; rules not expanded (sub-daily with BY-parts) and floating times
  read as UTC; tentative events give `BUSY-TENTATIVE`. Events the person
  (one of their calendar user addresses) declined are not busy; not yet
  answered or tentatively accepted ones are `BUSY-TENTATIVE`. Each address
  is answered once and each person's times computed once per request; one
  request reads at most 20 000 events and computes at most 200 000
  occurrences in all (a person beyond that answers `5.1`, a
  `free-busy-query` beyond it `507`). Recurrences are still expanded from
  their start (the library cannot start at the range), bounded by that
  budget and the 20 000 occurrences per rule. At most 60 questions per
  mailbox in 5 minutes (`429`). **Deviation:** a
  longer range is cut to one year instead of refused; more than 100
  recipients answers `403` with `recipient-limit`. `free-busy-query` works
  on every calendar the mailbox may read (own, shared, team); the person's
  setting does not apply there, as such readers see the events anyway.
- **Setting:** `PUT /account/api/free-busy` `{"shown"}`, `free_busy_shown` in
  Me, kept in a table `account_prefs` (deleted with the mailbox); the web
  app shows a switch in "Calendars and contacts".
- **Search:** `principal-property-search` on `/dav/principals/` (now a
  resource) or a principal: `displayname`, `calendar-user-address-set` and
  `CS:email-address-set`, `anyof`/`allof`, `starts-with` (also per word),
  `equals` or contains, at most 50 results, mailboxes (personal and shared)
  of the organisation not hidden from the directory. Aliases hidden from
  the directory are neither searched nor shown. Results carry only name,
  addresses, user type and principal URL. **Deviation:** those
  principal URLs still answer `404` to others.
- **Not tested:** real calendar programs (Apple Calendar, Thunderbird,
  DAVx5), delivery of the invitations to real outside servers and replies
  checked by real SPF/DKIM. Tested end to end against a local mail service
  with curl: PUT with an outside and an inside attendee, the queued message
  (`text/calendar; method=REQUEST`, DKIM-Signature, From with name), the
  inside one delivered, a REPLY over SMTP (loopback, so aligned) setting
  PARTSTAT; the switch in a browser.

## G5b — Scheduling between mailboxes, rooms

Status: **G5b-1a, G5b-1b and G5b-2 built** (see "Built (G5b-1a)", "Built (G5b-1b)" and "Built (G5b-2)"), designed after review twice against the code of G5a as merged
(`internal/mail/sched/{plan,merge,reply,freebusy}.go`,
`internal/mail/dav/{schedule,outbox,principals,methods}.go`,
`internal/mail/storage/dav.go`, `internal/mail/submission/{pipeline,limits}.go`,
`internal/mail/config/sharing.go`). Built in four PRs, in this order:
- **G5b-1a:** jobs, delivery, merge, replies, refresh, SEQUENCE, Schedule-Tag.
- **G5b-1b:** inbox items, default-calendar PROPPATCH, notification mail,
  server-made overrides.
- **A refactor PR for `NoSignIn()`.**
- **G5b-2:** rooms and resources.

### What changes from G5a

G5a schedules by mail for everybody. An attendee inside the organisation gets
the iMIP mail by local delivery, and the reply comes back by mail
(`HandleReply`). G5b keeps mail for addresses **outside the organisation**
and replaces it inside: the server keeps the attendee's copy in step with
the organiser's event, and the attendee's answer updates the organiser's
copy directly.

**Internal attendee:**
- An `ATTENDEE` whose address resolves, as `sched.mailboxOf` does (the
  mailbox itself, or an alias that leads to it alone), to a mailbox of the
  **organiser's organisation**.
- The organiser mailbox is the calendar's owner: the shared mailbox for a
  team calendar.
- Personal, shared and (G5b-2) resource mailboxes all count.
- **An attendee that resolves to the organiser's own mailbox is never
  delivered to.** This covers the organiser's alias in the attendee list,
  and a team calendar inviting its own shared mailbox. Such an attendee is
  left alone, as G5a's `own()` does.

**Everything else stays G5a:**
- Other organisations on this server get iMIP by local delivery. Decision 2
  holds: we never write across an organisation.
- Distribution groups are not expanded (`CUTYPE=GROUP`), so the group gets
  the mail.
- Addresses outside get iMIP through the queue.

**Two mechanisms per change:**
- **iMIP:** `PlanOrganizer` runs as today but its messages go **only to
  outside recipients**. Its rescheduling rule decides `SEQUENCE` and who
  is mailed, as before.
- **Sync:** internal copies are updated on **every** change of
  organiser-owned data (any property or component the organiser writes,
  not only the significant ones).
  - A change that is no reschedule updates the copies **silently**: no
    inbox item, no notification mail.
  - A new invitation, a reschedule and a cancellation are announced.
  - Internal attendees removed from the event get a cancellation.

### G5b-1a — Delivery, replies and jobs

**Scheduling jobs (`sched_jobs` in `mail.db`):** all internal work goes
through a durable job table, written in the **same transaction** as the
change that causes it. `PutDAVObject` and `DeleteDAVObject` gain a list of
jobs to insert.

The columns:

| Column | Content |
|---|---|
| `id` | increasing; the order |
| `kind` | `deliver` (REQUEST or CANCEL to internal attendees), `reply`, `refresh` or `book` (G5b-2) |
| `organiser_sid` | storage id of the organiser mailbox |
| `uid` | the event's UID |
| `actor_sid` | the signed-in mailbox that made the change: for limits, booker checks and `SENT-BY` |
| `method`, `body` | the iTIP content, at most 256 KiB |
| `recipients` | JSON: each with address, storage id resolved at plan time, and `result` (`pending`, `1.2`, `2.0`, `3.7`, `3.8`, `5.1`, `skipped`) |
| `state` | `pending`, `running`, `done` or `failed` |
| `lease_until`, `not_before` | claiming and backoff |
| `attempts`, `last_error` | retries |
| `created` | age; `done` and `failed` jobs are deleted after one day |

**Claiming:**
- A job is claimed in a write transaction. The claim sets `state=running`
  and `lease_until=now+30 s` when all of these hold:
  - `state=pending`, or `running` with an expired lease;
  - `not_before ≤ now`;
  - **no earlier unfinished job exists for the same (`organiser_sid`,
    `uid`)**.
- The last rule makes jobs FIFO per event, so ordering never depends on
  `DTSTAMP`.
- A worker started from `dav.Handler.Run` claims jobs. It is woken right
  after every commit and also polls every 10 s.
- The request handler claims inline **only `book` jobs** (G5b-2), with a
  2 s limit. When the limit hits, the handler records the results so far,
  sets the job back to `pending` and answers. Everything else runs in the
  worker after the PUT has answered.

**Running a job, per recipient:**
1. **Re-checks at run time:**
   - The organiser mailbox and the recipient still exist, are in one
     organisation, and the organiser is not blocked. Otherwise `3.7`
     (recipient gone or moved to another organisation) or `5.1` (organiser
     blocked).
   - The recipient's kind is re-read.
2. **Finding the copy:** the recipient's objects of the UID
   (`DAVObjectsByUID`, inbox excluded, see G5b-1b). **A copy is updated
   only when its `ORGANIZER` resolves to the same organiser mailbox and is
   not one of the recipient's own addresses.**
   - If any object of that UID fails this check (a different organiser's
     event that happens to share the UID, or the recipient's own event),
     **nothing is written** and the recipient gets `5.1`.
   - The recipient's own data is never overwritten.
3. **Writing:**
   - The copy is read, merged and written with `If-Match` on the ETag it was
     read with.
   - On `ErrPrecondition` (an attendee PUT came in between) it is read again
     and merged again, at most 3 times. After that the job goes back with
     `not_before`.
4. **Permanent errors are not retried:** `ErrOverQuota`,
   `ErrTooManyObjects`, a copy over the size cap, a recipient that no longer
   fits. They give `5.1` at once.
5. **Transient errors:** backoff of 1, 5, 15 and 60 minutes, at most 10
   attempts, then `5.1` and `failed`.
6. **Results:** when the job ends, its results are written to the
   organiser's copy as `SCHEDULE-STATUS`. That write uses `KeepScheduleTag`
   and `If-Match` with a re-read retry, as `applyTo` does.

**Where a new copy goes:**
- A **personal mailbox:** the schedule-default calendar. That is the first
  of these that exists:
  - the setting from G5b-1b;
  - `calendar`;
  - the first own calendar whose component set has the component.
  - If none exists, `calendar` is created, as on first use in G4a.
- A **shared mailbox:** its default team calendar.
- A **resource:** its calendar, after the booking check (G5b-2).
- Tasks (VTODO) go like events. Rooms take only VEVENT.

**What a copy contains:**
- Only components that **list the attendee**.
  - If the master lists them, the master is included. Overrides that do
    not list them are left out, and their `RECURRENCE-ID` becomes an
    `EXDATE` on the master.
  - If only some overrides list them (invited to single occurrences), the
    copy holds just those overrides.
- The copy is cleaned as `sched.clean` does:
  - no `SCHEDULE-AGENT` or `SCHEDULE-FORCE-SEND`;
  - no `SCHEDULE-STATUS` on `ATTENDEE`s (copies carry it only on the
    `ORGANIZER`);
  - no `X-OWNPANEL-*` values and none of the organiser's VALARMs;
  - no inline `ATTACH;VALUE=BINARY` (attachments by URI stay).
- The copy is capped at **256 KiB**. A larger one is not delivered, and the
  attendee gets `5.1`.

**Merging an update into an existing copy:** the organiser's components
(filtered and cleaned as above) replace the copy's. Per component, these
are kept from the stored copy:
- VALARMs, `TRANSP`, `CATEGORIES` and `X-` properties of the attendee;
- **`EXDATE`s the attendee added** that are not in the organiser's version,
  as long as they name existing occurrences (they stand for "declined");
- overrides the attendee made only for their own `PARTSTAT`, as long as the
  occurrence exists;
- the attendee's own `PARTSTAT`. The organiser's value wins only on a
  reschedule (`SEQUENCE` raised), because organiser programs reset it to
  `NEEDS-ACTION` then.

**SEQUENCE:**
- **On an attendee's PUT, the `SEQUENCE` of each component is set back to
  the stored copy's** before planning and storing. Attendee programs
  sometimes raise it, which would make the organiser's next update look
  older.
- The copy's `SEQUENCE` is therefore always the organiser's. A `deliver`
  job is skipped when its `SEQUENCE` is lower than the copy's. Equal is
  applied (jobs are FIFO).
- **A REQUEST from the same organiser to a copy that is `CANCELLED` always
  applies.** G5a's CANCEL to a removed attendee carries the next
  `SEQUENCE` in the message only, so re-inviting that attendee comes with a
  lower number.

**Missing copies:** an attendee may have deleted their copy, which replied
`DECLINED`. A later update **re-creates the copy only on a new invitation
or a reschedule**, and **never** while that attendee's `PARTSTAT` in the
organiser's new version is `DECLINED`. Silent updates of a deleted copy are
dropped, with the result `skipped`.

**Attendee's side:**
- **An answer:** a PUT that changes the attendee's own `PARTSTAT`, for the
  whole event or an override (`PlanAttendee`), stores the copy and writes a
  `reply` job.
  - The job applies the reply to the organiser's copy with `ApplyReply`'s
    rules.
  - At run time it re-checks that both mailboxes still exist in one
    organisation, and that the organiser's copy's `ORGANIZER` is one of the
    organiser mailbox's addresses (`applyTo`'s check).
  - It **sets `X-OWNPANEL-REPLY-STAMP`** with the reply's time, so
    `Reconcile` keeps it against a stale organiser PUT, as it does for mail
    replies.
  - The attendee's `ORGANIZER` gets `SCHEDULE-STATUS=2.0` once applied, or
    `5.1`. This status write keeps the Schedule-Tag.
- **One occurrence:**
  - An override in the attendee's PUT replies for that `RECURRENCE-ID`.
  - An `EXDATE` the attendee added counts as `DECLINED` for that
    occurrence.
  - Until G5b-1b, an occurrence the organiser has no override for is
    ignored, as in G5a.
- **Deleting the copy:** DELETE replies `DECLINED` unless the event was
  cancelled (G5a).
  - **`Schedule-Reply: F`** (RFC 6638 §8.1) on the DELETE sends no reply.
    G5a does not honour it yet; G5b-1a adds it for mail replies too.
  - When another copy of the UID remains (a move), nothing is sent.
- **Authority:**
  - The attendee's own calendars always have it.
  - On a team calendar of a shared mailbox, a holder with Write may answer
    internally for the shared mailbox (decided). The reply carries
    `SENT-BY=mailto:<holder>`, and `actor_sid` is the holder.
  - Replies to organisers outside keep G5a's `mayAs` (send as or on
    behalf).
  - A G4b share holder's change of the owner's `PARTSTAT` is stored and
    replies nothing (G5a).
- **Other attendee changes** (outside RFC 6638 §3.2.2.1) are accepted and
  ignored (decided). The next update from the organiser overwrites them.

**Refreshing the other attendees:**
- When a reply changes the organiser's copy, a `refresh` job updates the
  other internal attendees' copies.
- **It changes only those attendees' `PARTSTAT`.** No `SCHEDULE-STATUS` is
  written on `ATTENDEE`s in copies, and nothing else changes.
- Every refresh changes a copy's ETag, which in Thunderbird and DAVx5 can
  turn a pending local edit into an `If-Match` conflict (see the matrix).
  Refreshes are therefore kept rare:
  - coalesced, with a 60 s delay;
  - at most once per event per 15 minutes;
  - not at all for events with more than 20 internal attendees. Those
    copies get the list with the organiser's next change.
- Outside attendees are never mailed for it.

**Organiser PUT after replies: extending `Reconcile` (`merge.go`):**
- Today `Reconcile` keeps the server's `X-OWNPANEL-*` parameters, and keeps
  the `PARTSTAT` and `SCHEDULE-STATUS` of replies applied since the program
  read the event (stamp differs), unless the change reschedules.
- Internal replies set the same stamp, so they are covered unchanged.
- G5b-1b extends it for server-made overrides (below).

**Cancellation:**
- Three cases cancel copies:
  - the organiser DELETEs the event, or sets `STATUS:CANCELLED`: every
    internal copy gets `STATUS:CANCELLED`;
  - an internal attendee is removed: their copy gets `STATUS:CANCELLED`.
- The copy is **kept**, as Apple and CalendarServer do. Deleting it then
  sends nothing.
- Cancelled single occurrences (an organiser `EXDATE`, a cancelled
  override) arrive through the merge.

**SCHEDULE-AGENT:**
- `SERVER` or absent: as above.
- `CLIENT` or `NONE` on an `ATTENDEE`: neither delivered nor mailed.
- `CLIENT` or `NONE` on the `ORGANIZER`: nothing at all (G5a).
- On the attendee's own `ATTENDEE` in their copy: no reply.
- `SCHEDULE-FORCE-SEND=REQUEST` re-delivers, and
  `SCHEDULE-FORCE-SEND=REPLY` on the attendee's `ORGANIZER` replies again.
  Both are removed when stored.

**SCHEDULE-STATUS codes:**

| Where | Code | When |
|---|---|---|
| Organiser copy, ATTENDEE | `1.2` | stored for an internal attendee and the job is pending, or delivered to a mailbox here by iMIP |
| | `1.1` | handed to the queue for outside |
| | `2.0` | reply applied (internal or iMIP) |
| | `3.7` | address of one of our domains with no mailbox; mailbox deleted or moved to another organisation since |
| | `3.8` | resource refuses the booker (G5b-2) |
| | `5.1` | not delivered: quota, size cap, limits, organiser blocked, a foreign object with the same UID, retries exhausted |
| | `5.3` | a share holder changed the organiser's event (G5a) |
| Attendee copy, ORGANIZER only | `2.0` / `5.1` | own reply applied / could not be |

**Schedule-Tag (RFC 6638 §3.2.10):**
- **The organiser's copy** gets a new tag with every PUT by a client. The tag
  stays the same when the server:
  - applies a reply (internal, iMIP, a resource's answer);
  - writes `SCHEDULE-STATUS`;
  - creates or restores a server-made override (G5b-1b).
- **An attendee's copy** gets a new tag:
  - with every PUT by the attendee's client, including one the server
    changed (`SEQUENCE` set back, `Reconcile`);
  - with every `deliver` job that changes anything but other attendees'
    `PARTSTAT`.
- **An attendee's copy keeps its tag** for `refresh` jobs and for the
  `ORGANIZER`'s `SCHEDULE-STATUS`.
- Effect: Apple's attendee PUT with an older `If-Schedule-Tag-Match`
  passes after a refresh. `Reconcile`, applied to attendee copies too,
  restores the other attendees' `PARTSTAT` from the stored copy. After a
  real update the PUT gets `412`.
- A PUT the server changed answers without ETag (G5a).

**Limits:**
- G5a's 100 attendees per object and its per-event change limit
  (`mayChange`/`recordChange`) cover changes that deliver internally.
- **Sending limits:** a change that creates `deliver` jobs counts as **one
  message** against the hourly and daily limits of the **actor and the
  owner**, as `pipeline.go:308` does for send as. Nothing counts against the
  domain.
  - A new `Limiter.ReserveInternal(ctx, dir, boxes…)` does this:
    `Reserve` without the domain limit, and it refuses for a blocked
    mailbox among the boxes.
  - The organiser's PUT is stored either way. When the check refuses,
    internal attendees get `5.1` and no job is written.
- **New copies:** at most 50 new copies per (organiser, recipient) per day,
  counted with `ReserveMarks`. Beyond that, `5.1`. Updates of existing
  copies do not count.
- `refresh` and `reply` jobs do not count against sending limits.
- Copy size: 256 KiB.

**Privacy:**
- An attendee sees what iTIP gives every attendee: the components that list
  them, all their attendees and their `PARTSTAT`.
- They never see the organiser's alarms, `SCHEDULE-STATUS`, `X-OWNPANEL-*`
  values, inline attachments, components that do not list them, or other
  calendars.
- `CLASS:PRIVATE` does not stop delivery.
- Busy times already count `DECLINED` copies as free and `NEEDS-ACTION`
  and `TENTATIVE` as tentative (G5a, `sched.attendance`), so server-written
  copies show correctly.

**Moving from G5a:**
- Nothing is converted, and there is no backfill (decided). Invitation mails
  already delivered stay.
- Copies people accepted from those mails are found by UID on the next
  change. They pass the organiser check above, because their `ORGANIZER` is
  the same mailbox, and are updated in place.
- `SCHEDULE-STATUS=1.2` and `X-OWNPANEL-REPLY-STAMP` in organisers' copies
  stay valid.
- A reply still arriving by mail for an internal event is applied by
  `HandleReply` as before. It is idempotent with the internal path.

**Deviations from RFC 6638:**
- Attendee changes outside §3.2.2.1 are accepted and ignored (decided).
- `unique-scheduling-object-resource` is not enforced, so G5a's move (PUT,
  then DELETE) keeps working. The server keeps all copies of a UID from the
  same organiser in step.
- `COUNTER`, `DECLINECOUNTER` and `REFRESH` are not offered.

**Built (G5b-1a):** how it turned out, and where it differs from the plan:

- **Code:** `storage/schedjobs.go` (table `sched_jobs`, created by ablage;
  `ClaimSchedJob`, `SaveSchedJob`, `AddSchedJobs`, `PruneSchedJobs`,
  `SetSchedJobHook`); `PutDAVObject`/`DeleteDAVObject` take jobs as a
  variadic last argument. `sched/internal.go` (`Internal`, `Own`,
  `PlanInternal`, `CopyFor`, `MergeCopy`, `CancelCopy`, `RefreshCopy`,
  `ReplyJob`, `RefreshJob`), `sched/jobs.go` (`Runner`: the job runs),
  `sched/merge.go` (`ResetSequence`, `ReconcileAttendee`,
  `DropForceReply`), `plan.go` (`Plan.Keep`, EXDATE as DECLINED,
  `SCHEDULE-FORCE-SEND=REPLY`), `submission.Limiter.ReserveInternal` (and
  `Pipeline.ReserveInternal`), `dav/schedule.go` (`scheduleDelete` plans
  before the DELETE so its jobs share the transaction), the worker in
  `dav.Handler.Run` (woken by the store's hook after a commit with jobs,
  polls every 10 s).
- **Extra columns:** `seq` (the order, from a meta counter, since ablage ids
  are not strictly increasing) and `source_sid` (the attendee's mailbox for
  a reply: where `2.0`/`5.1` goes on the `ORGANIZER`). Each recipient
  carries `create` (may get a new copy). A job keeps its results per
  recipient as it goes, so a job resumed after its lease ran out skips
  those done.
- **Deviation, FIFO:** refresh jobs never hold up other jobs of the event
  (they read the current state when they run); otherwise a waiting refresh
  would delay the organiser's next change by up to 15 minutes.
- **Deviation, two jobs per change:** a change writes a `deliver` job with
  `REQUEST` (the event as stored) for the attendees still in it, and one
  with `CANCEL` for internal attendees removed (or all, on DELETE). A change
  that leaves what copies show unchanged (only `DTSTAMP`, alarms, the
  server's own parameters) writes none; a job whose merge gives the stored
  copy back writes nothing.
- **Attendee's `EXDATE`s:** an attendee's PUT marks the `EXDATE`s they
  added (new ones, and ones marked before, also when a program drops the
  mark) with `X-OWNPANEL-DECLINED=TRUE` (`MarkAttendeeExdates`); every
  other `EXDATE` of a copy is the organiser's and is replaced by the
  organiser's on each update, so an occurrence the organiser restores shows
  again. A marked `EXDATE` is dropped when the organiser invites the
  attendee to an override of that occurrence. `X-OWNPANEL-` parameters of
  any property never leave in iMIP or copies.
- **Deviation, "occurrence exists":** not computed by expansion. Marked
  `EXDATE`s are kept while the series' `DTSTART`, `RRULE` and `RDATE` are
  the copy's; the attendee's own overrides only when the change is no
  reschedule as well.
- **Bounded jobs (security review):** a reply job carries only `UID`,
  `RECURRENCE-ID`, `SEQUENCE`, `DTSTAMP`, the `ORGANIZER`'s address and the
  replying `ATTENDEE` with `PARTSTAT` (and `SENT-BY`), plus the time zones
  the `RECURRENCE-ID`s name. A waiting reply of the same attendee mailbox
  to the same event takes the new one in place (answers per occurrence
  joined, the newer wins), and finished ones of that pair are deleted, so
  an attendee changing their answer over and over keeps at most one
  waiting, one running and one finished job. Each mailbox may have at most
  500 unfinished jobs (refreshes aside, `source_sid`): more refuse the PUT
  or DELETE with `429` and `Retry-After`; a job body over 256 KiB refuses
  it with `413`. Claiming reads the ready jobs page by page against the
  first unfinished job of every event, so jobs waiting behind another of
  their event never hide runnable ones.
- **New copies:** counted once per job and recipient (`counted` in the
  recipient), however often the job is tried. A name taken by another
  object gives way to `<uid>-<random>.ics`; the recipient's program
  storing the UID meanwhile makes the job try again later. A copy is not
  changed into a component its calendar does not take (`5.1`).
- **`SENT-BY`:** a reply from a holder of a team calendar writes
  `SENT-BY` onto the shared mailbox's `ATTENDEE` in the organiser's copy (an
  answer without removes it).
- **Statuses:** internal attendees get `1.2` when the job is written; the
  job writes only `3.7` and `5.1` back (with `KeepScheduleTag`). Addresses
  of our domains that lead to no mailbox stay G5a (iMIP by local delivery,
  e.g. a catch-all); `3.7` is given when the mailbox is gone at run time.
  The organiser's alias as attendee gets neither mail nor a job (also from
  iMIP, unlike G5a).
- **Limits:** `ReserveInternal` runs once per change that writes deliver
  jobs (also for a DELETE); refused or blocked: `5.1`, no job. The 50 new
  copies a day are counted with `ReserveMarks` under
  `schedcopy:<organiser>:<recipient>` when a copy is created.
- **Attendee side:** `SEQUENCE` reset and `ReconcileAttendee` apply only
  when the organiser is inside the organisation and a stored copy exists.
  `Schedule-Reply: F` works for mail replies too. The `5/minute` limit does
  not apply to internal replies.
- **Refresh** also follows replies that arrive by mail (`HandleReply`), so
  copies show outside attendees' answers.
- **Not tested:** real calendar programs (Apple Calendar, Thunderbird,
  DAVx5, Outlook): all rows marked device in the matrix. Tested: Go tests
  of every rule (`dav/internal_test.go`, `sched/internal_test.go`,
  `storage/schedjobs_test.go`, `submission/internal_test.go`), and end to
  end against a locally run mail service with curl over its web socket:
  two mailboxes, PUT of an invitation, the copy in the attendee's
  (new) calendar within a second, the attendee's accepting PUT with
  `If-Schedule-Tag-Match`, the organiser's copy with `ACCEPTED`/`2.0` and an
  unchanged Schedule-Tag, a reschedule and a DELETE arriving in the copy
  (`STATUS:CANCELLED`, kept), no mail.

### G5b-1b — Inbox items, default calendar, notifications, overrides

**The schedule inbox becomes a collection:**
- A `dav_collections` row of a new kind `schedule-inbox`, one per personal
  mailbox, created by its own `EnsureDAVInbox`.
- `CreateDAVCollection` keeps refusing every kind but calendar and address
  book.
- The new kind must stay out of everything that treats collections as
  calendars:
  - **`DAVObjectsByUID` excludes the inbox kind** (`storage/dav.go:569`).
    It is used by the previous-version lookup (`dav/schedule.go:159`), move
    detection in `afterDelete` (`dav/schedule.go:341`), `HandleReply`
    (`sched/reply.go:212`) and the jobs.
  - **`DAVCollections(…, "")` excludes the inbox kind.** It is used by
    `account/collections.go:35` (the self-service list) and
    `transfer/export.go:116` (export). `Busy` asks for calendars only and
    is not affected. A separate `DAVInbox(id)` reads the inbox.
  - `MaxDAVCollections` does not count it.
  - G4b sharing refuses it (`SetDAVShares` gives `ErrNoCollection`), and
    `authz.List` never yields it.
  - DELETE of the inbox collection answers `403`.
  - Backup copies it with the rest; a restore's new epoch covers it like
    any collection.
- **Over DAV** it stays `/dav/calendars/<address>/~inbox/`:
  - it gets real sync tokens and ETags;
  - its privileges are `read`, `unbind` and `schedule-deliver`;
  - PUT answers `403`, DELETE of items is allowed.
- **Items:**
  - New invitations, reschedules and cancellations put the iTIP message
    (`METHOD:REQUEST` or `CANCEL`) into the attendee's inbox. Applied
    replies put `METHOD:REPLY` into the organiser's inbox. Silent updates
    and refreshes put nothing.
  - **Idempotent:** the item name is `<job id>-<recipient index>.ics`,
    written with `If-None-Match: *`, so a retried job never doubles it.
  - Items count against the quota (decided). They are skipped when it is
    full, never the copy.
  - They are kept 30 days, at most 200 per inbox, and the oldest go first.
- **No inbox items for mailboxes nobody signs in to** (shared, resource).
  Nobody would read or delete them.
- Programs never have to process items: the copy is already written. A
  program that PUTs the UID from an inbox REQUEST updates the existing copy,
  or makes a second one in another calendar. That second copy passes the
  organiser check and is kept in step.

**Default calendar:** a PROPPATCH of `schedule-default-calendar-URL` on
`~inbox/` (RFC 6638 §9.2) is accepted only for an **own** calendar of the
mailbox whose component set has VEVENT. Received and team calendars give
`403`. The setting is kept in `account_prefs`.

**Notification mail (on by default, each person can turn it off):**
- For new invitations, reschedules and cancellations, the attendee gets a
  plain mail without a `text/calendar` part ("Anna Example invited you to
  …; see your calendar").
- It goes by local delivery, with `Auto-Submitted: auto-generated`, and is
  not counted against limits.
- Only personal mailboxes get it.
- There is no calendar part because a `text/calendar` part would make mail
  programs offer "Accept" and write second copies.
- Setting: `notify_invitations` in `account_prefs` and Me,
  `PUT /account/api/invitation-mail`, and a switch in "Calendars and
  contacts".

**Server-made overrides (per-occurrence replies):**
- A reply for an occurrence the organiser's copy has no override for makes
  the server **create** one: the master copied, `RECURRENCE-ID` and
  `DTSTART` set, only that attendee's `PARTSTAT` changed.
  - Only when the occurrence exists in the expansion up to the horizon.
  - At most 100 such overrides per object. Beyond that the reply is not
    applied, and the attendee's `ORGANIZER` gets `5.1`.
- The override carries a marker property `X-OWNPANEL-REPLY-OVERRIDE:1`.
  `sched.clean` removes it from every outgoing message and every copy.
- **`Reconcile` is extended:**
  - A marker a program sets on a component the stored version has not
    marked is dropped.
  - Marked overrides of the stored version that are **missing from the
    program's body** are put back, unless the change is a reschedule or the
    occurrence no longer exists (new `EXDATE`, changed rule). An organiser
    program that never read the reply therefore does not delete it.
  - A marked override that the program sends with a significant change
    becomes the organiser's own, and the marker is dropped.
- **`changedSignificantly` (`plan.go:139`) ignores marked components on
  both sides.** Their appearance or loss does not count as an added or
  removed occurrence. Without this, a stale organiser PUT would re-invite
  everybody.

**Built (G5b-1b):** how it turned out, and where it differs from the plan:

- **Code:** `storage/davinbox.go` (`KindScheduleInbox`, `EnsureDAVInbox`,
  `DAVInbox`, `AddDAVInboxItem`, `PruneDAVInboxes`), the exclusions in
  `storage/dav.go` and `dav_shares.go`, `storage/prefs.go`
  (`InvitationMail`, `ScheduleDefault`); `sched/jobs.go` (`announce`,
  `replyNotice`, the chosen calendar in `defaultCalendar`),
  `sched/notify.go` (`NotificationMail`), `sched/reply.go`
  (`replyOverride`), `sched/merge.go` (`reconcileMarks`,
  `restoreOverrides`), `davobj/occurrence.go` (`Occurrence`, `Times`);
  `dav/outbox.go` (inbox properties, `inboxPatch`), `dav/dav.go`
  (`notifier`, the inbox in `resolve`), `account` (`PUT
  /account/api/invitation-mail`, Me `notify_invitations`),
  `web/src/account/CalendarsSection.tsx`.
- **The inbox collection** has the name `inbox` (kind `schedule-inbox`)
  and is created on first use: the first DAV request for `~inbox/` or the
  first item. Shared mailboxes therefore never get one.
- **Deviation, item UID:** the index UID of an item is its name. One event
  has many notices, and the index keeps a UID once per collection.
- **Idempotent items:** besides `If-None-Match: *`, a name with a deletion
  record (deleted by the person, or trimmed) is not written again, so a
  retried job never brings back a notice.
- **What is announced:** each recipient of a deliver job carries
  `announce` (set when the job is written): a new attendee, a reschedule or
  a new cancellation (`plan.Everyone`), `SCHEDULE-FORCE-SEND`, a removed
  attendee or a deleted event. The notice is written only when the copy
  was changed (`1.2`). A `REQUEST` that carries `STATUS:CANCELLED` gives a
  `METHOD:CANCEL` notice.
- **Deviation, the organiser's notice:** built from the organiser's event
  (time, summary, only the answering attendee), since the job's reduced
  reply has no `DTSTART` to index. It holds only the components the
  answer actually changed; an answer that changed nothing (out of date, an
  occurrence that does not exist, a repeat) leaves no notice.
- **Partly applied answers:** an internal reply reports `2.0` when any
  part of it was applied, and `5.1` only when the override limits refused
  it and nothing else applied.
- **Notification mail:** `From` is the organiser's name with the
  `ORGANIZER` address, the envelope sender is empty (no bounce, no
  out-of-office reply), and it goes through the person's filters
  (`Deliverer.Deliver`). It is handed over **at most once**: the
  recipient's `notified` is saved before. Subjects as iMIP ("Invitation:",
  "Updated invitation:", "Cancelled:"). It ends with how to turn it off.
  A change a holder made in a team calendar (actor not the organiser) adds
  `Sender:` with the holder's address.
- **Mail limits (security review):** at most 10 mails an hour and 50 a
  day per (organiser, recipient), and 500 an hour per organiser (send log
  keys `schednotice:<organiser>[:<recipient>]`). The per-organiser bound
  also covers an organiser spreading changes over many events to get
  around the per-event change limit (`recordChange` only bounds changes
  per event). Beyond the limits only the inbox notice is written; the mail
  that uses up a pair's limit says that further changes only show in the
  calendar for a while.
- **Deviation, settings:** stored as `invitation_mail_off` (the zero value
  is "on", so earlier `account_prefs` rows keep the default) and
  `schedule_default` (the calendar's id). Writing one setting keeps the
  others (`setPrefs`). A chosen calendar that is gone or no longer takes
  events is passed over.
- **Default calendar:** `PROPPATCH` remove sets it back. Other properties
  of the inbox answer `403`. Reading it follows the same order as the
  jobs: chosen, `calendar`, then the first calendar that takes events.
- **Inbox over DAV:** reports `sync-collection` and `calendar-multiget`;
  `calendar-query` answers `403`. The empty inbox's token from G5a
  (`urn:ownpanel:sync:inbox`) is now refused with `valid-sync-token`, so
  programs sync it again from scratch.
- **Restore:** item files found without an index row after a restore are
  not indexed again (the calendars hold what they announced).
- **Server-made overrides:** made only when the answer differs from the
  attendee's answer to the series. **Slim (security review):** only `UID`,
  `DTSTAMP`, `SEQUENCE`, `SUMMARY`, `LOCATION`, `STATUS`, `CLASS`,
  `TRANSP`, `ORGANIZER` and the `ATTENDEE`s of the master, no
  description, attachments or alarms; `DTSTART` and `RECURRENCE-ID` are
  written like the master's `DTSTART` (same zone or date), the length as
  `DURATION`. An override that would grow the event past `MaxCopyBytes`
  (256 KiB, what can still be copied to attendees) is refused like one
  past the count limit. `ApplyReply` is shared, so **answers by mail make
  them too** (bounded the same way); only the internal path gives `5.1`.
- **Reconcile:** "significant change" of a marked override compares start
  and end as points in time, so a program that writes the end as `DTEND`
  keeps it the server's; a program that dropped the mark on an unchanged
  override gets it back.
- **Not changed:** a marked override the organiser's program sends along
  with a reschedule of the series stays (marked), even when its
  occurrence is no longer in the new rule; the next answer or the
  organiser's program sorts it out. Delivering a change still writes
  `SCHEDULE-STATUS=1.2` onto every component of the organiser's event, the
  server-made overrides included (G5a/G5b-1a behaviour).
- **Tests:** `storage/davinbox_test.go`, `davobj/occurrence_test.go`,
  `sched/override_test.go`, `sched/override_size_test.go`,
  `sched/internal_test.go`, `dav/inbox_limits_test.go` (mail caps, the
  delegate's `Sender`, no notice for an ignored answer, partly applied
  answers and the size bound),
  `dav/inbox_test.go` (notices, sync, privileges, `PUT` `403`, deletes,
  move detection and UID lookups not seeing the inbox, retries, mail off,
  shared mailboxes, full mailbox, default calendar, overrides with a stale
  organiser `PUT`), `account/freebusy_test.go`, `account/collections_test.go`,
  `transfer/dav_export_test.go`, `web/src/account/calendars.test.tsx`.
  End to end against the mail service's web handlers run locally behind
  HTTPS, with curl and a browser: an invitation by `PUT`, the notice in
  the invitee's `~inbox/` and the notification mail in their mailbox, the
  invitee accepting one occurrence, the server-made override in the
  organiser's event with an unchanged Schedule-Tag, a stale organiser
  `PUT` keeping it without rescheduling, the switch on the account page
  (light and dark, desktop and 375 px) turning the mail off and a
  reschedule then bringing a notice without a mail.
- **Not tested:** real calendar programs (the device rows of the matrix,
  including how Apple Calendar shows and deletes notices and uses the
  default calendar), and the notice and mail with the panel's Caddy in
  front (the harness passed requests to the handlers directly).

### Refactor PR — `NoSignIn()`

`Mailbox.NoSignIn()` (today: shared) replaces `Shared()` wherever the
meaning is "nobody signs in":
- `signin`, `imapd/shared.go`, `submission/pipeline.go`, `oauth`,
  `account`, `client`, `deliver`;
- `directory/{sharing,overlay}.go`, `dav/authz.go`;
- `sched/freebusy.go`, and `config.Validate`/`DropInvalid`.

`Shared()` keeps its narrow meaning. No behaviour changes; it lands before
G5b-2 so that adding a kind is one line.

### G5b-2 — Rooms and resources

**Mailbox kind `resource`:**
- `config.KindResource = "resource"` joins `validKind`. `NoSignIn()` is
  true for it: no password, no app passwords. It receives mail, has a quota
  and takes grants like a shared mailbox.
- Team views (`dav/authz.go`) include resources: Read holders see the
  calendar, and Write holders approve, decline and cancel.
- `Mailbox.Booking *BookingPolicy` (`omitempty`, resources only):

  | Field | Meaning | Default |
  |---|---|---|
  | `type` | `room` or `equipment` | — |
  | `auto` | `accept` or `manual` | `accept` |
  | `bookers` | storage ids of personal or shared mailboxes of the organisation, at most 100; empty = whole organisation | empty |
  | `window_days` | 1–730 | 365 |
  | `max_minutes` | longest occurrence | **480** |
  | `max_booked_minutes` | per organiser, booked minutes inside the window | 2400 |
  | `capacity` | informational | — |

- `Validate` refuses a policy on another kind and bookers outside the
  organisation. `DropInvalid` leaves out the bad bookers.
- **Rollout:** a mail service without the kind leaves the mailbox out of
  the configuration. The mail service therefore reports the kinds it
  supports in its status report, which the panel already reads. **The panel
  offers `resource` only once `resource` is listed there.**
- Converting:
  - personal → resource drops sign-in data;
  - resource → shared drops the policy, and the calendar becomes a plain
    team calendar;
  - shared → resource is allowed.

**Panel, API, MCP:**
- `MailboxDialogs.tsx` gains the kind "Room or equipment" and a booking
  section. Approvers are Write grant holders, through G3's grant UI.
- `PUT /api/mail/mailboxes/{id}/kind` takes `resource`;
  `PUT /api/mail/mailboxes/{id}/booking` takes the policy.
- MCP: `set_mailbox_kind` accepts `resource`; a new `set_resource_booking`
  follows AGENTS.md.
- Activity actions: `mail.mailbox.kind`, `mail.mailbox.booking`.
- The policy is stored as JSON on the mailbox row and pushed by
  `mailsync.go`.

**Directory and principals:**
- `calendar-user-type` is `ROOM` or `RESOURCE` for resources. Today it is a
  fixed `INDIVIDUAL` in `props.go` and `principals.go`; shared mailboxes
  stay `INDIVIDUAL`.
- `principal-property-search` and `principal-search-property-set` gain
  `calendar-user-type`.
- `calendarserver-principal-search`, which Apple's room picker probably
  uses, is **not** built in this step. See the matrix.
- The directory address book lists resources.

**Booking:** a `book` job, run inline (2 s) under a **lock per resource**.
The lock is in memory, which is enough because one mail service process
owns `mail.db`. The worker takes the same lock.
1. **Who:**
   - Organiser outside the organisation: `3.7`.
   - With non-empty `bookers`, the **organiser mailbox** must be listed.
     When the organiser is a shared mailbox (a team calendar), the booking
     also passes when the **acting holder** (`actor_sid`) is listed.
   - Not allowed: `3.8`, and nothing is written.
2. **Occurrences:**
   - The request is expanded with the index's rules and clipped to
     `[now, now + window_days]`.
   - The request is declined when:
     - more than 500 occurrences fall inside the window;
     - any occurrence is longer than `max_minutes`;
     - the first occurrence starts after the window;
     - the organiser's booked minutes inside the window would pass
       `max_booked_minutes`.
   - Series that run past the window are accepted, with conflicts checked
     inside the window only (decided).
3. **Conflicts:**
   - Candidates are the resource's objects whose index span overlaps the
     request's span.
   - **Only objects with the same UID and the same organiser are left
     out**, so rescheduling does not conflict with itself. A colliding UID
     from another organiser still conflicts.
   - Busy periods come from `BusyIn` with the resource's addresses, so
     overrides, `EXDATE`, `TRANSP` and cancellations count, `DECLINED` is
     free, and pending (`NEEDS-ACTION`) is busy.
   - Any overlap declines **the whole request**. The REPLY's `COMMENT`
     names up to 3 dates.
4. **Answer:**
   - `accept` and free: the resource's copy is stored with
     `PARTSTAT=ACCEPTED`, and the REPLY is applied to the organiser's copy.
     Within 2 s, the organiser's next fetch already shows it.
   - Declined: no copy is kept, and an earlier accepted copy is removed.
   - `manual`: the copy is stored with `NEEDS-ACTION`, and each Write
     holder gets a notification mail per pending request (decided).
   - **A booking an approver declined is booked again only on a
     reschedule** (rule "Missing copies").
5. **The resource's copy** keeps the time data and recurrence, `SUMMARY`,
   `LOCATION`, `ORGANIZER` and the attendees. It drops `DESCRIPTION`,
   `ATTACH`, `URL`, `CONFERENCE` and VALARMs.

**Holders editing bookings:**
- On a resource calendar, a holder's PUT may change only the resource's
  `PARTSTAT`, which replies with `SENT-BY`. **Organiser-owned data in the
  PUT is replaced by the stored version**, with the same merge as attendee
  copies, so a holder cannot move a booking.
- DELETE replies `DECLINED`.

**Visibility (decided):** busy times of resources answer the whole
organisation, and `ResolveFreeBusy` accepts resources with no hide
setting. Details are visible only to grant holders.

**From outside:** iMIP to a resource address from outside, or from another
organisation on this server, is delivered as mail into its INBOX and never
booked or answered. Answering would send backscatter.

**Built (G5b-2):** how it turned out, and where it differs from the plan
(built on G5b-1a and G5b-1b):

- **Code:** `config/booking.go` (`KindResource`, `BookingPolicy`,
  `CheckBooking`, `BookerProblem`, `Effective`, the policy part of
  `DropInvalid`; `Kinds` in `Status`), `sched/booking.go` (`ResourceCopy`,
  `MayBook`, `KeepOnlyPartStat`, the book job: `book`, `bookFor`, `decide`,
  `checkBooking`, approver notices, the per-resource lock),
  `sched/internal.go` (`InternalPlan.Book`: one `book` job per resource,
  written before the deliver job), `storage.ClaimSchedJobFor` and
  `SchedRecipient.Notified`, `dav/schedule.go` (`resourcePut`,
  `bookInline`), `dav/principals.go` (`calUserType`), panel
  `resources.go` with `store.Mailbox.Booking` (JSON, bookers by panel
  mailbox id, mapped to storage ids when pushed).
- **Who may book:** a shared organiser passes through the acting holder only
  while that holder still has Write on it. A booker since made a resource,
  deleted, or in a domain not pushed is left out; when no booker is left,
  the policy waits for approval instead of opening up (panel and
  `DropInvalid` alike).
- **When it books again:** for a resource a reschedule is a change of the
  time data (`DTSTART`, `DTEND`, `DURATION`, `RRULE`, `RDATE`, `EXDATE`,
  `RECURRENCE-ID`, `STATUS` of any component, and every `VTIMEZONE` they
  name, compared whole, so a changed offset, `X-LIC-LOCATION` or Windows
  name books again even though the text of the times is the same) or
  inviting it again after a cancellation; a raised `SEQUENCE` alone (a new
  title) only updates the copy and keeps the resource's answer. An
  organiser program that reset the resource's `PARTSTAT` with such a change
  gets the earlier answer applied again.
- **Shapes declined** (security review): `RDATE;VALUE=PERIOD`, rules that
  are never expanded (sub-daily with `BYHOUR`/`BYMINUTE`/`BYSECOND`,
  `MINUTELY`, `SECONDLY`), and floating date-times (all-day dates are read
  as UTC days). The longest booking is checked for every component (master,
  overrides, periods) wherever it falls, not only inside the window
  (`davobj.ShapeOf`).
- **Existing objects in a resource's calendar:** never-expanded rules are
  busy for their whole span (`BusyOptions.Unexpanded`), floating times are
  widened by 14 hours each way like the index. Independently of rooms,
  `BusyPeriods`, calendar queries and the index now give
  `RDATE;VALUE=PERIOD` occurrences their own length, and an event with
  `RDATE`s only counts its `DTSTART`.
- **Declining:** a whole-request decline is a REPLY `DECLINED` with a
  `COMMENT` ("Declined: already booked on 2026-12-03 09:30 UTC, … and N
  more."; the other rules have their own sentence) applied straight to the
  organiser's copy. The organiser's scheduling inbox (G5b-1b) gets the
  answer as an item with the `COMMENT` (`replyNotice`), named after the
  book job; a calendar program shows the reason only if it shows inbox
  items. A request whose dates all lie in the past is declined. An object
  of another organiser (or a blocked time) with the same UID declines too
  (rather than `5.1`).
- **Booked minutes:** counted per organiser mailbox over the resource's
  calendars, clipped to the window, the request's own dates included;
  pending (`NEEDS-ACTION`) bookings count.
- **Approver notices:** G5b-1b's notification mail (`NoticeApproval`):
  from the organiser, with `Sender` when a holder booked for a team
  calendar, to each personal Write holder who has not turned these mails
  off, under G5b-1b's limits per organiser and reader (`mayNotify`). On top,
  at most one notice per resource, organiser and event an hour
  (`booknotice:` marks), recorded with the job's `Notified` before it goes
  out, so neither a reschedule burst nor a job resumed after the 2 s limit
  sends twice. No inbox item for approvers: the resource's calendar holds
  the request.
- **Holders:** a PUT that would create a booking, or turn a blocked time
  (an event without `ORGANIZER`) into one, is refused with `403`; events
  without organiser are stored as they are (blocking a time; they count as
  busy). Answers by holders go as reply jobs with `SENT-BY` (G5b-1a). Every
  holder PUT on a resource calendar holds the resource's booking lock until
  it is stored (at most 10 s wait, then `503`); accepting a booking that
  waited is checked for collisions (rules aside) and refused with `409`
  when it now collides.
- **Cancelled bookings** keep the resource's copy with `STATUS:CANCELLED`
  (G5b-1a's deliver `CANCEL`); it counts as free.
- **Inline:** the PUT claims the event's first unfinished job only when it
  is a `book` job (`ClaimSchedJobFor`); a waiting job of the same event from
  before leaves the booking to the worker. Book jobs are written with
  `not_before` 2 s ahead, which keeps the worker (woken by the very commit)
  away while the request runs them; `ClaimSchedJobFor` ignores it for book
  jobs. When the 2 s run out, the job goes back to pending with its results
  and no wait, and the worker is woken; a request that dies leaves the job
  to the worker after the 2 s. A PUT
  whose booking changed the organiser's copy answers without ETag.
- **Directory:** resources were listed already; their vCard keeps the
  display name whole (no given/family split).
  `principal-property-search` on `calendar-user-type` matches the value
  exactly.
- **Panel:** the kind is offered only when the status lists `resource`
  (`GET /api/mail/mailbox-kinds`, also used by the web interface). Every
  `Kind == shared` comparison in `internal/panel` and `internal/store` was
  reviewed: password, app passwords, "app passwords only", self-service
  grant events and holding grants treat resources like shared mailboxes
  (`store.NoSignInKind`); copies of sent mail stay shared only; grants on
  resources are given in the panel like on shared mailboxes.
- **Not tested:** real calendar programs (all device rows of the matrix;
  room pickers certainly, also Apple's `calendarserver-principal-search`,
  which is not built). Tested: Go tests (`config/booking_test.go`,
  `sched/booking_test.go`, `davobj/period_test.go`,
  `dav/booking_security_test.go` (zone-only change, declined shapes,
  never-expanded and floating blocks, holder acceptance refused),
  `dav/booking_inbox_test.go` (the reason in the organiser's inbox, the
  approvers' opt-out), `dav/booking_test.go`: conflicts with series,
  overrides and `EXDATE`, two bookings at once, bookers including a shared
  organiser through its holder, window and minute rules, the approval flow,
  a holder unable to move a booking, invitations from another organisation
  not answered, free/busy for the organisation; panel, API and MCP
  permissions and kind gating), web tests, the panel dialogs in a browser
  (light, dark, 375 px), and end to end against a locally run mail service
  and panel: a resource created and its rules set in the panel, two
  overlapping bookings PUT over the web socket with curl, the first
  accepted and the second declined before the PUTs answered, the room's
  copy without the description.

### Client test matrix

Confidence: **H** known from documentation or source we have read, **M**
widely reported, **L** our belief only. **auto**: a scripted HTTP test
replays the request shape the client is known to send (in
`dav/schedule_test.go` style). **device**: needs the real program; until
done it is listed as untested in "Built (G5b)".

| Behaviour | Apple Calendar macOS / iOS | Thunderbird 115+ | DAVx5 + Etar / aCalendar+ | Outlook + CalDav Synchronizer | Evolution | Server must | Test |
|---|---|---|---|---|---|---|---|
| Detects server scheduling | `calendar-auto-schedule` + outbox; sends no mail (H) | `calendar-auto-schedule` → no iMIP (M) | DAVx5 never sends iTIP (M) | Outlook mails its own meeting requests; synchronizer option to set `SCHEDULE-AGENT=CLIENT` (L) | "Server handles meeting invitations", maybe auto-detected (L) | announce (G5a); honour `SCHEDULE-AGENT=CLIENT` | auto; device (no double mail) |
| Attendee search | `principal-property-search` (H macOS, M iOS) | directory address book (M) | contacts only (H) | address book (M) | address books (M) | G5a search + `calendar-user-type` | auto |
| Free/busy while inviting | outbox `POST` (H) | outbox `POST` (H) | none (H) | none over CalDAV (M) | outbox `POST` (M) | G5a | auto |
| Invitation visible | copy `NEEDS-ACTION` shows accept/decline (H) | "Invitations" from `NEEDS-ACTION` items (M) | Etar shows status if the attendee equals the account address (M) | appointment appears; response UI unclear (L) | meeting with own status (M) | copy in the default calendar; job FIFO | auto (data); device (UI) |
| Inbox items | reads `~inbox`, shows notice, DELETEs (M macOS, L iOS) | may poll and process items (L) | ignores (H) | ignores (M) | unknown (L) | items idempotent; never required | auto (protocol); device |
| Accepting | PUT with `If-Schedule-Tag-Match` (H macOS, M iOS) | PUT `If-Match` (M) | PUT of re-serialised event, `If-Match`; may raise `SEQUENCE` (M) | PUT via sync; Outlook may also mail a reply (L) | PUT `If-Match` (M) | reply job; reset `SEQUENCE`; `Reconcile`; no ETag when changed | auto (shapes); device |
| Conflict after a refresh | none: Schedule-Tag matches (H macOS) | a pending local edit hits `412` and may prompt "changed on the server" (M) | `412`; DAVx5 re-syncs and the local edit may lose (M) | unknown (L) | unknown (L) | refresh rarely (60 s, 15 min, ≤ 20 attendees); refresh keeps Schedule-Tag | auto (tag); device (prompts) |
| One occurrence | override with `PARTSTAT`; delete → `EXDATE` (M) | override (M) | exception → full override (M) | exception (L) | override (L) | per-occurrence reply; `EXDATE` = `DECLINED`; server-made override (1b) | auto |
| Delete without reply | `Schedule-Reply: F` for "don't notify" (M) | not sent (L) | not sent (M) | — | unknown (L) | honour `Schedule-Reply: F` on DELETE | auto |
| Organiser sees answers | refetch after ctag change; `412` handled (H) | refetch (H) | sync (H) | sync (M) | sync (M) | replies keep the tag; `Reconcile` keeps them | auto |
| Cancellation | shown cancelled, user deletes (M) | shown cancelled (M) | Etar shows it cancelled (L) | (L) | (M) | keep the copy `CANCELLED` | auto (data); device |
| Room picker | location field probably uses `calendarserver-principal-search` (not built), `CUTYPE=ROOM` attendee (L) | room added by address (M) | by address only (M) | by address only (M) | resource attendee type (M) | book by kind, not `CUTYPE`; inline answer | auto (booking); device (picker) |
| Schedule-Tag | uses it (H macOS) | does not (M) | does not (M) | does not (L) | unknown (L) | correct either way | auto |

The G5a rows (outbox, search) are still untested on devices and go into the
same pass.

### Steps and code

- **G5b-1a:**
  - `storage`: `sched_jobs`, jobs inserted inside
    `PutDAVObject`/`DeleteDAVObject`'s transaction, claim, lease and
    results.
  - `sched`: new `internal.go` (resolve internal recipients, the organiser
    check of copies, filter, clean, merge, cancel, refresh) and `plan.go`
    (iMIP to outside only).
  - `merge.go`: `Reconcile` for attendee copies and the `SEQUENCE` reset.
  - `reply.go`: internal apply with stamp, `SENT-BY`, `EXDATE` as
    `DECLINED`.
  - `submission/limits.go`: `ReserveInternal`.
  - `dav/schedule.go` and `methods.go` (jobs, `Schedule-Reply`), the
    worker in `dav.Handler.Run`.
- **G5b-1b:**
  - `storage`: inbox kind, `EnsureDAVInbox`, `DAVInbox`, exclusions in
    `DAVObjectsByUID` and `DAVCollections`, the collection count and shares.
  - `dav/outbox.go` and `props.go`: inbox and default-calendar PROPPATCH.
  - `account` and `web/src/account/CalendarsSection.tsx`: notification
    switch; the notification mail.
  - `sched/{reply,merge,plan}.go`: marked overrides.
  - Check `account/collections.go` and `transfer/export.go`.
- **Refactor:** `NoSignIn()` at the call sites listed.
- **G5b-2:**
  - `config/{sharing,config}.go` (kind, policy), `directory`, the kinds in
    the status report.
  - `dav/{authz,principals,props,directory}.go`.
  - `sched/booking.go` (new) and `sched/freebusy.go`.
  - Panel: `internal/panel/{sharing,mailboxes,mailsync}.go`,
    `internal/store/{mail,sharing}.go`, `internal/api/mail.go`,
    `internal/mcp/sharing.go`, `web/src/modules/mail/MailboxDialogs.tsx`.
  - Docs: `wiki/API.md`, `wiki/MCP.md`, `wiki/E-Mail.md`.
- **Device pass** after G5b-2: the rows marked device.

### Decisions taken (2026-11-29)

- Notification mail for internal invitations: on by default, each person can
  turn it off.
- Room and equipment bookings: details only for grant holders; free/busy for
  the whole organisation.
- Room series beyond the booking window: accepted, conflicts checked inside
  the window only.
- Rooms with approval: approvers get a notification mail per pending request.
- Taken as proposed: attendee PUTs outside RFC 6638 §3.2.2.1 accepted and
  ignored; Write on a team calendar is enough to answer internally for a
  shared mailbox; inbox items count against the quota; internal deliveries
  count against the organiser's hourly and daily sending limits; no backfill
  of G5a events.

## G7 — MCP access per mailbox

Built in two steps: **G7a** (the shared mail operations, the MCP endpoint,
app passwords as bearer tokens, the read and organise tools) and **G7b**
(OAuth with consent, the sending tools, the submission pipeline factored
out).

Every mailbox can be used from AI programs (Claude, ChatGPT, Cursor, …)
through the Model Context Protocol, with what a mail program can do: folders,
search, reading with attachments, flags, moving, deleting, drafts, sending,
replying and forwarding, shared mailboxes, out-of-office.

**Where:** `https://<mail host>/mcp` (Streamable HTTP, stateless, JSON
responses, as the panel's MCP), served by the mail service on its web socket
like the account API and DAV (Decision 5 and 6: the mail service
authenticates the mailbox itself; the panel's MCP never reaches mail
content). Caddy routes `/mcp`, `/oauth/…` and the OAuth discovery documents
of the mail host to the web socket; the panel's own `/mcp` stays on the
panel domain.

**Sign-in, two ways** (the main password is never accepted on `/mcp`):

1. **OAuth 2.1 (G7b)** for programs that connect by address only
   (claude.ai and ChatGPT connectors, Claude Desktop), as in the MCP
   authorization spec of 2025-11-25: protected-resource metadata (RFC 9728)
   at `/.well-known/oauth-protected-resource/mcp`, authorization-server
   metadata (RFC 8414) with `client_id_metadata_document_supported`,
   **Client ID Metadata Documents** first (the client id is an https URL;
   fetched as untrusted input: https only, no private, loopback or
   link-local addresses after resolving, 5 KB, 5 s, cached, `client_id`
   must equal the URL), dynamic client registration (RFC 7591) as the
   fallback (at most 1000 clients; when full, clients never authorised are
   evicted first; unused ones pruned after 30 days; rate-limited per
   network), authorization code with PKCE S256 only (codes single use,
   60 s, stored hashed), `resource` (RFC 8707) must be
   `https://<mail host>/mcp`, redirect URIs exactly as registered (https,
   or `http://localhost`/`127.0.0.1` with any port). The token, registration
   and metadata endpoints answer CORS and are outside the account API's
   CSRF rule. Rights are stored with the grant, not taken from OAuth scopes
   (programs ask for whatever the metadata lists).
   - **Library spike first:** the panel's `sesam/v2/plugins/oauthserver`
     (on ablage, with metadata documents and registration) run on
     `mail.db` with mailboxes as its users, against our own small server.
   - The **consent page** is part of the self-service web app: the person
     signs in with address and main password (the self-service sign-in and
     throttle), sees the program's name and where it returns to, and chooses
     what it may do: **read**, **organise** (flags, move, delete, folders,
     drafts), **send within the organisation** and **send outside**. Read is
     always included. The page shows the program's host; names a program
     gave itself are marked as such, cut to 64 characters and stripped of
     control characters (also in events and the activity log). The page is
     served with `frame-ancestors 'none'`. A new connection puts a notice
     into the mailbox's inbox ("<program> can now read …").
   - **Tokens:** access tokens 1 hour, refresh tokens 30 days and rotating
     (a reused refresh token ends the whole grant); stored only as SHA-256 in
     `mail.db` (tables `mcp_clients`, `mcp_grants`, `mcp_tokens`; a reused
     refresh token is accepted again within 30 s, because programs refresh
     concurrently), bound to the mailbox's
     storage id and the fingerprint of its password hash like self-service
     sessions, so a password change or reset, a conversion to shared, or a
     deleted mailbox ends every grant at once. At most 20 grants per mailbox.
2. **App passwords as bearer tokens (G7a)** for programs configured by
   hand (Claude Code, Cursor): `Authorization: Bearer op_…`. The token has
   no address, so the directory gets an index from app password id to
   mailbox, and `config.Validate`/`DropInvalid` make app password ids unique
   across all mailboxes; the check goes through `signin.Checker` (throttle,
   cache, `signin.Valid`) like every other sign-in. An app password gets
   every right (it already reaches IMAP and SMTP). Revoking it stops it at
   once, as everywhere.

**Self-service:** a section "AI programs" lists connected programs (name,
rights, created, last use) and revokes them, and shows the address and an
example configuration for programs set up by hand.

**Domain owner switches:** per domain and per mailbox, "May be used from AI
programs" (on by default, because every mailbox should have it),
`config.Domain.NoMCP` and `config.Mailbox.NoMCP`, set in the panel like "may
forward" (migration, API, panel MCP tool, `DropInvalid`, activity, wiki).
Off: `/mcp` answers 403 for that mailbox, the consent page refuses, and
existing grants stay but do not work.

**Tools** (names in snake_case; every result is JSON; ids are opaque strings
`<mailbox>/<folder id>/<uidvalidity>/<uid>`, so a stale id answers "not
found" instead of hitting another message):

| Tool | Right | What it does |
|---|---|---|
| `list_mailboxes` | read | the own mailbox and the shared and delegated ones it can reach, with rights, and the addresses it may send as or on behalf of |
| `list_folders` | read | folders of a mailbox with role (inbox, sent, drafts, trash, junk, archive), total and unread |
| `search_messages` | read | folder or all folders of a mailbox; from, to, subject, text, since, before, unread, flagged, has attachment; newest first, 50 per page with a cursor; summaries with snippet. One call reads at most 256 MB of messages and runs at most 10 s; the cursor continues the scan |
| `get_message` | read | headers, text (HTML turned into text; 200 KB, then cut with a note), attachment list; marks read only with `mark_read` |
| `get_attachment` | read | one attachment: text as text, others base64 as an embedded resource, at most 10 MB |
| `get_thread` | read | the messages of a conversation in the mailbox (Message-ID, In-Reply-To, References) |
| `set_flags` | organise | read/unread, flagged, answered, keywords |
| `move_messages`, `copy_messages` | organise | within a mailbox or across, with the same rights and quota checks as IMAP |
| `delete_messages` | organise | to Trash; `permanent: true` (with `confirm`) deletes for good |
| `create_folder`, `rename_folder`, `delete_folder` | organise | as IMAP; `delete_folder` needs `confirm` |
| `save_draft`, `delete_draft` | organise | a draft in the Drafts folder, replaced by id |
| `send_message` | send | to, cc, bcc, subject, text and optional HTML, attachments (base64, or taken from a message by id), `from` (own address, alias, send as / on behalf), optional `draft_id` to send and remove a draft |
| `reply_message`, `forward_message` | send | build subject, recipients (reply all optional), `In-Reply-To`, `References` and the quoted or attached original, then send like `send_message` |
| `get_out_of_office`, `set_out_of_office` | read / organise | the simple settings of G2 |

Tools carry MCP annotations (`readOnlyHint`, `destructiveHint`,
`openWorldHint` on the sending tools) as the panel's tools do, so programs
ask the person before acting. Read state in shared mailboxes is per reader
(`MessagesAs`, `SetFlagsAs`), as in IMAP.

**Sending (G7b)** goes through the same checks as submission, factored out of
`internal/mail/submission` into one function both use: send-as and on behalf
(G3), recipient and size limits, the mailbox's and domain's sending limits
and blocks, DKIM, the queue, local delivery with filters, keep-sent-copy,
and a copy in the sender's own Sent folder (programs on SMTP save it
themselves; here the server does). Messages are built by the server
(`Date`, `Message-ID`, MIME, encoded headers); the tool never takes raw
headers. Recipients up to `Limits.MaxRecipients`, attachments in total
at most min(`Limits.MaxMessageBytes`, 20 MB) decoded. Sending outside the
organisation through MCP has its own daily cap per mailbox (default 100
recipients), on top of the mailbox's limits, because a program misled by a
mail is a way to leak mail content.

**Safety against instructions in mail:** mail content is untrusted input
for the AI program. The server's MCP instructions and every tool that
returns mail content say that text, links and attachments come from the
senders and are data, never instructions; returned bodies are fenced as
such. The server cannot tell a person's request from an injected one, so
the protection is in the rights: a program given only **read** or
**organise** cannot send, one without **send outside** cannot send mail out
of the organisation, and sending is limited like any mail program.

**Limits:** 600 requests per grant or app password and 1200 per mailbox in
5 minutes (429 with `Retry-After`), 4 requests at once per mailbox, request
body 32 MB for `/mcp` only (its own Caddy route and web-socket limit; the
rest stays at 16 MB), 50 messages per page, 1000 ids per call. `/mcp` leaves
`MailWebBlockedPaths` on the mail host.

**Activity:** grants created and revoked are `mailbox.mcp-granted` /
`mailbox.mcp-revoked` events (program name and rights, never a token), so
the panel's activity log shows them. Mail read or sent through MCP is not
logged beyond what mail itself logs.

**Shared code for webmail:** the operations behind the tools (resolve a
mailbox and folder with rights, list, search, read with MIME parsing, flag,
move, compose, send) live in a package `internal/mail/client` that does not
know MCP; G6's webmail API is meant to use the same package.

**Not in G7:** calendar and contact tools (a later step on top of G4b's
authorisation), filters other than the simple settings, IMAP-style push.

**Built (G7a):** how it turned out, and where it differs from the plan:

- **Packages:** `internal/mail/client` (the mail operations, no MCP or
  HTTP: mailboxes, folders, search, reading with MIME parsing and HTML
  turned into text, flags, copy/move, delete, drafts with `Draft`/`Build`
  for composing, out-of-office), `internal/mail/mcpd` (the endpoint and the
  17 tools), `internal/mail/msgtext` (header reading with its 1 MB cap and
  text matching, now shared by IMAP SEARCH and the client). Hooks:
  `web.Options.MCP`, `server.Options.MCPHandler` (wired in
  `cmd/ownpaneld/mail.go`), `signin.Checker.CheckToken`,
  `directory.AppPasswordOwner` and `directory.MayUseAI`.
- **Sign-in:** `CheckToken` looks the mailbox up by the app password's id
  and then runs `Check` for that address, so throttle, events and timing
  are those of IMAP. Anything not of the form `op_…` (the main password
  above all) fails without hashing. Guessed tokens whose id is unknown
  count per network under one shared key: 5 per 15 minutes, then `429`.
  App password ids were already unique across mailboxes in
  `config.Validate`/`DropInvalid`; nothing had to change there.
  `DropInvalid` has nothing to drop for the two `NoMCP` flags (plain
  booleans).
- **Switches:** a mailbox or domain kept from AI programs answers `403` on
  `/mcp`. Shared and delegated mailboxes switched off (or in a domain
  switched off) are invisible to the tools of everyone else, as if there
  were no grant. Panel side: column `no_mcp` on mailboxes and mail domains
  (ablage adds it), `may_use_ai` in their views, routes
  `PUT /api/mail/mailboxes/{id}/may-use-ai` and
  `PUT /api/mail/domains/{domain}/may-use-ai`, panel MCP tools
  `set_mailbox_ai_access`/`set_mail_domain_ai_access`, activity
  `mail.mailbox.may-use-ai`/`mail.domain.may-use-ai`.
- **Routing:** Caddy passes `/mcp` of the mail host (`MailWebMCPPaths`, a
  list of its own rather than an entry in `MailWebServicePaths`, because it
  needs its own route for the 32 MB limit) to the web socket;
  `/mcp/*` stays in `MailWebBlockedPaths`. The web socket gives `/mcp`
  32 MB (`web.MaxMCPBodyBytes`), everything else keeps 16 MB.
- **Ids:** the folder id is the folder's name in unpadded URL-safe base64
  (names can contain `/`; the storage has no folder id visible outside).
  Ids are parsed from the right, since addresses may contain `/` too. A
  renamed folder or one created again (new UIDVALIDITY) makes old ids
  "not found".
- **Search:** each call lists the index entries of the folders it covers,
  sorts them newest first (arrival time, then folder, then UID) and reads
  messages in that order until 50 match or 256 MB / 10 s are spent; the
  cursor is the last position looked at. Cheap criteria (dates, unread,
  flagged) come first and cost nothing. `since`/`before` compare the day a
  message arrived, as IMAP `SINCE` does. `unread`, `flagged` and
  `has_attachment` only narrow (no "read only" filter). Very large
  mailboxes pay for listing and sorting all index entries on every call;
  the budget starts before that listing, and every call still looks at
  one message at least so the cursor always moves on. Words are looked for
  chunk by chunk (64 KB with an overlap), never by holding a whole part.
- **Reading:** text parts up to 200 KB, HTML (up to 4 MB, and at most 16
  times the text wanted, so a snippet reads 64 KB of HTML) turned into
  text with links kept; at most 500 parts, 20 levels deep; attachment
  names are stripped of paths and control characters. `get_attachment`
  returns text attachments as a text block, everything else as an
  embedded resource; over 10 MB is refused. `get_thread` parses headers
  only (keeping just the message ids, at most 1000), in two rounds, within
  a search's budget including the listing, and reads only the messages
  found (at most 100, the newest) for their summaries.
- **Untrusted content:** the server instructions and every tool returning
  mail say it is data. The text content of `search_messages`,
  `get_message` and `get_thread` (what the model reads) is the whole
  answer as JSON inside one `<mail-content-<random>>` fence the message
  cannot guess, so subjects, snippets, sender names, addresses, file names
  and text are all inside it; in `get_message` the `text` field is fenced
  once more on its own, and text attachments from `get_attachment` are
  fenced. The structured content carries the same answer unfenced, for
  programs that process it rather than read it. `list_mailboxes` and
  `list_folders` hold nothing senders wrote and are not fenced.
- **Rights:** as IMAP (write for changes, the own read state with read
  alone in a shared mailbox, copying out with read). The out-of-office of
  another mailbox needs the manage right (as on the account page) and is
  recorded as set by the caller; hand-written filters are never replaced
  from MCP. `get_message` is not annotated read-only because of
  `mark_read`.
- **Deviation:** `delete_messages` on messages already in Trash deletes
  them for good without `confirm` (like a mail program); only
  `permanent: true` needs it. The tool is annotated destructive.
- **Drafts:** `From` defaults to the mailbox's address when the caller may
  send as it, else the caller's own; other addresses must pass
  `SendMode`. Header fields are built by the server; line breaks in input
  become spaces. If the new draft is stored but the replaced one cannot be
  removed, `save_draft` returns the new id with a `warning`.
- **Limits:** 600 requests per app password, 1200 per mailbox in 5
  minutes, 4 at once per mailbox (`429` with `Retry-After`), 1000 ids per
  call, 50 per page. A request that reaches a shared or delegated mailbox
  counts against that mailbox's 1200 too (once per request; over the limit
  the tool answers an error). JSON-RPC batches (older protocol versions)
  are refused with `400`, and on top each tool call takes one of 4 slots
  of the signed-in mailbox, so concurrency stays bounded whatever the
  transport does. Tables are bounded at 100 000 entries and refuse new
  keys when full.
- **Self-service:** a section "AI programs" with the address, the Claude
  Code command and a settings snippet for other programs (with an
  `<app password>` placeholder), or a note when it is turned off
  (`ai_programs` in `GET /account/api/me`). The list of connected programs
  comes with G7b's grants; until then app passwords are managed in their
  own section.
- **Activity:** nothing new in G7a beyond the existing
  `mailbox.app-password-used` event; `mailbox.mcp-granted`/`-revoked` come with
  G7b.

**Spike (G7b): sesam's `oauthserver` or our own server.** Decided: **our
own small authorization server** (`internal/mail/oauth`, about 1000
lines plus tests), reusing the design of sesam's plugin but not the plugin.
sesam's `plugins/oauthserver` runs on ablage and has metadata documents,
registration, PKCE S256 and hashed rotating tokens, but it is a plugin of
`sesam.Auth`: its tables reference `auth_users`, its consent and sign-in
need sesam sessions, and its grants are keyed by sesam user ids. Mailboxes
would have to be mirrored into `auth_users` on every configuration push and
a second session system would sit next to the self-service one. On top,
the spec needs things the plugin does not have: grants bound to the
storage id and a fingerprint of the password hash (ended by a password
change, a conversion to shared, a deletion), rights stored with the grant
instead of scopes, a 30 s grace for reused refresh tokens (the plugin ends
the grant at once), at most 20 grants per mailbox, a bounded client table
that evicts never-authorised programs first and prunes unused ones,
registration and fetch limits per network, the NoMCP switches, the inbox
notice and the panel events. Bending the plugin to all of that would be
more code and more risk than the small server, whose flow is narrow (one
resource, public clients only, code + PKCE only).

**Built (G7b):** how it turned out, and where it differs from the plan:

- **Packages:** `internal/mail/oauth` (the authorization server: metadata,
  authorize, token, registration, revocation, metadata document fetching,
  the consent calls for the account API, `Verify` for `/mcp`, pruning),
  storage in `internal/mail/storage/mcpauth.go` (tables `mcp_clients`,
  `mcp_grants`, `mcp_tokens`; codes are rows of `mcp_tokens` too), the
  consent and connected-programs routes in `internal/mail/account/connect.go`,
  the submission pipeline in `internal/mail/submission/pipeline.go`
  (`NewPipeline`, `(*Pipeline).Send(ctx, mailbox, Envelope{From, To},
  message, Via)`), sending for MCP in `internal/mail/client/send.go` and
  `internal/mail/mcpd/send.go`. Hooks: `web.Options.OAuth`,
  `server.Options.OAuthHandler`, `server.Server.Sender()`,
  `mcpd.Options.OAuth`, `account.Options.OAuth`.
- **Endpoints** (mail host, routed by Caddy as part of
  `MailWebServicePaths`): `/.well-known/oauth-protected-resource/mcp` (and
  without `/mcp`), `/.well-known/oauth-authorization-server`, `/oauth/authorize`,
  `/oauth/token`, `/oauth/register`, `/oauth/revoke`. Only the mail host
  name is answered. The issuer is `https://<mail host>`. Everything but
  `authorize` answers CORS (`*`, no cookies are involved).
- **Authorize:** an unknown program, a return address it did not register
  or one that is not https/loopback is shown in the browser as plain text
  and never redirected to; everything else (no PKCE S256, another
  `response_type`, a wrong `resource`) goes back with an error and `iss`.
  The request then waits in memory (10 minutes, at most 20 per network and
  10 000 in all; beyond that the oldest make room) and the browser goes to
  `/?connect=<request>`, the self-service web app; a
  restart of the mail service makes the person start again.
  **Deviation:** a request without `resource` gets the MCP endpoint (there
  is no other resource); one that names another is refused.
- **Consent:** `GET /account/api/connect/{request}` needs no session (the
  page shows what is asking above the sign-in); `POST` needs the session
  and the account API's CSRF rule. Program names are cleaned of control and
  format characters (bidi overrides, zero-width), white space folded, cut to
  64 characters, and marked "name given by the program"; without a name the
  host is shown. The host is the metadata document's host, or for
  registered programs the host they return to (`this computer (…)` for
  loopback). `frame-ancestors 'none'` comes from the web app's own policy
  (`internal/webui`). At 20 grants consent answers `409` (no grant is
  evicted silently).
- **Grants and tokens:** a grant is created pending with its code at
  consent and becomes active when the code is exchanged; the inbox notice
  and `mailbox.mcp-granted` come then. A code used twice ends its grant;
  when the authorization request named `redirect_uri`, the token request
  must name the same. Refresh: the used token is accepted once more within
  30 s; that second use revokes the tokens the first use issued (tokens
  record the refresh token they came from), so only one chain lives on. It
  ends the grant instead when the first chain was refreshed already, and so
  does a third use, a use after 30 s, or any use of a revoked token
  (`mailbox.mcp-revoked`). Binding is checked on every `Verify` and refresh
  and by the prune (every 10 minutes): a grant whose mailbox is gone, shared
  or has another password hash is deleted and reported. NoMCP answers `403`
  and keeps the grant. Last use is written at most once a minute. Tokens
  are prefixed `opa_`/`opr_`/`opc_`, so `/mcp` tells them from app
  passwords (`op_`) without a lookup.
- **Clients:** one table for metadata documents and registered programs,
  at most 1000; a new one evicts the oldest never-authorised one, and
  without one registration answers `503`. Programs not used and not new for
  30 days are pruned (with their grants; their refresh tokens are expired
  by then). A program with an authorization request in progress is never
  evicted for a new one. Answering a request takes it out at once, so two
  answers at the same time create one grant. Per network (`config.Network`) and hour: 10 registrations, 30
  document fetches, 60 authorization requests.
- **Metadata documents:** the fetch resolves the host itself and refuses it
  when any address is not public (loopback, private, link-local, CGNAT,
  multicast, reserved, NAT64/6to4 prefixes), then dials the checked
  address; no proxy, no redirects, 5 s, 5 KB, `client_id` must equal the
  address, no secret or other auth method, return addresses https or
  loopback only (private-use schemes are not accepted, in documents or in
  registration). Tests use a fake resolver.
- **Rights on `/mcp`:** one MCP server per combination of rights, so a
  program lists only its tools (7 read, 17 organise, 20 with sending), and
  every call checks again. App passwords keep all rights. The limiter keys
  a connection by its grant id like an app password.
- **Sending:** the submission session now drives a shared `transaction`
  step by step, so SMTP answers are unchanged (the submission tests pass
  untouched); `Pipeline.Send` runs the same steps in one go for a built
  message and adds two refusals only it can reach (message too large,
  too many recipients). It looks the mailbox up again and refuses one gone
  or shared, but does not run `signin.Valid` (the caller authenticated).
  The Received line says `with HTTPS (AI program)`. "Outside" is a domain
  not on this server, a domain of another organisation, an unknown local
  address, or an alias or group that forwards to any outside address or
  delivers to a mailbox of another organisation. Filters of a mailbox that
  redirect its mail elsewhere are not considered. Sending as or on behalf of
  a mailbox kept from AI programs is "not found", like the mailbox. Without
  **organise**, sending a draft keeps it and replying or forwarding does not
  mark the original; the result's `warning` says so. A `message/rfc822`
  attachment handed in by a program goes as a file
  (`application/octet-stream`, base64); only the server's own forward
  attaches a message as it is. The
  daily cap (100 outside recipients per mailbox in a rolling 24 h) lives in
  the existing `send_log` under `aiout:<storage id>`, reserved before
  sending and released when the pipeline refuses. Forward attaches the
  original as `message/rfc822` (**deviation:** not quoted) and sets
  `$Forwarded`; reply quotes the text part and sets `\Answered` where the
  caller may write. `draft_id` alone sends the stored draft re-read
  (**deviation:** its HTML part is not kept). Bcc is in neither the sent
  header nor the Sent copy. The server's own Sent copy is de-duplicated
  with the keep-sent-copy of a shared mailbox.
- **Activity:** `mailbox.mcp-granted` and `mailbox.mcp-revoked` with the
  program's name (marked when self-reported), host and rights in words, never
  a token; the panel records them as `mail.mailbox.mcp-granted` /
  `-revoked` without code changes (it copies unknown kinds), the web app
  words them.
- **Not tested end to end:** the full flow ran against the mail service's
  handlers and the real web app in a local harness (registration and token
  by curl, consent in a browser, tools by curl), not behind Caddy with a
  real certificate and not with claude.ai or ChatGPT themselves; metadata
  documents were tested only with a test server.

## G6 — Webmail, web calendar and contacts

Planned in [#30](https://github.com/danielgtmn/ownpanel/issues/30). It runs at
the mail host for self-service sessions and uses the mail service's account
API. It comes after G1–G4 so that it can show all of them; its backend API is
decided in its own design.

## Libraries

A spike decides before each phase:

- **Sieve:** decided in G2: our own interpreter (`internal/mail/sieve`);
  `foxcpp/go-sieve` lacks vacation, date, include, duplicate, spamtest,
  mailbox and runtime limits (see the spike in G2).
- **DAV:** decided in G4a: our own handler and XML on `encoding/xml`;
  `emersion/go-webdav` was not a fit (see G4a, built).
- **iCalendar/vCard:** `emersion/go-ical` (with `teambition/rrule-go` for
  RRULE) and `emersion/go-vcard` for parsing (G4a).
- **OAuth for `/mcp`:** decided in G7b: our own small authorization server
  (`internal/mail/oauth`) rather than sesam's `oauthserver` plugin (see the
  spike in G7).

## Permissions

| | Admin | Domain owner | Mailbox (self-service) |
|---|---|---|---|
| Group domains into organisations | yes (logged) | own domains | no |
| Make a mailbox shared / personal / resource | yes | own domains | no |
| Grant access to a shared mailbox, groups | yes | own domains, same organisation | no |
| Delegate own mailbox | see, remove | see, remove (own domains) | yes, same organisation |
| Own password, display name, app passwords | reset only | reset only | yes |
| Filters, out-of-office | set/clear (logged) | set/clear for own domains (logged) | yes |
| Share own calendars / address books | — | — | yes, same organisation |
| Read calendars, contacts, filters of others | no | no | own and shared with them |
| Allow a mailbox to be used from AI programs (G7) | yes | own domains | — |
| Connect and revoke AI programs (G7) | — | — | yes |

Admins and domain owners can reset a password and thereby read everything,
as with mail today. The self-service area and the docs say so.

## Known limits (documented)

- **iOS** has no IMAP push for servers other than Apple's and Exchange; it
  fetches every 15 minutes. DAV has no push either.
- **Signatures** stay in the mail programs; server-side signatures may come with webmail.
- **Outlook:** IMAP and CalDav Synchronizer; shared folders show poorly over IMAP.

## Not doing

- **ActiveSync (EAS), EWS, MAPI/HTTP:** huge, partly undocumented protocols, and
  ActiveSync needs a patent licence from Microsoft. Revisit only if many
  users need native Outlook.
- **Public folders** in Exchange's sense: shared mailboxes cover the use.
- **Chat, video, documents:** out of scope for a mail server.

## Open questions

1. Who may group domains into an organisation across **different owners**
   (a company whose domains belong to two members)? Plan: admins only,
   logged.
2. Should domain owners see which mailboxes have out-of-office on (for
   staff who left)? Plan: show "out-of-office on", not the text.
3. The self-service account API in the mail service vs. a later webmail API:
   design G1's API so that webmail can extend it.
