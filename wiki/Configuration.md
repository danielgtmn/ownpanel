# Configuration

ownpaneld has these commands:

```
ownpaneld [serve] [flags]                    run the daemon
ownpaneld backup -data <dir> -out <file>     write a backup archive
ownpaneld restore -snapshot <id|latest>      restore a server from a backup target (-list shows the backups)
ownpaneld mail [flags]                       run the mail service
ownpaneld build-worker [flags]               run the build service
ownpaneld app-service [flags]                run the app service
ownpaneld version                            print the version
```

`serve` is the default: if the first argument starts with `-` (or there is none), the daemon runs. Any other unknown command is an error. Flags use Go's syntax: `-name value` or `-name=value`.

On a server installed with `install.sh`, flags live in `/etc/ownpanel/ownpaneld.env` (see [[Installation|Installation]]).

## `ownpaneld serve`

| Flag | Default | Meaning |
|---|---|---|
| `-listen` | `127.0.0.1:8600` | Address of the panel: web interface, API and MCP, plain HTTP. |
| `-data` | `./data` | Directory for the database, site files and certificates. Made absolute at start. |
| `-caddy-storage` | `caddy` in `-data` | Where the generated Caddy config tells Caddy to keep certificates and keys. The server install uses `/var/lib/ownpanel-caddy/storage` (set in `ownpaneld.service`). |
| `-update-dir` | `update` in `-data` | Where the panel leaves update requests for the root-side updater and reads its status. The server install uses `/var/lib/ownpanel-update/requests` (set in `ownpaneld.service`). |
| `-caddy-admin` | `http://127.0.0.1:2019` | Caddy's admin API: `http://host:port` or `unix:///absolute/path.sock`. The socket path must be absolute. The installer and `scripts/dev.sh` use a Unix socket. |
| `-tls` | `acme` | Certificates: `acme` (public certificates), `internal` (Caddy's own CA, self-signed, for testing) or `off` (plain HTTP only, no automatic HTTPS). |
| `-http-port` | `80` | Port for HTTP. With `-tls off` the sites are served on this port. |
| `-https-port` | `443` | Port for HTTPS. |
| `-acme-email` | empty | Contact address given to the certificate authority. Optional; only used with `-tls acme`. Overrides the panel settings (see below). |
| `-panel-domain` | empty | Serve the panel itself through Caddy on this domain, with a certificate like any site. The domain cannot also be used by a site. Also makes `/mcp` reachable on that domain and builds upload links on it. Overrides the panel settings (see below). |
| `-mail-admin` | empty | Admin socket of the mail service (`ownpaneld mail`) as `unix:///absolute/path.sock`; the installer passes `unix:///run/ownpanel-mail/admin.sock`. Empty: no mail service; mail domains and mailboxes are only stored. See [[E-Mail architecture|E-Mail-Architecture]]. |
| `-mail-web` | empty | Web socket of the mail service (`ownpaneld mail -web`) as `unix:///absolute/path.sock`; the installer passes `unix:///run/ownpanel-mail-web/web.sock`. With it, and a mail server name different from the panel domain, Caddy serves the mail server name over HTTPS for mailbox users (their sign-in page). Empty: no such site. See [[Groupware architecture|Groupware-Architecture]]. |
| `-app-service` | empty | Socket of the app service (`ownpaneld app-service`) as `unix:///absolute/path.sock`; the installer passes `unix:///run/ownpanel-apps/apps.sock`. The panel asks it whether this server can run apps. Empty: apps are reported as not set up. |
| `-build-worker` | empty | Socket of the build service (`ownpaneld build-worker`) as `unix:///absolute/path.sock`; the installer passes `unix:///run/ownpanel-build/worker.sock`. The panel asks it whether this server can build sites. Empty: builds are reported as not set up. |
| `-mail-host` | empty | Name of the mail server (MX target, what mail programs connect to), e.g. `mail.example.com`. It cannot be a site, redirect or mail domain; it may be the panel domain. Overrides the panel settings (see below). |
| `-reconcile-interval` | `30s` | How often the web server is re-synced in the background (a Go duration such as `30s` or `1m`). |
| `-releases-api` | `https://api.github.com` | Where the panel looks for new releases ([[Installation|Installation#updating]]). Only change it for testing. |
| `-github-url` | `https://github.com` | The GitHub that accounts are connected to ([[GitHub|GitHub]]); the API address follows from it (`api.github.com`, otherwise `<url>/api/v3`). Must be https, or http on a loopback address. Only change it for testing. |
| `-server-ip` | none | Public IPv4/IPv6 address of this server that domains should point at. Repeat the flag or separate values with commas. Must be a public address unless `-tls` is `internal` or `off`. Overrides the panel settings (see below). Without addresses (here or in the settings) the domain status and "point to this server" are unavailable. |

`-listen` with a wildcard host (`:8600`, `0.0.0.0:8600`) is reached by Caddy through `127.0.0.1`. The daemon does not terminate TLS itself; Caddy serves the panel over HTTPS on the panel domain and, during setup, on the server's addresses (see [[Security|Security]]).

## Panel settings

The panel domain, the server's public addresses and the certificate e-mail are normally entered in the panel: in the first-run wizard right after the first admin is created, and later by admins under the panel settings (`GET`/`PUT /api/settings`). They are stored in the database (`settings` table) and applied at once, without a restart.

**Settings** in the panel has a side list of sub-pages for administrators, each with its own address: **Server and addresses** (`#/settings`: server addresses, panel address, certificate notices), **Connected services** (`#/settings/services`: DNS accounts and GitHub), **E-mail** (`#/settings/mail`), **Sites** (`#/settings/sites`: previews, building sites, running apps) and **Updates** (`#/settings/updates`). On narrow screens the list is a row above the page. Older links that only carry a query (`#/settings?mail=1`, `?connect=1`, GitHub sending you back with `?github=…`) open the matching sub-page. Members see one page with their connected accounts.

The mail server's name (`mail_host`) and the postmaster address (receives `postmaster@` and `abuse@` of the mail server and of domains without mailboxes) are panel settings too, changed by admins only. The certificate for the mail server is kept in `<data>/mail-tls`: with `-tls acme` from the public CA (the challenge comes in through Caddy on port 80, once the name points at this server), otherwise self-signed.

The **domain for previews** (`preview_domain`) is a panel setting too, for admins only (Settings → Sites → Preview addresses). Every kept version of a site gets an address `<label>.<preview domain>` ([[Sites and Publishing|Sites-and-Publishing#previews]]). Empty (the default) means versions have no preview address. It needs a wildcard DNS record `*.<preview domain>` (A and AAAA) to the server's addresses; when the domain is in a zone of a DNS account connected in the panel, Settings offers to create it ("Point to this server", `POST /api/settings/preview-domain/point`), otherwise it shows the records to create, and it shows whether the names point here. The panel suggests `preview.<panel domain>`, but a domain of its own (not below the panel's) is the safer choice ([[Security|Security#previews]]). It must be a plain host name with a dot; the panel domain, the mail server's name, and the domains of sites and redirects may not be below it. There is no flag for it.

The flags `-panel-domain`, `-server-ip`, `-acme-email` and `-mail-host` still work and **win** over the stored values. A value set by flag is shown as locked ("set in the server configuration") and cannot be changed in the panel; remove the flag and restart to manage it in the panel again. Installs that pass these flags behave as before.

Rules for the settings: the panel domain is a plain host name with at least one dot, not an IP address and not a domain of any site. Server addresses follow the rules of `-server-ip`. The e-mail must be a plain address (`you@example.com`). The panel suggests the machine's own addresses (it reads its network interfaces; no outside service is asked).

**Access by IP address.** Caddy also serves the panel on `https://<server address>/` (all configured addresses, the detected public ones, and `127.0.0.1`/`::1`) with a certificate from Caddy's internal CA, so a new install can be opened before it has a domain (the browser warns once). Plain HTTP on those addresses redirects to HTTPS. Once the wizard is **completed with a panel domain set**, those addresses redirect to `https://<panel domain>/` instead. If the wizard is completed without a domain, the panel stays reachable by address. Databases from before the wizard count as set up already.

Examples:

```sh
ownpaneld -server-ip 203.0.113.5 -server-ip 2001:db8::5
ownpaneld -server-ip 203.0.113.5,2001:db8::5
ownpaneld -data ./data -tls internal -http-port 8080 -https-port 8443 \
  -caddy-admin unix:///abs/path/data/caddy-admin.sock
```

There is no configuration file and there are no other environment variables for the daemon; the install uses `OWNPANELD_ARGS` only as a way for systemd to pass the flags above.

## `ownpaneld backup`

| Flag | Default | Meaning |
|---|---|---|
| `-data` | `./data` | Data directory of the daemon. |
| `-out` | none (required) | Archive to write, `.tar.gz`. The file must not exist; it is created with mode 0600. |
| `-mail-data` | `/var/lib/ownpanel-mail` | Data directory of the mail service; skipped if it does not exist. |
| `-caddy-storage` | `/var/lib/ownpanel-caddy/storage` | Caddy's certificates; if it does not exist, `caddy/` in the data directory. |
| `-no-mail` | off | Leave the stored mail out of the archive. |
| `-no-app-data` | off | Leave the data of the apps out of the archive. Without it, when apps are set up but the app service does not run (or an app's data cannot be read), the archive is written without that data and the command ends with an error. |
| `-app-service` | `/run/ownpanel-apps/apps.sock` | The app service's socket; the apps' data comes from it. |

See [[Backup and Restore|Backup-and-Restore]].

## `ownpaneld restore-app-data`

Puts the data of one app back from an archive of `ownpaneld backup`; run it as root while the app service runs. The app's versions stop for a moment while the data is swapped. Unlike a restore from the panel it does not check whose data it is: when the data belongs to an earlier site with the same name, it is restored and a warning says so.

| Flag | Default | Meaning |
|---|---|---|
| `-archive` | none (required) | The archive (`.tar.gz`). |
| `-app` | none (required) | The app (its site's name) whose data is replaced. |
| `-from` | `-app` | The app whose data in the archive is taken (for example after renaming a site). |
| `-app-service` | `/run/ownpanel-apps/apps.sock` | The app service's socket. |

## `ownpaneld restore`

Restores a whole server from a backup target; the services must be stopped. The target is described by the same settings file as for `ownpaneld backup-target`. The recovery key is asked for (or read from `-recovery-key-file`, from `OWNPANEL_BACKUP_RECOVERY_KEY`, or from the input), never given as a flag.

| Flag | Default | Meaning |
|---|---|---|
| `-target` | `/etc/ownpanel/backup-target.json` | The target settings ([[Backup and Restore\|Backup-and-Restore#settings]]); `OWNPANEL_BACKUP_*` variables override them. |
| `-list` | off | Show the backups on the target and stop. |
| `-snapshot` | none | The backup to restore (its id from `-list`), or `latest`. |
| `-recovery-key-file` | none | Read the recovery key from this file. |
| `-move-aside` | off | Rename data that is in the way to `<name>.before-restore-<UTC time>` instead of stopping. |
| `-no-mail` | off | Leave the stored mail out. |
| `-data` | `/var/lib/ownpanel` | Data directory of the daemon. |
| `-mail-data` | `/var/lib/ownpanel-mail` | Data directory of the mail service. |
| `-caddy-storage` | `/var/lib/ownpanel-caddy/storage` | Caddy's certificates; if `/var/lib/ownpanel-caddy` does not exist, `caddy/` in the data directory. |

See [[Backup and Restore|Backup-and-Restore#restore-from-a-backup-target]].

## `ownpaneld mail`

The mail service ([[E-Mail|E-Mail]]). `install.sh` runs it as `ownpanel-mail.service`; everything else (domains, mailboxes, certificate, limits) comes from the panel over the admin socket.

| Flag | Default | Meaning |
|---|---|---|
| `-data` | `/var/lib/ownpanel-mail` | Its data: last configuration, mail index, messages, queue. |
| `-admin` | `/run/ownpanel-mail/admin.sock` | Unix socket the panel configures it through (`-mail-admin unix://…` of `serve`). |
| `-web` | empty | Unix socket for the web requests of the mail server name that Caddy passes on (account pages; later calendars and contacts), as `unix:///absolute/path.sock`; the installer passes `unix:///run/ownpanel-mail-web/web.sock` (`-mail-web` of `serve`). Empty: closed. It trusts `X-Forwarded-For` from Caddy, so only Caddy may be able to connect (see [[Installation|Installation]]). |
| `-web-group` | empty | Group the web socket and its directory are handed to (the installer's unit: `ownpanel-mail-web`, of which only Caddy's user is a member). The service must be a member itself. Empty: they keep the service's group. |
| `-smtp` | `:25` | Incoming mail from other servers. |
| `-submission` | `:587` | Mail programs sending mail (STARTTLS before sign-in); `""` turns it off. |
| `-submissions` | `:465` | Mail programs sending mail over TLS; `""` turns it off. |
| `-imaps` | `:993` | Mail programs reading mail (IMAP over TLS); `""` turns it off. |
| `-managesieve` | `:4190` | Mail programs editing a mailbox's filters (ManageSieve, STARTTLS before sign-in); `""` turns it off. |
| `-ipv6-outbound` | off | Also deliver outgoing mail over IPv6. Only turn it on when the server's IPv6 address has the mail server name as reverse name. |
| `-allow-private-mx` | off | **For test setups only.** Also deliver outgoing mail to mail servers whose addresses are loopback, private (e.g. `10.0.0.0/8`, `172.16.0.0/12`, `192.168.0.0/16`, `fc00::/7`), link-local or otherwise not public. Off, mail to a domain whose mail servers have only such addresses is returned to the sender, so nobody can make the server connect into its own network. |

## Builds

The build service ([[Security|Security#builds]], [[Installation|Installation#building-sites]]). `install.sh` writes its settings to `/etc/ownpanel/build.env` once and keeps them on upgrades. Sizes are numbers with `K`, `M`, `G` or `T` (powers of 1024). Apply a change with `systemctl restart ownpanel-build-setup ownpanel-build`.

| Setting | Default | Meaning |
|---|---|---|
| `OWNPANEL_BUILDS` | `on` | `off` after `install.sh --no-builds`; the installer then leaves builds off. |
| `OWNPANEL_BUILD_DISK_SIZE` | 15 % of the disk, 8G to 32G | Size of the build disk, reserved in full on the server's disk. Changing it makes a new, empty build disk (caches and images are fetched again). It must hold all slots, the images, sources, results and one cache. |
| `OWNPANEL_BUILD_SLOTS` | `1`, or `2` with 6 GB of memory or more | How many builds run at once (1 to 16). Builds of one site never run at the same time. |
| `OWNPANEL_BUILD_WORKSPACE_SIZE` | `6G` (`4G` or `2G` on smaller build disks) | Disk space of one build: its source tree and everything it writes. |
| `OWNPANEL_BUILD_CACHE_SIZE` | `1G` | Disk space of one site's build cache (`/cache` in a build, where its home and the package managers' downloads are). |
| `OWNPANEL_BUILD_CACHES` | `100` | How many sites keep a cache. When all are taken, or the build disk runs low, the cache used longest ago is deleted. |
| `OWNPANEL_BUILD_IMAGES_SIZE` | `3G` | Disk space for the build images. |
| `OWNPANEL_BUILD_SOURCES_SIZE` | `1G` | Disk space for the source trees of builds that wait for a slot. |
| `OWNPANEL_BUILD_RESULTS_SIZE` | `4G` (`2G` or `1G` on smaller build disks) | Disk space for logs, outputs and app images of finished builds until the panel fetched them. An upgrade from a version where app images could take only 1 GB raises `1G` to `4G`, or `2G`, when the build disk has the room. |

The image build of an app ([[Security|Security#app-images]]) runs in a slot like any build: the source, the base images, the layers and the image itself count against `OWNPANEL_BUILD_WORKSPACE_SIZE`, and the finished image waits in the results area (`OWNPANEL_BUILD_RESULTS_SIZE`) until the panel hands it to the app service. An image may take at most 4 GB. The slot holds it unpacked together with Podman's compressed archive of it (about 1.4 times its size: 6 GB for one of 4 GB), and it waits in the results area uncompressed, so `OWNPANEL_BUILD_RESULTS_SIZE` must hold it; it is removed there once it was handed over. New installations choose, in this order, the first that fits on the build disk: 6 GB per slot with 4 GB of results, 4 GB with 4 GB, 4 GB with 2 GB, then the same with one slot, then 4 GB with 1 GB and 2 GB with 1 GB. An upgrade keeps the workspace it had (4 GB before), so on an upgraded server images above about 2.8 GB need a larger `OWNPANEL_BUILD_WORKSPACE_SIZE`.

The limits of one build (processor, memory, processes, time, log) are chosen per build by the panel, up to fixed maxima the service lowers to the server: 4 CPUs (at most the server's), 4 GB of memory (at most half the server's), 2048 processes, 1 hour, 4 MB of log. Without a choice a build gets 2 CPUs, 2 GB, 1024 processes, 15 minutes and 2 MB.

### `ownpaneld build-worker`

Run by `ownpanel-build.service` as `ownpanel-build`; it refuses to run as root. Its flags come from `build.env`:

| Flag | Default | Meaning |
|---|---|---|
| `-socket` | `/run/ownpanel-build/worker.sock` | Unix socket the panel uses (`-build-worker unix://…` of `serve`). |
| `-work` | `/var/lib/ownpanel-build/work` | Mount point of the build disk. |
| `-resolvers` | `/run/ownpanel-build-setup/resolvers` | Name servers for builds, written by `ownpanel-build-setup`. |
| `-run-dir` | `/run/ownpanel-build/podman` | Podman's private runtime directory. |
| `-slots`, `-workspace-size`, `-cache-size`, `-caches` | | As in `build.env`; they must match the quotas `ownpanel-build-setup` set, or builds are reported unavailable. |

## Apps

The app service ([[Security|Security#apps]], [[Installation|Installation#running-apps]]). `install.sh` writes its settings to `/etc/ownpanel/apps.env` once and keeps them on upgrades. Sizes are numbers with `K`, `M`, `G` or `T` (powers of 1024). Apply a change with `systemctl restart ownpanel-apps-setup ownpanel-apps`: the apps keep running. A larger disk is applied while no app runs: at the next start of the server, or after `systemctl stop ownpanel-apps-runtime` (every app stops), then `systemctl restart ownpanel-apps-setup` and `systemctl start ownpanel-apps-runtime ownpanel-apps`.

| Setting | Default | Meaning |
|---|---|---|
| `OWNPANEL_APPS` | `on` | `off` after `install.sh --no-apps`; the installer then leaves apps off. |
| `OWNPANEL_APPS_DISK_SIZE` | 10 % of the disk, 6G to 64G | Size of the app disk, reserved in full on the server's disk. It can grow (`install.sh --apps-disk`, or a larger value here), while no app runs (see above): the disk keeps what is on it. It cannot shrink: the setup refuses until the value is at least the disk's size again. To start over with a smaller disk, run `/usr/local/lib/ownpanel/ownpanel-apps-setup teardown` (every app stops) and delete `/var/lib/ownpanel-apps/disk.img` (every app's logs and images go: every app has to be built again, then the panel starts it). |
| `OWNPANEL_APPS_MAX` | `20` | How many apps may exist (1 to 200). Each gets a disk area of `OWNPANEL_APP_SIZE` and a range of 65536 user ids of its own. |
| `OWNPANEL_APP_SIZE` | `128M` | Disk space of one app's logs. |
| `OWNPANEL_APPS_DATA_SIZE` | a quarter of the disk | Room for the data of all apps together (their `/data` folders). Each app has a limit of its own; the limits together never exceed this. A new app gets its share (this divided by `OWNPANEL_APPS_MAX`, at most 1 GB); administrators change an app's limit on its page. Raising it means taking room from the images (or growing the disk); lowering it below what the limits of the apps add up to keeps those limits but gives no new app room. |
| `OWNPANEL_APPS_IMAGES_SIZE` | the rest of the disk, less 3 % (and the room for data) | Disk space for the apps' images. An image an app runs costs its full size once more for that app (Podman keeps a copy with the app's user ids, see [[Security\|Security#apps]]); an image no version uses any more is removed. While an image is loaded it needs about three times its size free here: the image as it arrived, Podman's copy of its layers and the layers unpacked (an image of 1.7 GB needs 5.2 GB for a moment). |
| `OWNPANEL_APP_IMAGES_SIZE` | half of `OWNPANEL_APPS_IMAGES_SIZE` | How much of the images area the images of one app's versions may take: the images its versions run and the ones they keep to run later. A version whose image would go beyond it is refused, and so is an image handed over for it. An app whose image is large (up to 4 GB) needs a share of at least that size, so an images area of twice it with the default share; loading it needs about three times its size free (row above), so in practice 5.2 GB for an image of 1.7 GB. The copy of a running image is not counted against the share, so with half one app can fill the whole area; a quarter keeps every app to at most half of it (see [[Security|Security#apps]]). |
| `OWNPANEL_APPS_PUBLIC_PORTS` | `15432-15531` | Ports a database may be exposed on, on every IPv4 address of the server, when it is exposed in the panel (TLS and a password only, from the networks it allows; see [[Security|Security#apps]]). Empty: no database can be exposed. Set with `install.sh --db-public-ports A-B` or `--no-db-public`; it must not overlap `OWNPANEL_APPS_PORTS`. A firewall in front of the server (ufw, your provider's) must open the range too. |
| `OWNPANEL_APPS_PORTS` | `20000-20999` | Ports on the server's loopback (127.0.0.1) the apps are published on. Only Caddy's user (and the app service's health checks) may connect to them, and only the app runtime may answer on them; nothing else on the server should listen there. |

The images, the state (64 MB), `OWNPANEL_APPS_MAX` apps of `OWNPANEL_APP_SIZE` and the room for data (`OWNPANEL_APPS_DATA_SIZE`) must fit on the disk together, so no app can take space another one needs. An upgrade from a version without `OWNPANEL_APPS_DATA_SIZE` adds it: with the default numbers of apps and their size, the disk is split again (a quarter for data, the images get less); otherwise 1 GB is taken from the images (if they keep at least 256 MB), or apps stay unavailable until it is set by hand.

The data limits are set by root: `ownpanel-apps-data.path` watches the limits the app service asks for (`state/data-quotas` on the app disk) and has `ownpanel-apps-setup data-quotas` check and set them. `ownpanel-apps-setup status` shows the quotas. The networks allowed on the public ports of databases are loaded by root the same way: `ownpanel-apps-public.path` watches `state/public-allow` and has `ownpanel-apps-setup public` check it and load it into the packet filter.

The limits of one app (processor, memory with `/tmp`, processes, log size) are chosen per version by the panel, up to fixed maxima the service lowers to the server: 4 CPUs (at most the server's), 4 GB of memory (at most half the server's), 4096 processes, 100 MB of log. Without a choice an app gets 1 CPU, 512 MB, 512 processes and 10 MB of log. A version may also have a health check (path, which statuses count, interval, timeout, start period); see [[Security|Security#apps]].

### `ownpaneld app-service`

Run by `ownpanel-apps.service` (the app service) and, with `-runtime`, by `ownpanel-apps-runtime.service` (the runtime every app runs below), both as `ownpanel-apps`; it refuses to run as root. The app service's flags come from `apps.env`:

| Flag | Default | Meaning |
|---|---|---|
| `-socket` | `/run/ownpanel-apps/apps.sock` | Unix socket the panel uses (`-app-service unix://…` of `serve`). |
| `-work` | `/var/lib/ownpanel-apps/work` | Mount point of the app disk. |
| `-resolvers` | `/run/ownpanel-apps-setup/resolvers` | Name servers for apps, written by `ownpanel-apps-setup`. |
| `-agent` | `/run/ownpanel-apps-runtime/agent.sock` | The runtime's socket (with `-runtime`: the one it listens on). |
| `-runtime` | | Run the runtime instead of the app service. |
| `-run-dir` | `/run/ownpanel-apps-runtime/podman` | With `-runtime`: Podman's private runtime directory. |
| `-seccomp` | `/run/ownpanel-apps-setup/seccomp.json` | With `-runtime`: the system call filter of the containers; it must belong to root. |
| `-data-mount` | none | The app disk mounted once more without programs (`/var/lib/ownpanel-apps/data`, by `ownpanel-apps-setup`); the apps' data is mounted into them from there. The service runs no app while it is missing. |
| `-max-apps`, `-app-size`, `-images-size`, `-app-images-size`, `-data-size`, `-ports`, `-public-ports` | | As in `apps.env`; they must match the quotas and the packet filter `ownpanel-apps-setup` set, or apps are reported unavailable. |
| `-load-image FILE` | | Only loads an image archive (as `podman save` writes it) into the service's store and exits, without the checks images built on the server go through ([[Security\|Security#app-images]]), and keeps it for no version. For tests and administrators; run it as the app user: `sudo runuser -u ownpanel-apps -- env HOME=/var/lib/ownpanel-apps/home ownpaneld app-service -load-image /var/lib/ownpanel-apps/home/image.tar` (the file must be readable by `ownpanel-apps`). |

### `ownpaneld seccomp-profile`

`ownpaneld seccomp-profile -out FILE` writes the system call filter of builds and apps: Podman's default as installed (`/usr/share/containers/seccomp.json`), without new namespaces. The setup units run it as root when they start.

## Version

`ownpaneld version` prints the version, which is also reported to MCP clients. It is `dev` unless a build sets it with `-ldflags "-X main.version=…"`; release builds (`scripts/package.sh`) set the release name, e.g. `v1.2.3` or `nightly-20260131-ab12cd3`.

## Data directory layout

Everything the daemon owns is inside the `-data` directory:

```
<data>/
  ownpanel.db            SQLite database (WAL mode: also ownpanel.db-wal, ownpanel.db-shm while running)
  ownpanel.db.pre-ablage-<time>  copy of the database from before its one-time conversion (only after that update)
  ownpanel.db.pre-auth-ref-<time>  copy from before a one-time fix of the users table (only for a database converted by a nightly build before the fix)
  secret.key             32-byte key that encrypts stored DNS tokens (mode 0600)
  setup-code             one-time first-run code; exists only while no user exists
  sites/
    <site>/
      releases/<id>/     one directory per version; never modified after creation
      current            symlink to the live version
      pending/<id>       empty marker: version published without being made live, and not live since
  caddy/                 Caddy's storage: certificates and keys
  state.json.imported    only if sites were imported from an old state.json
```

- **`ownpanel.db`** holds users (password hashes), sessions, access tokens (hashed), sites and their domains, DNS connections (token encrypted), the activity log and settings (among them the secret preview addresses are derived from, encrypted with `secret.key`). It is created with mode 0600. The schema is migrated automatically at start. A database from before the panel kept its data with [ablage](https://github.com/danielgtmn/ablage) is converted once at start; the copy from before is kept as `ownpanel.db.pre-ablage-<UTC time>` (mode 0600) and may be deleted once the new version runs well (see [[Installation|Installation#updating]]). A database converted by a nightly build before panel users referenced their sign-in account gets that reference once at start, after a copy `ownpanel.db.pre-auth-ref-<UTC time>` (mode 0600); it may be deleted the same way.
- **`secret.key`** is created on first start. Without it the stored DNS tokens cannot be used; connections must be added again. It is included in backups.
- **`setup-code`** is created when no user exists and deleted once the first admin is created (or at start, if a user already exists).
- **`sites/<site>/releases/<id>`**: an id looks like `20260131T120000.000Z-ab12cd`. The newest five versions of a site are kept, and besides them the live one and the one going back would return to ([[Sites and Publishing|Sites-and-Publishing#versions]]).
- **`caddy/`** is where the generated Caddy config tells Caddy to keep certificates and keys, unless `-caddy-storage` names another directory (a server install uses `/var/lib/ownpanel-caddy/storage`).
- **`state.json`**: an old JSON file with sites. If it exists and the database has no sites, they are imported once and the file is renamed to `state.json.imported`.

Not inside `-data` on a server install: `/var/lib/ownpanel-caddy` (Caddy's certificates in `storage`, its home with the saved config in `home`), `/var/lib/ownpanel-update` (update requests and status in `requests`, backups made before updates in `backups`) and `/etc/ownpanel` (units' environment file and the Caddy bootstrap file). With `scripts/dev.sh`, `./data` also holds `caddy-home/`, `caddy-admin.sock` and `caddy-bootstrap.json`.
