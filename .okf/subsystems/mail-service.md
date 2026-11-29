---
type: Subsystem
title: Mail service and groupware
description: ownpanel's own mail server (ownpaneld mail) for receiving, sending, filtering and sharing mail plus calendars and contacts, configured by the panel over an admin socket.
resource: https://github.com/danielgtmn/ownpanel/tree/main/internal/mail
tags: [mail, groupware, caldav, sieve]
generated: { by: claude-code/claude-opus-5-5, at: 2026-11-29T20:30:00Z }
sources:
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
  - id: issue-217
    resource: https://github.com/danielgtmn/ownpanel/issues/217
    title: "Issue #217: Setting up e-mail without dead ends"
---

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
| Calendars, contacts | CalDAV/CardDAV with sync-collection at `https://<mail host>/dav/`, per-organisation directory, `/.well-known` discovery |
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

Groupware is planned in phases G0–G6 (issue #84); shared mailboxes, filters
and calendars/contacts are done; invitations, free/busy and rooms are later.[^wiki-groupware]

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
