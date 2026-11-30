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
  under **People** (**Set new password**). Without another administrator,
  root sets one on the server with `ownpaneld set-password`; see
  [[Users and Access|Users-and-Access#forgot-password]].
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
  leftover mail domains (and organisations) pass to the administrator who
  deletes them, so nothing is lost.
- **Old command-line flags keep working.** They are accepted and ignored
  (with a warning in the log), so old service arguments and scripts do not
  stop: `-mail-admin`, `-mail-web`, `-mail-host` (`serve`); `-mail-data`,
  `-no-mail` (`backup`, `restore`); `-mail-data`, `-no-mail`,
  `-exclude-mailbox` (`backup-target run`); `-mail-data` (`backup-worker`).
  The update removes the `serve` flags from `OWNPANELD_ARGS` in
  `/etc/ownpanel/ownpaneld.env`.
- **Old backups still restore.** They contain a `mail` and a `mail-tls`
  part, which are left out: the restore brings back the panel (database and
  `secret.key`), the sites and the certificates, and the data of apps and
  the databases come back app by app on their pages, as with any backup. New
  backups have no mail part.
- **A downgrade** to a version with e-mail (an update to an older release,
  or a rollback) brings the mail service back as that version installs it.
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
- keep a backup that contains the `mail` part. Scheduled backups and `backup-target prune` remove old backups (by default 7 daily, 4 weekly and 6 monthly are kept), so after about six months no backup with mail is left. To keep one, raise the retention of that target before it runs out, or copy a backup elsewhere (restore it into a separate folder, or write an archive with `ownpaneld backup` from a version with e-mail) — or move the mail to OwnMail first.;
- set up OwnMail (see its [README](https://github.com/danielgtmn/ownmail))
  and change your domains' MX, SPF and DKIM records to what OwnMail shows.

If OwnMail does not run on this server, you can close the mail ports
25, 465, 587, 993 and 4190 in the firewall.
