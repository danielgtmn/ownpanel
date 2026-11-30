# E-Mail

ownpanel does not host e-mail. Mail moved to its own project,
**[OwnMail](https://github.com/danielgtmn/ownmail)**, which runs on its own:
it has its own sign-in and administration, comes as a Docker image
(`ghcr.io/danielgtmn/ownmail`), as a systemd service or on Coolify, and tells
you which DNS records to enter for your domains. It can run on the same
server as ownpanel or on another one.

ownpanel stays a hosting panel: sites, DNS, redirects, apps, databases,
users, access tokens, GitHub and backups. You can still manage a domain's
mail records under [[DNS|DNS]] (MX, SPF, DKIM and the templates for outside
mail providers), whoever runs the mail.

Your account's e-mail address stays: you can sign in with it, and the panel
uses the certificate e-mail address for notices from the certificate
authority. The panel itself sends no mail:

- **No password reset by e-mail.** An administrator sets a new password
  under **People** (**Set new password**); see [[Users and Access|Users-and-Access]].
- **No backup mails.** A failed or overdue backup shows on the **Backups**
  page and in the activity log; see [[Backup and Restore|Backup-and-Restore]].

## Upgrading from a version with e-mail

Versions before this change had their own mail server (`ownpanel-mail`).
They keep e-mail until you update. What the update does:

- **The mail service stops.** The update stops and disables
  `ownpanel-mail.service` and removes its unit. It prints a notice. From then
  on no mail is received or sent by this server.
- **Your mail stays on disk.** `/var/lib/ownpanel-mail` (all stored mail) the
  `ownpanel-mail` user and the `ownpanel-mail-web` group are left in place. Only `install.sh --uninstall
  --purge` deletes them.
- **The mail settings stay in the panel's database** (mail domains,
  mailboxes, aliases, DKIM keys). The panel starts with them and no longer
  uses them. A person who owned mail domains can still be deleted: their
  leftover mail domains pass to the administrator who deletes them, so
  nothing is lost.
- **Old command-line flags keep working.** `-mail-admin`, `-mail-web` and
  `-mail-host` (`serve`) and `-mail-data` and `-no-mail` (`backup`) are
  accepted and ignored, so old service arguments do not stop the panel; the
  update removes them from the service's arguments.
- **Old backups still restore.** They contain a `mail` part; the new panel
  restores the other parts (panel, sites, databases, app data) and ignores
  it. New backups have no mail part.
- **Settings and routes are gone:** the mail pages, the mail settings
  (`mail_host`, `postmaster_address`, the blocklists, the junk score,
  greylisting), all `/api/mail…` routes and the MCP mail tools, password
  reset by e-mail (`/api/password-reset`), and leaving mailboxes out of
  backups (`excluded_mailboxes`). `alert_after_days` of a backup target now
  only decides after how many days without a working backup the target
  counts as overdue.

### Moving your mail to OwnMail

There is **no import tool yet** to move mailboxes, aliases and stored mail
from an old ownpanel into OwnMail. Until there is, or until you have moved
your mail by hand (for example with a mail program that copies folders
between two IMAP accounts):

- keep `/var/lib/ownpanel-mail` and do not purge it;
- keep the old backups that contain the `mail` part;
- set up OwnMail (see its [README](https://github.com/danielgtmn/ownmail))
  and change your domains' MX, SPF and DKIM records to what OwnMail shows.

If OwnMail does not run on this server, you can close the mail ports
25, 465, 587, 993 and 4190 in the firewall.
