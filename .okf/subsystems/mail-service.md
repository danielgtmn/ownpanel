---
type: Subsystem
title: Mail service and groupware
description: "Deprecated: e-mail moved to OwnMail. Was ownpanel's own mail server (ownpaneld mail) for receiving, sending, filtering and sharing mail plus calendars and contacts, configured by the panel over an admin socket."
resource: https://github.com/danielgtmn/ownpanel/tree/3cb80a3a/internal/mail
tags: [mail, groupware, caldav, sieve, mcp, scheduling]
generated: { by: claude-code/claude-opus-5-5, at: 2026-11-30T23:55:00Z }
status: deprecated
sources:
  - id: ownmail
    resource: https://github.com/danielgtmn/ownmail
    title: OwnMail repository
  - id: wiki-email
    resource: https://github.com/danielgtmn/ownpanel/blob/main/wiki/E-Mail.md
    title: wiki/E-Mail.md
  - id: wiki-config
    resource: https://github.com/danielgtmn/ownpanel/blob/main/wiki/Configuration.md
    title: wiki/Configuration.md
  - id: commit-mail-send
    resource: https://github.com/danielgtmn/ownpanel/commit/e94ea6c
    title: "Commit e94ea6c: feat(mail): let the panel hand its own messages to the mail server"
  - id: commit-field-wins
    resource: https://github.com/danielgtmn/ownpanel/commit/dc65d8c
    title: "Commit dc65d8c: fix(email): admin changes win only over the same field"
  - id: commit-access-stays
    resource: https://github.com/danielgtmn/ownpanel/commit/12dc3af
    title: "Commit 12dc3af: fix(email): access the panel takes away stays away"
  - id: commit-push-continues
    resource: https://github.com/danielgtmn/ownpanel/commit/d907abe
    title: "Commit d907abe: fix(email): one mailbox's data never stops the push for everyone"
  - id: commit-delegate-private
    resource: https://github.com/danielgtmn/ownpanel/commit/7cb6066
    title: "Commit 7cb6066: fix(email): keep out-of-office and forwarding set by a delegate private from the panel"
  - id: wiki-mail-arch
    resource: https://github.com/danielgtmn/ownpanel/blob/main/wiki/E-Mail-Architecture.md
    title: wiki/E-Mail-Architecture.md
  - id: wiki-groupware
    resource: https://github.com/danielgtmn/ownpanel/blob/main/wiki/Groupware-Architecture.md
    title: wiki/Groupware-Architecture.md
  - id: pr-208
    resource: https://github.com/danielgtmn/ownpanel/pull/208
    title: "PR #208: share calendars and address books (G4b)"
  - id: pr-209
    resource: https://github.com/danielgtmn/ownpanel/pull/209
    title: "PR #209: MCP access per mailbox (G7a)"
  - id: pr-211
    resource: https://github.com/danielgtmn/ownpanel/pull/211
    title: "PR #211: connect AI programs by address and send from them (G7b)"
  - id: pr-219
    resource: https://github.com/danielgtmn/ownpanel/pull/219
    title: "PR #219: free/busy and invitations to and from outside (G5a)"
  - id: pr-225
    resource: https://github.com/danielgtmn/ownpanel/pull/225
    title: "PR #225: scheduling between mailboxes of one organisation (G5b-1a)"
  - id: pr-228
    resource: https://github.com/danielgtmn/ownpanel/pull/228
    title: "PR #228: scheduling inbox, mail about invitations, answers to single dates (G5b-1b)"
  - id: pr-230
    resource: https://github.com/danielgtmn/ownpanel/pull/230
    title: "PR #230: rooms and equipment (G5b-2)"
  - id: issue-217
    resource: https://github.com/danielgtmn/ownpanel/issues/217
    title: "Issue #217: Setting up e-mail without dead ends"
---

# Deprecated

The mail service was removed from ownpanel; e-mail is now its own project,
[OwnMail](https://github.com/danielgtmn/ownmail), which runs standalone.[^ownmail]
See [E-mail moved to OwnMail](/decisions/email-moved-to-ownmail.md) for why
and what an update does. This concept describes the mail service as it was
before the move; the wiki pages and code paths it cites no longer exist on
`main`.

# Boundary

`ownpaneld mail` runs as `ownpanel-mail` under its own user and keeps its own
`mail.db` plus message files. It never reads the panel database: the panel
pushes configuration over a local admin socket whose contract lives in
`internal/mail/config`. `internal/passwd` (argon2id, `passwd.CheckNew`) and
`internal/mailsetup` are shared so both sides apply identical rules. The panel
sends its own mail (password resets, backup alerts) via the admin endpoint
`POST /send`.[^wiki-mail-arch] [^commit-mail-send]

# What it does

| Area | Summary |
|------|---------|
| Receiving | SMTP 25, IMAP 993; SPF/DKIM/DMARC with `Authentication-Results`, DNS blocklists, content score → Junk, dangerous attachments refused, optional greylisting |
| Sending | submission 587/465, sender must be own address or alias, DKIM, on-disk queue with retries and bounces, per-mailbox/per-domain limits; non-public MX addresses are skipped (5.4.4) |
| Filters | own Sieve interpreter and ManageSieve (4190), out-of-office (RFC 5230/3834), forwarding with SRS; see [Own Sieve interpreter](/decisions/own-sieve-interpreter.md) |
| Sharing | personal and shared mailboxes; rights read, write, manage, send-as, send-on-behalf; shared folders at `Shared/<address>` with per-reader read state; distribution groups |
| Self-service | mail host `/account/api/`: password, display name, app passwords (shown once), app-passwords-only, storage, mail-program and Apple setup; cookie `__Host-ownpanel_mailbox`, 30 min idle / 12 h max |
| Calendars, contacts | CalDAV/CardDAV with sync-collection at `https://<mail host>/dav/`, per-organisation directory, `/.well-known` discovery; sharing within the organisation (received collections appear as `shared~…` in the receiver's home, writes charged to the owner) |
| Scheduling | `calendar-auto-schedule`: iMIP REQUEST/CANCEL/REPLY to outside (From-aligned replies only), internal invitations written straight into attendees' calendars through durable `sched_jobs`, scheduling inbox, notification mail with caps, free/busy within the organisation |
| Rooms | mailbox kind `resource` with a booking policy; bookings decided under a per-room lock, answered before the organiser's PUT returns |
| AI programs | MCP per mailbox at `https://<mail host>/mcp` (`internal/mail/mcpd` on `internal/mail/client`); app password as bearer or OAuth 2.1 with consent (own server in `internal/mail/oauth`); rights read / organise / send inside / send outside |
| Import/export | IMAP pull, mbox/eml/zip upload, zip export; bounded against hostile servers and files |
| Restore | one mailbox from a backup, via the normal import path, into a dated folder |

[^wiki-email] [^wiki-mail-arch] [^wiki-groupware]

The mail host is served by Caddy on 443 with the panel's certificate; account
and DAV paths go to the mail service's web socket (`-web`, `-web-group`),
everything else to the panel web app.[^wiki-groupware] [^wiki-config]

# Patterns worth knowing

* Late events: the panel records when it last changed a mailbox's password,
  display name, app-passwords switch or grants (one timestamp per field) and
  ignores older events from the mail service, so a stale event can never undo
  a newer admin change.[^commit-field-wins] [^commit-access-stays]
* One bad record never blocks the whole configuration push: the panel leaves
  out or trims what the mail service would reject.[^commit-push-continues]
* Settings a delegate makes (out-of-office, forwarding) stay private from the
  panel.[^commit-delegate-private]
* The panel writes DNS records only through the actor's own DNS connection:
  a mail domain's records (`SetUpMailRecords`) and, for admins, the mail
  host's SPF record (`SetUpMailHostSPF`) and address records
  (`PointMailHost`, the same path as pointing a site's domain here). Mail
  health sets `can_apply` on `mail_host_dns` and `mail_host_spf` when that is
  possible, so the web app and MCP offer it only then.[^wiki-mail-arch] [^issue-217]

* Scheduling writes into other mailboxes only through jobs that re-check the
  organisation at run time, and a copy is updated only when its ORGANIZER is
  the same organiser mailbox, so a known UID never reaches someone else's
  event.[^pr-225]
* The mailbox MCP and its OAuth server live in the mail service, not the
  panel: the mail service authenticates the mailbox itself and the panel
  never reaches mail content. Grants are bound to the mailbox's password hash
  and the domain owner's switches.[^pr-209] [^pr-211]
* `Mailbox.NoSignIn()` (shared mailboxes and resources), not `Shared()`, is
  the question for sign-in, grants and per-reader read state.[^pr-230]

Groupware phases G0–G5b and G7 are built (issue #84): sharing of calendars,
invitations, free/busy, scheduling between mailboxes, rooms, and MCP access
per mailbox.[^pr-208] [^pr-219] [^pr-228] Webmail (G6) is
next.[^wiki-groupware]

[^wiki-mail-arch]: wiki/E-Mail-Architecture.md
[^commit-mail-send]: Commit e94ea6c: feat(mail): let the panel hand its own messages to the mail server
[^wiki-email]: wiki/E-Mail.md
[^wiki-groupware]: wiki/Groupware-Architecture.md
[^wiki-config]: wiki/Configuration.md
[^commit-field-wins]: Commit dc65d8c: fix(email): admin changes win only over the same field
[^commit-access-stays]: Commit 12dc3af: fix(email): access the panel takes away stays away
[^commit-push-continues]: Commit d907abe: fix(email): one mailbox's data never stops the push for everyone
[^commit-delegate-private]: Commit 7cb6066: fix(email): keep out-of-office and forwarding set by a delegate private from the panel
[^issue-217]: Issue #217: Setting up e-mail without dead ends
[^pr-208]: PR #208: share calendars and address books (G4b)
[^pr-209]: PR #209: MCP access per mailbox (G7a)
[^pr-211]: PR #211: connect AI programs by address and send from them (G7b)
[^pr-219]: PR #219: free/busy and invitations to and from outside (G5a)
[^pr-225]: PR #225: scheduling between mailboxes of one organisation (G5b-1a)
[^pr-228]: PR #228: scheduling inbox, mail about invitations, answers to single dates (G5b-1b)
[^pr-230]: PR #230: rooms and equipment (G5b-2)
[^ownmail]: OwnMail repository
