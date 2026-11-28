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

The archive is written with mode 0600. It can be made **while everything runs**: the database is copied with SQLite's `VACUUM INTO`, which gives a consistent snapshot. Run it as root so the certificates are readable. Run as root, it copies the database (and the mail data) as the user that owns it, so root leaves no files of its own in those directories.

### What it contains

| In the archive | What |
|---|---|
| `ownpanel.db` | a consistent copy of the database: users and password hashes, sessions, access token hashes, sites and domains, DNS connections (encrypted tokens), activity log. A `ownpanel.db.pre-ablage-*` copy left by the database conversion is not included |
| `secret.key` | the key that decrypts the stored DNS tokens |
| `sites/` | all site versions and the `current` links |
| `caddy/` | Caddy's storage (`/var/lib/ownpanel-caddy/storage`): certificates and their private keys |
| `mail-tls/` | the mail server's certificate and its account at the certificate authority |
| `mail/` | the mail service's data: a consistent copy of its index (`mail.db`), every stored message, calendar entry and contact, its last configuration (with mailbox password hashes and DKIM keys) and an empty file `restored` |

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
- Without `secret.key`, restored DNS connections cannot be used; add them again.
- Check that the sites and the panel answer, and sign in with an existing account.
- A backup made with an older version can be restored into a newer one: the database is brought up to date when ownpaneld starts. The other direction is not supported.
- Every update saves a backup first, in `/var/lib/ownpanel-update/backups/` (`/var/lib/ownpanel/backups/` before the version that moved it). Restore one of those the same way.

## Offsite backups (in progress)

Backups to S3, S3-compatible storage or an SFTP server (such as a Hetzner Storage Box) are being built (see issue #158); there is no command or page for them yet. The format they use is fixed already and is described here, so that a backup can always be read again.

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
