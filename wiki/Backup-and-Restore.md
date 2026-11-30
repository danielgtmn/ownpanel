# Backup and Restore

## Create a backup

```sh
sudo ownpaneld backup -data /var/lib/ownpanel -out /root/ownpanel-$(date +%F).tar.gz
```

| Flag | Default | |
|---|---|---|
| `-data` | `./data` | data directory of the daemon |
| `-out` | required | archive to write; must not exist (the command never overwrites) |
| `-mail-data` | `/var/lib/ownpanel-mail` | data directory of the mail service; skipped if it does not exist |
| `-caddy-storage` | `/var/lib/ownpanel-caddy/storage` | Caddy's certificates; if it does not exist, `caddy` in the data directory |
| `-no-mail` | off | leave the stored mail out (it can be large; back it up separately) |
| `-no-app-data` | off | leave the data of the apps out |
| `-app-service` | `/run/ownpanel-apps/apps.sock` | the app service, which hands over the apps' data |

The archive is written with mode 0600. It can be made **while everything runs**: the database is copied with SQLite's `VACUUM INTO`, which gives a consistent snapshot. Run it as root so the certificates are readable. Run as root, it copies the database (and the mail data) as the user that owns it, so root leaves no files of its own in those directories.

### What it contains

| In the archive | What |
|---|---|
| `ownpanel.db` | a consistent copy of the database: users and password hashes, sessions, access token hashes, sites and domains, DNS connections (encrypted tokens), activity log. A `ownpanel.db.pre-ablage-*` copy left by the database conversion is not included |
| `secret.key` | the key that decrypts the stored DNS tokens and the keys of two-factor sign-in |
| `sites/` | all site versions and the `current` links |
| `caddy/` | Caddy's storage (`/var/lib/ownpanel-caddy/storage`): certificates and their private keys |
| `mail-tls/` | the mail server's certificate and its account at the certificate authority |
| `mail/` | the mail service's data: a consistent copy of its index (`mail.db`), every stored message, calendar entry and contact, its last configuration (with mailbox password hashes and DKIM keys) and an empty file `restored` |
| `app-data/` | the data of every app (what it keeps in `/data`, see [The data of apps](#the-data-of-apps)): `app-data/<site>/` with its files (`files/`), the format, the key of the data and its owners (format 1, see there). Databases are left out here |
| `databases/` | every [[database|Databases]] as its dump (see [Databases](#databases)) |

When apps are set up but the app service does not run, or the data of an app cannot be read, the archive is written without that data, the command says so and ends with an error (add `-no-app-data` to leave the apps' data out on purpose).

Not included: `setup-code` (only exists before the first admin), Caddy's home directory with its saved config (`/var/lib/ownpanel-caddy/home`; ownpaneld pushes the full config again on start), `/etc/ownpanel` (your flags in `ownpaneld.env`), the binaries and the systemd units. Keep a copy of your `ownpaneld.env` yourself.

### The backup contains secrets

With `secret.key` next to the database, anyone who has the archive can decrypt the stored DNS API tokens and the keys of GitHub connections (and so act as the panel's GitHub apps until they are deleted on GitHub or get a new key there), and can use the private keys of the certificates. Keep the archive as safe as the server itself, and do not store it unencrypted somewhere less protected.

## Restore

On a server installed with `install.sh` (see [[Installation|Installation]]). Stop the services, remove the old database files, unpack and fix the owners:

```sh
systemctl stop ownpaneld ownpanel-mail ownpanel-caddy
rm -f /var/lib/ownpanel/ownpanel.db /var/lib/ownpanel/ownpanel.db-wal /var/lib/ownpanel/ownpanel.db-shm
rm -f /var/lib/ownpanel-mail/mail.db /var/lib/ownpanel-mail/mail.db-wal /var/lib/ownpanel-mail/mail.db-shm
tar -xzf ownpanel-2026-01-31.tar.gz -C /var/lib/ownpanel --exclude 'mail/*' --exclude mail --exclude 'caddy/*' --exclude caddy
tar -xzf ownpanel-2026-01-31.tar.gz -C /var/lib/ownpanel-mail --strip-components 1 mail
mkdir -p /var/lib/ownpanel-caddy/storage
tar -xzf ownpanel-2026-01-31.tar.gz -C /var/lib/ownpanel-caddy/storage --strip-components 1 caddy
(cd /var/lib/ownpanel && chown -R ownpanel:ownpanel ownpanel.db secret.key $(ls -d sites mail-tls 2>/dev/null))
chown -R caddy:caddy /var/lib/ownpanel-caddy
chown -R ownpanel-mail:ownpanel-mail /var/lib/ownpanel-mail
systemctl start ownpanel-caddy ownpanel-mail ownpaneld
```

The leftover `-wal` and `-shm` files must go: SQLite would otherwise apply them to the restored database. A backup made by a version from before the database conversion (see [[Installation|Installation#updating]]) can be restored too: the panel converts it at its next start, after writing a copy `ownpanel.db.pre-ablage-<UTC time>` of it. Skip the mail lines for an archive made with `-no-mail`.

The file `restored` tells the mail service that its data is older than what mail programs may have seen: it renumbers every folder once, so mail programs load the folders again instead of showing messages that are not there any more. Calendar and contacts programs likewise sync everything again (every entry gets a new version). Mail that arrived after the backup is lost unless the sending servers deliver it again.

Notes:

- An archive made by a version from before the mail index used ablage restores the same way: the mail service converts its `mail.db` at the next start and leaves a copy of the unconverted file as `mail.db.pre-ablage-<UTC time>` next to it (delete it once the service runs).
- Unpacking over an existing `sites/` or Caddy's `storage` directory adds and overwrites files but does not delete files that are not in the archive. For a clean restore, move the old `/var/lib/ownpanel/sites` and `/var/lib/ownpanel-caddy/storage` away first.
- On a fresh server, run the installer first so users, units and directories exist, then restore, then restore your `ownpaneld.env` flags (`-server-ip` in particular if the address changed).
- Without `secret.key`, restored DNS connections cannot be used; add them again. People with two-factor sign-in cannot sign in either until an admin turns it off for them under **People** (an admin who has it on themselves needs a backup that includes the key).
- Check that the sites and the panel answer, and sign in with an existing account.
- A backup made with an older version can be restored into a newer one: the database is brought up to date when ownpaneld starts. The other direction is not supported.
- The data of the apps (`app-data/`) is not unpacked with the commands above; put it back app by app once the app runs, with `ownpaneld restore-app-data` (see [The data of apps](#the-data-of-apps)).
- Every update saves a backup first, in `/var/lib/ownpanel-update/backups/` (`/var/lib/ownpanel/backups/` before the version that moved it). Restore one of those the same way.

## Backup targets

`ownpaneld backup-target` backs the server up to a place off the server: S3 or S3-compatible object storage (AWS, Hetzner Object Storage, Backblaze B2, MinIO), an SFTP server such as a Hetzner Storage Box, or a local directory (a mounted disk). Backups there are encrypted and incremental: after the first run, only new and changed files are sent. A server is restored from a target with `ownpaneld restore` (see [below](#restore-from-a-backup-target)). To back up on a schedule, set the target up in the panel instead (see [Scheduled backups in the panel](#scheduled-backups-in-the-panel)).

```sh
sudo ownpaneld backup-target init  -data /var/lib/ownpanel   # once: set up the target, shows the recovery key
sudo ownpaneld backup-target run   -data /var/lib/ownpanel   # back up now
sudo ownpaneld backup-target list  -data /var/lib/ownpanel   # the backups on the target
sudo ownpaneld backup-target prune -data /var/lib/ownpanel   # remove old ones (7 daily, 4 weekly, 6 monthly)
sudo ownpaneld backup-target check -data /var/lib/ownpanel   # is every backup complete?
sudo ownpaneld backup-target forget -data /var/lib/ownpanel <id>  # remove one backup that cannot be read any more
```

A backup holds the same parts as `ownpaneld backup`: the database, `secret.key`, `sites/`, Caddy's storage, `mail-tls/`, the mail data and the data of the apps (`app-data`). Progress and a summary (files, new data, what was uploaded, how long it took) go to standard error, the id of the new backup to standard output; a failure ends with a non-zero exit code and leaves no half backup on the target.

### Settings

The target is described in `/etc/ownpanel/backup-target.json`. It holds credentials: it must belong to root and have mode 0600, or the command refuses it.

```sh
sudo install -m 0600 /dev/null /etc/ownpanel/backup-target.json
sudo nano /etc/ownpanel/backup-target.json
```

It is one JSON object; unknown fields are refused, so a typo does not go unnoticed.

| Field | Type | |
|---|---|---|
| `type` | all | `s3`, `sftp` or `local` |
| `endpoint` | s3 | base address of the service, see below; empty for Amazon S3. Must be `https://` (`http://` only on 127.0.0.1/localhost, for testing) |
| `region` | s3 | required: lower-case letters, digits and `-`, e.g. `eu-central-1`, `fsn1` |
| `bucket` | s3 | required; create it first |
| `prefix` | s3 | optional folder in the bucket, e.g. `server1`, so several servers can share one bucket |
| `path_style` | s3 | `true` puts the bucket into the path; needed for MinIO and bucket names with dots |
| `access_key_id`, `secret_access_key` | s3 | the access key |
| `addr` | sftp | `host:port` (port 22 if left out) |
| `user` | sftp | the SSH user |
| `password` | sftp | password, or: |
| `private_key_file` | sftp | an SSH private key (OpenSSH or PEM; mode 0600, owned by root), relative to `/etc/ownpanel` or absolute |
| `private_key_passphrase` | sftp | if the key is encrypted |
| `host_keys` | sftp | **required**: a list of the server's public keys, so nobody in between can pose as the server |
| `root` | sftp | optional directory on the server (must exist), relative to the login directory |
| `dir` | local | absolute path of an existing directory, writable by the user `ownpanel-backup` |

The settings file is always needed, but every field in it except `host_keys` and `private_key_file` can be overridden from the environment as `OWNPANEL_BACKUP_` plus the field name in capitals (for example `OWNPANEL_BACKUP_SECRET_ACCESS_KEY`). Values from the environment are taken without surrounding spaces, except the secrets (`secret_access_key`, `password`, `private_key_passphrase`), which are taken exactly as given. Use `-target <file>` for another settings file. Credentials never appear in the output, in logs or in error messages, and never on the command line (where other users could see them in `ps`).

#### Hetzner Storage Box (SFTP)

A Storage Box speaks SFTP on **port 23**. Turn on SSH support for it (or for a sub-account) in the Hetzner console, create a directory for the backups (for example with `sftp -P 23 u12345@u12345.your-storagebox.de` and `mkdir ownpanel`), then get its host key:

```sh
ssh-keyscan -p 23 u12345.your-storagebox.de 2>/dev/null
```

Check the output against the fingerprints Hetzner publishes for Storage Boxes (`ssh-keyscan -p 23 u12345.your-storagebox.de 2>/dev/null | ssh-keygen -lf -`) before you trust it. Put one or more of the lines into `host_keys`:

```json
{
  "type": "sftp",
  "addr": "u12345.your-storagebox.de:23",
  "user": "u12345",
  "password": "…",
  "host_keys": ["[u12345.your-storagebox.de]:23 ssh-ed25519 AAAAC3Nza…"],
  "root": "ownpanel"
}
```

With a key instead of the password: add its public half to the Storage Box (`.ssh/authorized_keys` there, or the console), store the private half as `/etc/ownpanel/backup-target-ssh-key` (root, 0600) and write `"private_key_file": "backup-target-ssh-key"`. A sub-account limited to the backup directory keeps the rest of the Storage Box out of reach.

#### S3 and S3-compatible storage

```json
{
  "type": "s3",
  "endpoint": "https://fsn1.your-objectstorage.com",
  "region": "fsn1",
  "bucket": "my-backups",
  "prefix": "server1",
  "access_key_id": "…",
  "secret_access_key": "…"
}
```

| Provider | `endpoint` | `region` |
|---|---|---|
| Amazon S3 | leave out | the bucket's region, e.g. `eu-central-1` |
| Hetzner Object Storage | `https://fsn1.your-objectstorage.com` (or `nbg1`, `hel1`) | `fsn1` (or `nbg1`, `hel1`) |
| Backblaze B2 | `https://s3.<region>.backblazeb2.com`, e.g. `https://s3.eu-central-003.backblazeb2.com` | `eu-central-003` |
| MinIO | its address, with `"path_style": true` | as set up, often `us-east-1` |

Give the key only what it needs: reading, writing, listing and deleting in that bucket (or prefix). Prune deletes, so object lock or versioning rules that forbid deleting make prune fail; a lifecycle rule that deletes old objects on its own breaks backups.

#### A local directory

```json
{"type": "local", "dir": "/mnt/backup/ownpanel"}
```

### The recovery key

`init` sets up the empty target and shows a **recovery key** once. Write it down and keep it somewhere other than this server (a password manager): together with the target settings it is all that is needed to restore on a new server, and without it nobody can read the backups, also not you. `init` refuses a target that is already set up.

So that later runs can open the target without asking, the server keeps the key in `/etc/ownpanel/backup-target.key` (root, 0600), sealed with the panel's `secret.key`; it is never stored readable. `init` writes that file before it sets up the target and removes it again only when nothing can have reached the target (it could not connect, or the target is set up already). After any other failure (the answer from the target is lost, the upload broke off, Ctrl-C) the target may be set up with that key: `init` keeps the file and shows the key anyway, and says that it is not known whether the target was set up. For a target set up elsewhere, give the key for one run in `OWNPANEL_BACKUP_RECOVERY_KEY`. To set up a new target, move the old key file away first.

### Clean-up and checks

`prune` keeps the newest backup of each of the last 7 days, 4 weeks and 6 months, and always the newest one; `-keep-last n`, `-keep-daily`, `-keep-weekly` and `-keep-monthly` change that, `-dry-run` only shows what would go. It then deletes every piece no remaining backup uses. `run` and `prune` also delete what uploads cut off by a crash left on a local or SFTP target more than a day ago. `check` reads every backup and checks that all their pieces are on the target; `-read-data` also downloads and decrypts every piece (slow, it reads the whole target).

If one backup cannot be read any more (damaged on the target), `prune` stops without deleting anything and names it. `forget <id>` removes just that backup; the next `prune` deletes the pieces no other backup uses.

`run` lists the files it had to leave out (one that could not be read or disappeared while it was read, a special file such as a socket or pipe) with the reason, the first few by name and the rest as a count; the rest of the backup is complete.

### Who does what

Run as root, like `ownpaneld backup`: the database is copied by a process running as `ownpanel`, the mail data by one running as `ownpanel-mail`, the sites and `mail-tls` as `ownpanel`, Caddy's storage as `caddy`; root never opens files in those directories itself. Encrypting and uploading happen in a process running as the user `ownpanel-backup` (created by the installer and by updates), which root hands the settings, the recovery key and the data to through a pipe: root itself never connects to the target. That process keeps a cache in `/var/lib/ownpanel-backup/cache` that saves hashing unchanged files again (`-cache ""` turns it off); it holds file names, sizes, times and inode numbers, no content, and a random id of this installation, so a backup can take over at once the lock a crashed run of this server left behind. Deleting the folder only makes the next run hash every file again.

| Flag | Default | |
|---|---|---|
| `-target` | `/etc/ownpanel/backup-target.json` | the settings |
| `-key-file` | `/etc/ownpanel/backup-target.key` | the sealed recovery key |
| `-data` | `./data` | data directory of the daemon |
| `-mail-data`, `-caddy-storage`, `-no-mail` | as for `ownpaneld backup` | `run` only |
| `-parts` | all | `run` only: what to back up, separated by commas: `panel` (the database and `secret.key`, always backed up), `sites` (with the data of the apps), `mail`, `certificates` (Caddy's storage and `mail-tls`). `-parts mail` backs up the panel and the mail |
| `-exclude-site` | | `run` only: leave this site's files (`sites/<name>/`) and, for an app, its data out; repeat it or separate names by commas |
| `-exclude-mailbox` | | `run` only: leave the messages, calendars and contacts of the mailbox with this storage id out; repeat it or separate ids by commas |
| `-cache` | `/var/lib/ownpanel-backup/cache` as root | |

### The format

The format of a target is fixed and described here, so that a backup can always be read again.

A backup target holds only encrypted data:

| Name | What |
|---|---|
| `config` | format version, a random id and the data key, encrypted with the **recovery key** |
| `objects/<2>/<64 hex>` | file contents, cut into pieces of at most 8 MiB, and the pages of the file lists; each encrypted on its own |
| `snapshots/<UTC time>-<id>` | one per backup: a short encrypted list of the parts (database, sites, mail, …) and the pages that list their files |
| `locks/<id>` | present while a backup or a clean-up writes to the target |

- **Recovery key.** A random key, shown once when a target is set up, as 11 groups of 5 letters and digits (with a check sum that catches typos; a mistyped 0, 1 or 8 is read as O, I or B). Without it, nobody can read the target, including you: keep it somewhere other than the server.
- **Encryption.** A random data key encrypts every piece, every page and every snapshot with AES-256-GCM; each blob is bound to its name, so a blob that was swapped or renamed does not open. The names of the pieces are keyed hashes of their content: the storage provider cannot tell whether a known file is stored.
- **Incremental.** A piece that is on the target already is not uploaded again. Messages and site versions never change, so each night only new ones are sent; the databases are sent whole. The list of files is stored in pages of a few hundred entries, cut so that unchanged stretches give the same pages: a night with a few new messages stores a few new pages, not the whole list again. A backup writes the pages as the files come and a restore or clean-up reads one page at a time, so even millions of files need little memory.
- **Local cache.** The server remembers which pieces each file was cut into, with its size, modification time, change time and inode number. A file whose values are all unchanged is still read, but not hashed again. The cache trusts these values: a file changed without any of them changing would be backed up with its old content. Changing a file always sets its change time, so in practice this only happens if the clock or the file system is tampered with. Files changed in the two seconds before a backup starts are not remembered.
- **Every file name.** Names are kept as the bytes the file system has, also names that are not valid UTF-8 (for example from a zip made on Windows), and paths up to 64 KiB long. A single name can be up to 255 bytes, a link target up to 4096 bytes, and a file up to about 1.7 TiB. Times are kept to the nanosecond between the years 1677 and 2262; a time outside is stored as the nearest of those ends.
- **What cannot be stored is reported, not fatal.** A file that cannot be read, disappears or changes size while it is read, a special file (socket, device, pipe) or a name beyond the limits above is left out of the snapshot and listed in the backup's result with the reason; everything else is saved. If a whole part cannot be read (for example the sites folder itself), the backup fails and writes no snapshot.
- **Safe to interrupt.** The list of files is written last, after checking that every piece it needs is on the target. A backup that stops leaves no snapshot, only pieces nobody uses; the next clean-up removes them.
- **Clean-up.** Old snapshots are removed by a retention rule (for example 7 daily, 4 weekly, 6 monthly), then every piece that no remaining snapshot uses. Only one backup or clean-up writes at a time. A lock left by a crashed run is taken over after it was not renewed for 30 minutes, judged by the storage's own clock. It is taken over at once only by the same installation of ownpanel, in the same boot of the server, under the same host name and in the same process namespace, when its process is gone; another server that happens to have the same name, or a second installation in a container on the same machine, waits the full 30 minutes. A snapshot that can no longer be read stops the clean-up (nothing is deleted then); once you know it is damaged for good, you can forget that one snapshot and the clean-up goes on.
- **Restore** can take a whole snapshot or only a part, such as one mailbox or one site version, and never overwrites existing files; folders that exist keep their permissions. A restore of a part that is not in the snapshot fails instead of restoring nothing. A snapshot that would place a file below a link is refused, so a restore never writes outside the part you chose.

### Restore from a backup target

Restores a whole server from a backup on a backup target. It needs only the target's settings and the recovery key: the old server and its `secret.key` may be gone.

1. Install ownpanel on the new server with `install.sh` (see [[Installation|Installation]]), so the users (`ownpanel-backup` among them), units and directories exist.
2. Write the target's settings to `/etc/ownpanel/backup-target.json` as described under [Settings](#settings) (root, mode 0600; with an SSH key, that file too). It is the same file the backups were made with; copy it from your notes or the old server.
3. Stop the services: `systemctl stop ownpaneld ownpanel-mail ownpanel-caddy`. The restore refuses to run while one of them runs.
4. List the backups and restore one; the command asks for the recovery key:

```sh
sudo ownpaneld restore -list
sudo ownpaneld restore -snapshot latest -move-aside
```

5. Start the services again: `systemctl start ownpanel-caddy ownpanel-mail ownpaneld`, restore your `ownpaneld.env` flags (`-server-ip` in particular if the address changed), and check that you can sign in, the sites answer and the mailboxes are there.
6. To go on backing up to the same target from the new server, copy `/etc/ownpanel/backup-target.key` from the old server if you still have it (it is sealed with `secret.key`, which the restore brought back), or give the recovery key to each `backup-target` run in `OWNPANEL_BACKUP_RECOVERY_KEY`. `backup-target init` refuses a target that is set up already.

| Flag | Default | |
|---|---|---|
| `-target` | `/etc/ownpanel/backup-target.json` | the settings, as for `backup-target`; `OWNPANEL_BACKUP_*` variables override them |
| `-list` | | show the backups (time in UTC, the server they came from, number of files, size, parts) and stop |
| `-snapshot` | | the backup to restore: its id from `-list`, or `latest` |
| `-recovery-key-file` | | read the recovery key from this file. Without it, the key comes from `OWNPANEL_BACKUP_RECOVERY_KEY`, else the command asks for it (it is not shown while you type), or reads the first line of its input when that is not a terminal. There is no flag for the key itself, so it does not end up in the shell history or the process list |
| `-move-aside` | off | rename data that is in the way instead of stopping (see below) |
| `-no-mail` | off | leave the stored mail out (it is not downloaded either) |
| `-data` | `/var/lib/ownpanel` | data directory of the daemon |
| `-mail-data` | `/var/lib/ownpanel-mail` | data directory of the mail service |
| `-caddy-storage` | `/var/lib/ownpanel-caddy/storage` | Caddy's certificates; if `/var/lib/ownpanel-caddy` does not exist, `caddy` in the data directory |

What it does:

- **Who does what.** As with a backup, root never connects to the target: downloading and decrypting happen in a process running as the user `ownpanel-backup`, which passes the backup on to root as one stream, first the list of files, then their content. Root only writes that stream below the data directories.
- **Never overwrites.** Before it writes anything, it checks from the list of files that none of what the backup holds exists yet: `ownpanel.db`, `secret.key`, `sites` and `mail-tls` in the data directory, the files and folders of Caddy's storage, and those of the mail data. A freshly installed server that ran once has its own database, key, certificates and mail index already, so the restore stops and names them. Remove them yourself, or add `-move-aside`: each one is then renamed to `<name>.before-restore-<UTC time>` next to where it was (a database together with its `-wal` and `-shm` files). Delete those copies once the restored server runs. Other files in these directories stay as they are.
- **Owners.** Run as root, everything restored belongs to the owner of the directory it goes into (`ownpanel`, `ownpanel-mail`, `caddy`); a directory that does not exist yet is created for that user (mode 0700). Modes and times come from the backup.
- **Stale journals.** `-wal`, `-shm` and `-journal` files of a database that is no longer there are removed, so SQLite does not apply them to the restored database.
- **Databases** (`databases`) are not restored here either; restore each one on its page once the panel and the app service run ([Databases](#databases)).
- **The data of the apps** (`app-data`) is not restored here: the apps need their app service and their place first. Once the panel runs and the apps are live again, restore each app's data on its page (see [The data of apps](#the-data-of-apps)); the command says so when the backup holds some.
- **Backups that hold only some parts** (a target that backs up only some, see [What is backed up](#what-is-backed-up)) restore what they hold; the parts they lack are not touched. A site left out of backups comes back without its files, a mailbox left out without its mail, calendars and contacts (the mail service drops what its index lists without a file).
- **Mail.** It leaves the empty file `restored` in the mail data, as the archive restore does: the mail service renumbers its folders at the next start, so mail programs load them again. Mail that arrived after the backup is lost unless the sending servers deliver it again.
- **Everything from the target is untrusted,** and so is what the `ownpanel-backup` process passes on. Every piece is checked against its encrypted name before it is passed on; root checks every entry again: files are written only below the directory they belong in, never below a link, only into folders the backup created before them, and only under names the list of files promised. Every link is followed as the file system will follow it, through the other links in the backup; one that leads outside its part (outside `sites`, say), through more than 40 links, or to something that was already there is refused, from the list before anything is written. Journals of a database (`-wal`, `-shm`, `-journal`) are never restored, and those next to a database the restore does not replace stay. A stream that ends before the list is complete is an error.
- If it stops in the middle (a lost connection, a full disk), what it wrote stays. Remove it (or move it aside again) and run the restore once more.

## Scheduled backups in the panel

Administrators set backup targets up in the panel (the API and the web page; agents can see the state, list backups and start one). The server then backs up to each target on its own, at the times set for it, and removes old backups by its retention rule. The backups are the same as those of `ownpaneld backup-target`: encrypted, incremental, in the format described above.

The **Backups** page (in the rail, administrators only) does all of it: choose a Hetzner Storage Box, another server you can sign in to, or cloud storage, fill in the settings (it shows where to find the Storage Box's fingerprint and the address and region of common providers) and test the connection before saving. After the first place is set up, the page shows the recovery key in groups of five, with copy and print; it only closes after you confirm you saved it, and until then it comes back when the page is opened again (after a reload, a lost answer, or for another administrator). When adding a place and in its settings, choose what goes there: sites, e-mail and certificates can each be ticked (the panel settings are always included, since nothing else can be brought back without them; certificates can be issued again, so they are the easiest to leave out). Each place then shows what it backs up, its schedule and how long backups are kept in words with a "Schedule and keeping" action next to them, the last good backup, and "back up now" with its progress: the parts as steps (done, now, waiting), the files and new data so far and, once a backup has worked, about how far it is compared with the files of that backup (and a warning when the request was not taken up for 15 minutes). The recent runs show the size, the size of each part, how long they took, how many sites and mailboxes were left out by choice, what went wrong in plain words and the files a backup had to leave out; the backups stored there are listed too. A hint links to the pages where single sites and mailboxes are left out, another to [restoring a whole server](#restore-from-a-backup-target). Saving the schedule says what was saved for which place. Removing a place keeps the backups at the provider.

- **Targets:** S3 or S3-compatible storage and SFTP servers, with the settings of the table above (a private key is pasted in, not given as a file). A local directory can only be used from the command line. Before a target is added the panel tests it: it writes, reads back and deletes a small object, which also checks the credentials and, for SFTP, the server's host key.
- **The recovery key** is made when the first target is set up and shown in the answer to adding it. Write it down and keep it somewhere other than the server: without it nobody can read the backups. Until an admin confirms it is kept safe, the panel shows it again (after a reload, or when the answer got lost; also on any page, once after an admin signs in); after that, never. Only an admin signed in with a password can fetch it again, and each time it is shown the activity log says so (`backup.recovery_key_shown`, without the key). Every target uses the same key. The panel keeps it only sealed with the server's `secret.key`.
- A target that already holds backups made with this server's recovery key (one that was removed from the panel and is added again) is taken as it is. One with backups made with another key is refused: choose another bucket or folder.
- **Schedule:** daily times in the server's time zone (default `03:00`; several are allowed, none means only when asked). A new target waits for its first time. A backup starts within about five minutes after its time.
- **Retention:** after each backup, old ones are removed: by default the newest of each of the last 7 days, 4 weeks and 6 months; also the newest *n* (`last`).
- **Back up now** starts a backup at once (the root-side worker picks it up within seconds).
- **Results:** every run is in the activity log (`backup.run`) and in the target's history (the newest 100), with the files it had to leave out (count and the first five by name). A problem is described in plain words (the address cannot be reached, the sign-in was refused, the host key does not match, the bucket or folder does not exist, no permission, the target is full, …); the technical error is only in the server log (`journalctl -u ownpaneld`, without credentials). When a backup fails, the administrators get a mail (at most one per target every 12 hours; a mail not sent yet waits in the database, so a restart of the panel does not lose it); when no backup worked for longer than the set number of days (default 3, 0 turns it off), they get one too, and again after as many days if it stays so. Mails go to every administrator with an e-mail address, from `no-reply@` the panel's domain (or a parent domain of it) when that is an active mail domain of this server, like password reset mails. When no mail can be sent, the activity log says so (`backup.alert_failed`, or in the `backup.overdue` entry).
- Removing a target from the panel keeps the backups on it.

### What is backed up

Each target has its own choice of parts (like its schedule and retention), so one place can get everything every night and another only the mail:

| Part | What |
|---|---|
| `panel` | the panel's database and `secret.key`; always backed up, it cannot be turned off |
| `sites` | the files of the sites (`sites/` in the data directory), the data of the apps (`app-data`) and the dumps of the databases (`databases`) |
| `mail` | the mail service's data: messages, calendars, contacts and its index |
| `certificates` | Caddy's certificate storage and the mail host's certificate (`mail-tls`) |

A new target backs up every part unless others are chosen; targets set up before this choice existed back up everything.

**Leaving a site or a mailbox out.** A single site or mailbox can be left out of every backup, for example one that is large and can be built again: on the site's settings (whoever may change them: its owner and administrators, not a read-only token nor one limited to other sites) and on the mailbox (whoever may manage it). A left-out site's files (`sites/<name>/`) and a left-out mailbox's messages, calendars and contacts are not read at all: they do not show among the files a backup had to leave out, but each run records how many sites and mailboxes it left out by choice. The site's or mailbox's settings stay in the panel's database, which is always backed up. For a left-out mailbox, the mail service's index (part of `mail`) still holds its folder names and, for each message and calendar entry, its marks, dates and times, but not the messages themselves; mail it is still sending and mail being imported into it are backed up with the rest of `mail`. Backups made before keep what they hold. Every change is in the activity log (`site.backup_excluded`, `mailbox.backup_excluded`, on or off). Getting a version of a left-out site back from a backup, or restoring a left-out mailbox, says plainly that it is left out of backups when the backup does not hold it.

**Progress.** While a backup runs, the target shows the part being backed up, the parts done, and the files, bytes, new bytes and bytes sent so far (updated at most every two seconds), next to the number of files of the last backup that worked. Each run in the history has the size of each part (files, bytes, new bytes).

### How the panel hands the work over

The panel runs without root and never backs up itself. Like updates, it leaves files for a root-side worker, `ownpanel-backup.service`, in `/var/lib/ownpanel-backup-worker/requests` (root:ownpanel, mode 1770):

| File | Written by | What |
|---|---|---|
| `job` | the panel, mode 0600 | the targets with their settings and credentials, the schedules, the retention rules, the parts they back up, the names of the sites and the storage ids of the mailboxes left out of backups, and the recovery key, **sealed** with the panel's `secret.key`; written again on every change and when the panel starts; at most 1 MiB, and a change that would make it larger is refused before it is saved |
| `request.json` | the panel | "back up now": exactly `{"id":"<32 hex>","target":"<id>"}` |
| `status.json` | the worker, mode 0640 | the backup under way with its progress (written at most every two seconds) and the results of the last 50 runs with the size of each part, which the panel takes into its database |

`ownpanel-backup.timer` starts the worker every five minutes and `ownpanel-backup.path` when a request appears. The worker (`ownpaneld backup-worker`) first renames `request.json` into its own directory (so it cannot be swapped afterwards) and accepts only a small regular file of the panel's user in exactly that form. It reads `job` and `secret.key` through a process running as the panel's user, so root never opens a file in a place the panel controls, and only uses the job after it opened with the key (it was written by the panel, unchanged) and every value passed the same checks as the settings file (unknown fields are refused). Credentials and the recovery key are never on disk in the clear and never in a file anyone else can read. Then it works like `ownpaneld backup-target run` and `prune`: the parts are read by processes running as their owners, and only a process running as `ownpanel-backup` talks to the target. Its own state (when each target was last due, the results) is in `/var/lib/ownpanel-backup-worker/state` (root, 0700).

The progress comes from the process that talks to the target, so the worker checks every line of it before it writes it to `status.json` (known fields only, a part it sent, no negative or absurd numbers; anything else is ignored), and so does the panel when it reads `status.json`: a progress or part sizes that do not make sense are left out. The names of left-out sites and storage ids are checked in the job like everything else (a site name, 32 hex digits) and passed to the processes that read the sites and the mail, which check them again.

Testing a target, setting it up and listing its backups happen in the panel itself, through the same process the worker uses, running as the panel's user.

### Restoring a site version from the panel

Whoever may publish to a site can get back a version of it that is no longer on the server but still in a backup (see [[Sites and Publishing|Sites-and-Publishing#getting-an-older-version-back-from-a-backup]]). It is added as a new version that is not live; nothing on the server is overwritten.

It goes the way listing backups does, never through root: the panel starts the same process that talks to the target (`ownpaneld backup-target-child`), as its own user, with the target's settings and the recovery key on a pipe. To find versions it reads the lists of files of every backup (only the part `sites/<site>/releases/`); to restore one, it writes the version's files as a tar stream to a second pipe. The panel trusts nothing that comes back: ids are checked, and the stream is unpacked like an uploaded archive (only files and folders, names inside the version, the size and file limits of a release) before the version is put in place. A restore runs for at most an hour. It is recorded in the activity log (`site.restore-version`).

### The data of apps

Every app has a folder of its own that it finds at `/data` and that outlives its versions (see [[Sites and Publishing|Sites-and-Publishing#data-of-an-app]]). It is backed up with the sites, by `ownpaneld backup` and to backup targets that back up sites; a site left out of backups leaves its app's data out too.

- **How it is read.** The data belongs to the app, which runs code nobody reviewed. The app service reads it inside the app user's namespace (never as root), without following any link the app placed: links are kept as links, pipes, sockets and devices are left out (and listed as left out on a target), a file that changes while it is read is left out. Root and the panel only pass the stream on, after checking every entry. It is copied while the app runs, like any file backup: an app that keeps a database there should use one that survives that (SQLite in WAL mode, for example) or write a dump there regularly.
- **The format (version 1).** For each app, in this order (the order a backup target keeps paths in): `app-data/<site>/files/…` the files as they are (folders, files, links, with their modes and times); `app-data/<site>/format-1`, an empty file naming the version; `app-data/<site>/incomplete`, only when something was left out as a whole (what, in the record `OWNPANEL.incomplete`); `app-data/<site>/key-<key>`, an empty file naming whose data it is (the site's app settings, so data of an earlier site of the same name is never restored into a new one); and `app-data/<site>/owners` last: one line `<user id> <group id> <path>` for every entry that does not belong to the app's root, ids as the app sees them (0 to 65535), the path below `files/` with a backslash written `\\` and a line break `\n`. Backup targets do not keep owners; this file does, so the data can be restored on another server, where the app has other ids. The owners file marks a complete copy: if the copy of an app broke off, it is listed as left out, and that copy is never offered for a restore.
- **What is left out.** Nothing the app puts into its folder can make a backup fail or grow beyond the app's limit (and a quarter): pipes, sockets and devices, sparse files (they would be copied with every hole), further names of a hard-linked file (only the first is copied), folders with more than a million names, files beyond the size of the copy and entries beyond twice the app's file limit are left out and listed (one by one up to 10,000, then counted in `incomplete`). Every name read counts against that budget (and all names together against 256 MB), copied or not: a folder whose names no longer fit ends the copy there, marked in `incomplete`, so the copy's memory stays bounded too; owners beyond 64 MB of the owners file are not kept (counted too). An app whose data cannot be read at all, or whose copy breaks off, is named, and the other apps are backed up all the same.
- **From the panel.** On the app's page, **Stored data → Restore from a backup** lists the backups of every target that hold this site's data (they name the key of the site, and were made after it was created: in the panel, a new site with the name of a deleted one never gets the deleted one's data) and restores the one you choose. Whoever may change the site can do it (its owner and administrators; not a read-only token). The data is written next to the current data first (so it must fit within the app's limit next to it), then the app's versions stop for a moment, the folders are swapped and the versions start again: everything the app saved since the backup is gone. The activity log says so (`site.app-data-restored`, or `site.app-data-restore-failed`); changing the limit is `site.app-data-limit`. A site owner who is not an administrator sees why a restore failed in plain words; the server's log has the detail.
- **From an archive.** `sudo ownpaneld restore-app-data -archive ownpanel-2026-01-31.tar.gz -app <site>` puts an app's data back from an archive of `ownpaneld backup`, the same way; `-from <other site>` takes the data of another app in the archive (after renaming a site). It is a tool for root and does not check whose data it is: data of a deleted site with the same name is restored too; it then warns that the data belongs to an earlier site.
- After a whole-server restore, make each app's live version run (the panel does it by itself once the app service runs), then restore its data as above.

### Databases

Every backup with the sites holds each [[database|Databases]] as its **dump**, made by the app service with the engine's own export command while the database runs (`pg_dumpall --clean --if-exists --no-role-passwords` for PostgreSQL), never as a copy of its files. The dump holds no passwords: restoring it keeps the database's current password (roles an app made itself come back without one). A database whose dump fails or breaks off is named in the warnings (one that broke off gets no size entry and is never restored); the rest of the backup is written.

- **The format (version 1).** The part `databases` holds, in this order: `databases/<name>/dump/00000000`, `…/00000001`, … the dump in pieces of at most 8 MB, in order; `databases/<name>/engine-<engine>`, an empty file naming the engine (`postgres`); `databases/<name>/format-1`, an empty file naming the version; `databases/<name>/key-<key>`, an empty file naming whose database it is (a new database with the name of a deleted one has another key); and `databases/<name>/size-<bytes>` last, an empty file written only when the dump ended without an error, naming its size. A dump without its size entry, with pieces out of order or whose pieces do not add up to the size is never restored.
- **From the panel.** On the database's page, **Backups → Restore from a backup** lists the backups of every target that hold a complete dump of this database (its key, its engine, made after it was added) and restores the one you choose: the apps linked to it stop, the dump is read into the database, the database's current password is set again (also after a restore that failed halfway), and the apps start again. If the password cannot be set again, the answer says so: the linked apps may not be able to connect until you make a new password. A new password cannot be made while a restore runs. Whoever may change the database can do it. The activity log says so (`database.restored`, or `database.restore-failed`).
- An archive of `ownpaneld backup` holds the same part; restoring a database from an archive is not offered yet.

### Restore one mailbox

On a mailbox's row (**Mail** → the domain → **Restore from backup**), choose a backup and a name for a new folder (default `Restored <today's date>`). The mail the mailbox had in that backup is put back below the new folder, with its folders (`Restored 2026-11-28/INBOX`, `Restored 2026-11-28/Projects/…`), read and other marks and received dates. Nothing in the mailbox is overwritten or deleted; restoring the same backup into the same folder again adds nothing. Messages that were marked as deleted in the backup are left out. The restore runs in the background with its progress on the mailbox's row, and ends with an entry in the activity log (`mail.mailbox.restored`, or `mail.mailbox.restore-failed`/`-cancelled`).

- **Who:** whoever may import mail into the mailbox: administrators and the owner of the mail domain, signed in or with an unrestricted write token. Others get "not found". Agents can do it too (`restore_mailbox`).
- **Which backups:** those of every target that hold mail and were made after the mailbox was created (a mailbox's mail is kept under an id that is never used again, so older backups cannot hold it).
- **How it gets there:** the panel runs the same process as for listing backups, as its own user. It fetches the mailbox's messages and the backup's mail index, reads the index of only this mailbox (read-only, every name and mark checked, at most 5 million messages and 10,000 folders), and writes a file in the form of **Download all mail** into the panel's temporary folder (`/var/lib/ownpanel/tmp`). The panel then hands that file to the mail service through its import of uploaded files, which puts the mail into the mailbox like any import (quota, message size limit, free space). The panel never writes into the mail service's data. Messages larger than 256 MB are left out, the work stops before less than 1 GB is free on the disk, and a mailbox whose mail packs to more than 20 GB cannot be restored this way.
- Messages that arrived after the backup's copy of the index was taken go to `INBOX (2)` below the new folder, without marks.
- A folder whose name is taken below the new folder gets `(2)`, `(3)`, … added; one whose name would be longer than 255 bytes there is shortened (and goes right below the new folder if its parents already fill the name). The restore says how many folders got another name. The new folder's own name may be at most 100 characters and 200 bytes, so the backup's folders have room below it.
- Only folders below the new folder are imported: no name in the restored mail leads into the mailbox's other folders.
- The work stops as soon as the fetched mail passes 20 GB, and free space is checked while the index is fetched and while the file for the mail service is written, not only while messages are fetched. The backup's index is read only from plain tables, with each value at most 1 MB and for at most ten minutes; otherwise the messages go into one folder without marks.
- The list of backups on the restore dialog is kept for 30 seconds per mailbox, and only one is made at a time, as making it reads every backup target.
- A restore lives in the panel's memory: after a restart of the panel it is gone from the page, but an import that had started goes on and shows under the mailbox's imports.
