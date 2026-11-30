---
type: Decision
title: E-mail moved to OwnMail
description: The mail service left ownpanel for its own project, OwnMail; the panel no longer sends mail itself, and updates stop the old mail service but keep its data.
tags: [decision, mail, ownmail, upgrade]
generated: { by: claude-code/claude-opus-5-5, at: 2026-11-30T23:45:00Z }
sources:
  - id: ownmail
    resource: https://github.com/danielgtmn/ownmail
    title: OwnMail repository
  - id: wiki-email
    resource: https://github.com/danielgtmn/ownpanel/blob/main/wiki/E-Mail.md
    title: wiki/E-Mail.md, "Upgrading from a version with e-mail"
  - id: wiki-backup
    resource: https://github.com/danielgtmn/ownpanel/blob/main/wiki/Backup-and-Restore.md
    title: wiki/Backup-and-Restore.md
  - id: wiki-users
    resource: https://github.com/danielgtmn/ownpanel/blob/main/wiki/Users-and-Access.md
    title: wiki/Users-and-Access.md
  - id: repos-go
    resource: https://github.com/danielgtmn/ownpanel/blob/main/internal/store/repos.go
    title: internal/store/repos.go
---

# Decision

ownpanel is a hosting panel for sites, DNS, redirects, apps, databases,
users, access tokens, the GitHub connection and backups. E-mail (receiving,
sending, mailboxes, aliases, filters, calendars and contacts) is its own
project, [OwnMail](https://github.com/danielgtmn/ownmail), which runs
standalone with its own sign-in and administration, as a Docker image
(`ghcr.io/danielgtmn/ownmail`), a systemd unit or on Coolify, and tells the
person which DNS records to enter.[^ownmail] The PR that made the move is
`feat!: e-mail moved to OwnMail`.

Removed from ownpanel: `ownpaneld mail` and `ownpanel-mail.service`, mail
domains, mailboxes, aliases, app passwords, mail rules and filters, import
and export, mailbox restore, mail health, the setup for mail programs, the
mail host in Caddy, organisations, mailbox sharing and resources, all
`/api/mail*` routes and the MCP mail tools, the settings `mail_host`,
`postmaster_address`, `mail_blocklists`, `mail_blocklists_default`,
`mail_junk_score` and `mail_greylisting`, the backup part `mail`, leaving
mailboxes out of backups and a run's `excluded_mailboxes`.[^wiki-email]
Backups now cover the panel, sites, databases and app data.[^wiki-backup]
The network check `internal/gitsource` uses moved from
`internal/mail/netcheck` to its own package `internal/netcheck`.

# Why

* **Separation of concerns.** A hosting panel and a mail server have
  different jobs and a different security surface: a mail server is exposed
  on its own ports (25, 465, 587, 993, 4190), handles untrusted mail all day
  and keeps everyone's messages. Keeping them apart keeps a flaw in one from
  reaching the other.
* **Own deployment.** Mail is useful without the panel: OwnMail runs in
  Docker, on Coolify or on a server that has no ownpanel at all.[^ownmail]
* **Own release cycle.** Mail fixes and features no longer wait for, or
  ride along with, panel releases.
* **Smaller panel.** The `ownpaneld` binary, its dependencies, its settings
  and its attack surface shrink by a whole server.

# Mail the panel sent

The panel used to send its own mail through the mail service: password
resets and alerts about failed or overdue backups. That is dropped rather
than replaced by an SMTP relay setting, because the panel would otherwise
need its own mail sending, secrets and settings for a feature that only
existed as a side effect of hosting mail. An optional SMTP relay (for example
through OwnMail) can be added later as a feature of its own.

* Password reset by e-mail is gone (`POST /api/password-reset` and
  `/confirm`, the status field `password_reset`); an admin sets a new
  password under Users.[^wiki-users]
* A failed or overdue backup still shows on the backups page and in the
  activity log. A target's `alert_after_days` now only means the number of
  days without a working backup after which the target counts as
  overdue.[^wiki-backup]
* A person's own e-mail address stays: it is the account's contact and the
  ACME contact for certificates.

# Upgrading

* The deprecated flags `-mail-admin`, `-mail-web`, `-mail-host` (`serve`)
  and `-mail-data`, `-no-mail` (`backup`) are still accepted and ignored, so
  old service arguments keep working; an update removes them from the units.
* An update stops and disables `ownpanel-mail.service` and removes its unit,
  but leaves `/var/lib/ownpanel-mail` (all stored mail) and the
  `ownpanel-mail` user in place, and prints a notice.[^wiki-email]
* The panel database keeps the old mail rows (domains, mailboxes, aliases,
  DKIM keys). The panel starts with them and no longer uses them; the store
  declares only the minimal `mail_domains` row it needs so that deleting a
  user who owned mail domains hands those domains to the admin who deletes
  the user, so nothing is lost.[^repos-go] See
  [ablage store](/subsystems/store-ablage.md).
* Old backups still contain the `mail` part; the new panel restores the
  other parts and ignores it.[^wiki-backup]
* There is no tool yet to move mail into OwnMail. Until it is moved, keep
  `/var/lib/ownpanel-mail` and the old backups. The mail ports can be closed
  unless OwnMail runs on the same server.[^wiki-email]
* Installs that are not updated keep e-mail as it was.

# Consequences

* [Mail service and groupware](/subsystems/mail-service.md) and
  [Own Sieve interpreter](/decisions/own-sieve-interpreter.md) are
  deprecated.
* DNS templates for outside mail providers (Google Workspace, Microsoft 365,
  Fastmail) stay; the panel just no longer offers mail on the server itself.
  See [Domains and DNS](/concepts/domains-and-dns.md).

[^ownmail]: OwnMail repository
[^wiki-email]: wiki/E-Mail.md, "Upgrading from a version with e-mail"
[^wiki-backup]: wiki/Backup-and-Restore.md
[^wiki-users]: wiki/Users-and-Access.md
[^repos-go]: internal/store/repos.go
