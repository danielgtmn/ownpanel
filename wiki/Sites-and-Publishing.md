# Sites and Publishing

A **site** is a set of static files (HTML, CSS, JavaScript, images) served on one or more domains with automatic HTTPS, or an **app**: a program built from the site's source that keeps running and answers every request ([below](#sites-that-run-as-an-app)).

## Sites

| | Rule |
|---|---|
| Name | Lowercase letters, digits and hyphens, 1 to 63 characters, starting and ending with a letter or digit. The name identifies the site in the API, in MCP and on disk; it is not a domain and cannot be changed. |
| Owner | The user who created the site. Members see and manage only their own sites; admins see all. |
| Domains | A list, possibly empty. Stored in lowercase, duplicates removed. Each must be a plain host name with at least one dot (no wildcards, no ports, no paths). |

A domain can belong to only one site. The panel's own domain (`-panel-domain`) cannot be used by a site. If a domain is taken by a site you cannot see, the error says only that it is used by another site. Members also cannot use another person's mail domain or its `autoconfig.`/`autodiscover.` names (where mail programs look for their settings); admins can.

Creating a site and changing its domains is one operation: `PUT /api/sites/{name}` with `{"domains": [...]}` creates the site if the name is free (you become the owner) and replaces the domain list if you may already see it. In MCP these are `create_site` and `set_site_domains`.

Changing domains replaces the whole list: domains not listed stop being served.

### What visitors see

| Situation | Answer |
|---|---|
| Site has a live version | the files, compressed with zstd or gzip |
| Site has no version yet | `503` with "This site has no content yet." |
| Site has no domains | not served |
| Host that no site claims | `404` with "Unknown site." over plain HTTP. Over HTTPS there is no certificate for such a name, so the connection fails before any answer. |
| Site whose only versions were published without making them live | `503` with "This site has no content yet.", like a site without a version |
| Preview address of a kept version, opened with its link | that version's files, with `X-Robots-Tag: noindex, nofollow` (see [Previews](#previews)) |

For HTTPS the domain must point at the server so a certificate can be issued. With `-tls acme` certificates are requested automatically; HTTP requests are redirected to HTTPS. See [[DNS|DNS]] for checking and fixing where a domain points.

### The site page

The **Sites** list shows one row per site: whether visitors get it (for an app, whether its live version runs: Live, Stopped, Keeps crashing, …), the main address as a link to open it, the kind (website or app), the owner (for administrators) and when the live version was published.

A site's page starts with an **overview**: its status, the main address as a link, the live version, where it comes from (files you upload, or the repository and branch), its kind and owner. For an app it also shows the state of the running program with **Start**, **Restart** and **Stop**. Next to the name is the one action that fits the site:

| Site | Action | More |
|---|---|---|
| Website without a repository (or while this server doesn't build) | **Upload files** (a dialog) | |
| Website with a repository and build settings, when this server builds | **Build now** | **Upload files** |
| Website with a repository, not set up yet | **Set up the build** | **Upload files** |
| App without a source | **Link the source** | |
| App with a source, when this server builds | **Build now** | |

A site without a version and without a source shows its first step there: upload files or link a repository; for an app, link the source.

Below are tabs, and the tab is part of the page's address (`#/sites/<name>/domains`), so links and Back work:

- **Versions:** the kept versions, and older versions in backups when backup targets are set up.
- **Domains:** the domains and where they point, the main address and the site's redirects.
- **Builds:** the runs of the site (only with a repository, and for apps).
- **Output:** what the app prints, and its other versions on the server (apps only). A version that didn't start is stopped, but what it printed last (up to 64 KB) is kept for the last such version of the site: **Show output** next to it under **Versions** (or `GET /api/sites/{name}/app/log?version=…`) shows it until another version fails, the site is deleted or the version is removed.
- **Settings:** the source, the build settings (websites with a repository), how an app starts, its variables and stored data, leaving the site out of backups, and deleting it.

## Archives

A version is created from an archive:

- **Formats:** `.zip` or `.tar.gz` (the web interface also accepts `.tgz`). The format is detected from the file's content, not its name.
- **Web root:** the archive's root is the site's root. If the archive contains exactly one top-level folder, that folder is unwrapped, so zipping the folder instead of its contents works.
- **Ignored:** macOS packaging files (`__MACOSX`, `.DS_Store`, `._*`).
- **Refused** (the upload fails with `400` and nothing changes): links (symbolic or hard) and other non-regular entries, entry names outside the site (`..`, absolute paths), names with backslashes, password-protected zip entries, archives without any file, damaged archives.

### Limits

| Limit | Value |
|---|---|
| Upload size | 512 MB |
| Unpacked size | 1 GiB |
| Entries (files and folders) | 100,000 |
| Versions kept per site | 5 |
| Upload time | 1 h; cut off earlier only if no data arrives for 1 min (see [[Security|Security]]) |

The limits are enforced on the bytes actually read, not on sizes the archive declares. Ignored files count toward both limits, and a zip with too many entries is refused before its list of entries is read into memory. Unpacking stops when the upload is cancelled.

## Publishing

| Way | How |
|---|---|
| Web interface | open the site and upload an archive |
| GitHub Actions | the action `danielgtmn/ownpanel/actions/publish`; see [[GitHub Action|GitHub-Action]] |
| API | `POST /api/sites/{name}/deployments` with the raw archive as the request body |
| One-time upload link | `POST /api/uploads/{id}`, link created by an MCP client; see [[MCP|MCP]] |
| MCP | `publish_files` (small sites, files given directly, up to 2000 files and 10 MB) or `create_upload_link` (archives) |

```sh
curl -X POST -H "Authorization: Bearer $TOKEN" \
  --data-binary @site.tar.gz \
  https://panel.example.com/api/sites/demo/deployments
```

Publishing needs write access to the site. The files are unpacked into a new, immutable version and made live in one step, unless you publish without making it live.

### Publishing without making it live

A new version can also be added while the live one stays: visitors keep seeing the current version, and the new one waits in the version list (marked "Not live yet") until someone makes it live. If previews have addresses, it can be checked there first.

| Way | How |
|---|---|
| Web interface | turn off **Make it live right away** before uploading |
| API | `POST /api/sites/{name}/deployments?live=false` |
| GitHub Actions | input `live: "false"`; the output `preview-url` is the version's preview address |
| Upload link | MCP `create_upload_link` with `live: false` |
| MCP | `publish_files` with `live: false` |

A site whose first version is published this way keeps answering "no content yet" on its domains until a version is made live. Who may publish this way is the same as for publishing: write access to the site.

## Building a site from its source

On a server where builds are set up ([[Installation|Installation#building-sites]]), the panel can also build a site and publish what the build produces: the source goes to the isolated build service, the build command runs there (for example `npm ci && npm run build`), and the output folder (for example `dist`) becomes a new version through the same path as an uploaded archive, with the same limits and checks. A site linked to a repository is built on every push and with **Build now**, with its [build settings](#build-settings) ([below](#building-from-the-linked-repository)); an administrator can also build from an uploaded source archive:

| Way | How |
|---|---|
| API | `POST /api/sites/{name}/builds` with the parts `settings` and `source`; see [[API|API]] |
| MCP | `build_site` with the source files; see [[MCP|MCP]] |

```sh
cat > settings.json <<'JSON'
{"command": "npm ci\nnpm run build", "output": "dist", "image": "node-24",
 "env": {"NODE_ENV": "production"}, "secrets": {}, "live": false}
JSON
tar -czf source.tar.gz --exclude node_modules --exclude .git .
curl --fail-with-body -H "Authorization: Bearer $TOKEN" \
  -F 'settings=<settings.json' -F 'source=@source.tar.gz' \
  https://panel.example.com/api/sites/demo/builds
```

- `command` runs with `sh` in the source folder and stops at the first failing line. `output` is relative to the source; `.` is the source itself. `image` is one of the build images (`node-24`, `node-22`; `GET /api/builds/status` lists them).
- `env` and `secrets` are environment variables of the build. The values of `secrets` are replaced with `***` in the build's log; neither appears in the panel's log, the activity log, error messages or answers. Masking is a courtesy, not a barrier ([[Security|Security#builds]]): give a build only the secrets it needs.
- The answer comes when the build has ended. A build that **fails, is cancelled or runs out of time never changes the site**: no version is added and the live version stays. An output that contains a link, a device or anything but plain files and folders, or that is too large, fails the build the same way. After success the output is a new version, live or not (`live`), exactly as if it had been uploaded.
- **One build per site at a time.** A build requested while another of the same site runs waits; a newer request replaces one that waits (it ends as `skipped`). The build service also limits how many builds run on the server at once; when too many wait there, the request is refused with `429` and can be repeated later.
- The panel waits for a build at most the longest build time plus half an hour (90 minutes); closing the request cancels the build. Builds that run longer than about an hour may lose their answer: the HTTP request is limited too.
- When the panel restarts, builds the build service still runs for it are stopped and removed: their requests are gone, so nobody would publish them.

### Building from the linked repository

A site [linked to a repository](#source-repository-and-branch) with **publish on push** on is built on every push to its branch, and whenever someone presses **Build now** at the top of the site page. Each is a **run** ([[GitHub|GitHub#what-happens-on-a-push]]):

1. The panel downloads the commit from GitHub with a token that may only read that one repository (at most about 1 GB, within 15 minutes).
2. It builds it with the site's [build settings](#build-settings). A site without a command is published as it is, still through the build environment, so its files get the same checks.
3. On success the output becomes a new version and is made live. A failed, cancelled or timed-out build changes nothing.

- **One build per site at a time.** A push while a build runs waits; a newer one replaces it before it starts.
- **Output:** **Details** of a run shows what the build printed, live while it builds. The panel keeps it with the run (the last 30 runs per site), up to 1 MB; a longer output keeps its beginning and its last 64 KB. Secret values are hidden as `***`.
- **Cancel** in the Builds tab (or in the details) stops a run that waits or builds; the site stays as it is.
- **Who may:** building, cancelling and changing the build settings need the same rights as changing the site (its owner or an administrator, a `write` token, a token limited to sites only for its sites). Seeing runs, their output and the build settings (never secret values) needs the right to see the site. The build runs isolated from the panel and from other sites ([[Security|Security#builds]]), which is what lets owners who are not administrators choose its commands.
- Without the build environment on the server, runs wait and the site page says so.

### Apps: images built from the source

The build of a [site that runs as an app](#sites-that-run-as-an-app) makes a **container image** instead of a folder of files, in the same isolated build environment ([[Security|Security#app-images]]):

- **With a `Dockerfile`** (or `Containerfile`), it is built as it is. Which one: the Dockerfile chosen in the app's settings (**Dockerfile**, below), else the one in the site's [folder of the repository](#sites-in-a-folder-of-a-repository-monorepos), else the one at the root. The build always runs from the root of the repository, so in a monorepo a Dockerfile in `apps/web` sees the whole workspace, as with `docker build -f apps/web/Dockerfile .` (its `COPY` lines name paths from the root). A chosen Dockerfile or folder that is missing from the commit fails the build and says so. A source uploaded as an archive has no folder, and the Dockerfile chosen in the settings does not apply to it (its Dockerfile is the one at the root of the archive). `FROM` and `COPY --from` name images in registries on the Internet (short names such as `node:24-slim` mean Docker Hub) or earlier stages, without variables (also not in `FROM --platform=$BUILDPLATFORM`); images with `ONBUILD` triggers are refused. The build's variables reach the steps as secrets only: `RUN --mount=type=secret,id=NAME` puts the value in `/run/secrets/NAME` for that step, and it is never stored in the image. A few options are refused, with the line: `RUN --network`, `RUN --security`, `RUN --device`, `RUN --mount` of any type but `secret` (no bind or cache mounts), `ADD` of a Git repository, parser directives such as `# syntax=` or `# escape=`, heredocs (`RUN <<EOF`), names of files or stores on the server (`oci-archive:` and the like) anywhere in the file, and carriage returns, vertical tabs or form feeds outside line ends. A step runs like a build command (same limits, no access to the server or private networks) but may change file owners and switch users, as package managers need. A `HEALTHCHECK` of the image is not run; the panel checks the app itself.
- **Without one**, a preset writes it: **Astro with the Node adapter** (`@astrojs/node` in `standalone` mode) or **Next.js** (`next start`, or the smaller standalone server with `output: 'standalone'`). It installs the packages with the site's package manager (npm, pnpm or Yarn, from the lock file), runs the `build` script, and puts only `package.json`, the production packages and the build output on a slim, pinned Node.js image. The app runs as the user `node` and listens on port 8080 (`PORT`). The Dockerfile used is in the build's log.
- An image may take at most 4 GB (if the server's space for builds and apps holds it, see [[Configuration|Configuration#apps]]). It is handed to the app service, which keeps it for its version, so the version can be run again later, and removes it with the version; a version's image is never replaced. The images of one app's versions share a part of the server's space for images ([[Configuration|Configuration#apps]]). When a new one does not fit, the panel first removes the images of the oldest versions that are not live, not the one going back returns to, and not running; those versions stay listed as **Needs a new build** and cannot go live again until they are built again. If it still does not fit, the build fails and says so.
- Apps are **never built from untrusted sources**: a pull request from a fork of an app site's repository is not built (the run fails and says so), whatever **Also from forks** says.
- Image builds keep no cache: every build fetches its base image and packages again.

### Apps: ready-made images

An app can also run a **ready-made image** someone else publishes (a web server, a tool you host yourself) instead of being built from a repository. An app site has either a linked repository or an image, never both.

- **Choosing it:** when creating an app, choose **From a ready-made image** and enter its name (`PUT /api/sites/{name}` with `{"kind": "app", "image": "ghcr.io/acme/app:1.2"}`, or `"image"` in `app`; MCP `create_site` with `kind: "app"` and `image`), or later on the site page under **Settings → Ready-made image** (`PUT /api/sites/{name}/image` with `{"image": "…"}`, MCP `set_site_image`), by anyone who may change the app's settings. Activity entry `site.image`. Setting it is refused while a repository is linked; `{"image": ""}` (**Remove image**) removes it so a repository can be linked, and the live version keeps running.
- **Names:** `name[:tag][@sha256:<digest>]` of an image in a public registry on the Internet; short names such as `nginx:1.27` mean Docker Hub. Like `FROM` lines, names with variables, files or stores on the server (`oci-archive:` and the like), `localhost` or an IP address are refused. Registries that need a sign-in are not supported yet.
- **Fetching:** setting the image starts a build at once, and **Fetch again** (the site's **Build now**, `POST /api/sites/{name}/runs`, MCP `start_site_build`) fetches the tag again. The build service fetches it like the base image of a Dockerfile, in the same isolated environment (images with `ONBUILD` triggers are refused, 4 GB at most), and it goes live once it answers its address to check, like every version. The build has no source, variables or cache, and the run lists the image instead of a commit.
- **Every fetch is a version** that names the digest the registry gave (on the site page next to the version, `from` and `from_digest` of the version's `app` in the site's answer, `app_image` and `app_image_digest` in MCP `get_site`), so going back works as usual. To run exactly one version later, set the image to `name@sha256:<digest>`.

## Sites that run as an app

A site can be an **app** instead of files: a server program (for example an Astro site with the Node adapter, a Next.js site, or anything with a `Dockerfile`) that the server keeps running, isolated from the panel and from other apps ([[Security|Security#apps]]). Domains, certificates, versions, previews and "make live" work as for a site of files.

- **Creating:** choose **An app** when creating the site (`PUT /api/sites/{name}` with `"kind": "app"`, MCP `create_site` with `kind: "app"`). The choice is offered only when the server can run apps and build their images (`GET /api/apps/offered`), and it can be [changed later](#changing-between-website-and-app). Existing sites stay sites of files.
- **Versions come from builds.** Link the site's source ([below](#source-repository-and-branch)), or run a [ready-made image](#apps-ready-made-images); every push (and **Build now**) builds a new version ([how](#apps-images-built-from-the-source)). An app needs no build settings. Uploading files to an app is refused, and versions of apps are not offered from backups (build them again instead).
- **Settings** (on the site page under **Settings → Starting new versions**, `PUT /api/sites/{name}/app/settings`, MCP `set_site_app_settings`):
  - **Address to check** (`health_path`, default `/`): the page a new version must answer (any answer from 200 to 399) before it goes live.
  - **Seconds to wait** (`health_timeout_seconds`, default 60, 5 to 600): how long a new version may take to answer.
  - **Port** (`port`): the port the app listens on; the app also gets it as `PORT`. Empty: the port its image declares (`EXPOSE`, the first one), or 8080 (the presets listen on `PORT`, 8080 unless set).
  - **Dockerfile** (`dockerfile`): the Dockerfile of the repository the app is built from, such as `apps/web/Dockerfile`. The site page looks through the newest commit of the linked branch and offers the Dockerfiles it finds (files named `Dockerfile`, `Containerfile`, `Dockerfile.prod` or `web.Dockerfile`, not in hidden folders or `node_modules`; those in the site's folder first; at most 50 shown). The same list is in the build settings proposal (`dockerfiles`, MCP `propose_site_build_settings`). Empty: the one in the site's folder, else the one at the root, else a preset. It is used from the next build on. Left out of a change through the API or MCP, the chosen one stays.
  - **Kind of app** (`preset`): Astro or Next.js for a source without a `Dockerfile`; empty to recognise it.
- **Variables of the running app** (on the site page, `PUT /api/sites/{name}/app/variables`, MCP `set_site_app_variables`): values the app reads while it runs, such as keys of other services or the address mail is sent from. They are not the build's variables (those reach only the build). A variable without a value keeps the value it has, except a secret one that is made plain: that needs its value again, so a stored secret is never shown. A variable can be **secret**: its value is stored encrypted with the server's key, never shown again (only its name), never written to the activity log or an error, and hidden as `***` in the app's output. Names the server sets for every app cannot be used (`PORT`, `HOSTNAME`, `HOME`, `PATH`, `LD_…`, `OWNPANEL_…`); at most 50 variables, each one line of up to 32 KB. Entering them is described [below](#entering-variables). A [[linked database|Databases]] adds variables of its own (by default `DATABASE_URL`): they are listed with the database they come from, change only with the link, and the site cannot set variables of those names itself while the link exists.

### Changing between website and app

A site's kind can be changed on its page under **Settings → Kind** (`PUT /api/sites/{name}/kind`, MCP `change_site_kind`), by anyone who may change the site. Activity entry `site.kind`.

- **Website → app** (`{"kind": "app"}`): needs a linked repository and a server that can run apps. The app's settings start from the defaults and a build of the linked branch starts at once. Visitors keep seeing the live files **until the first version of the app answers** its address to check; a version that never answers leaves the files online ([going live](#going-live-without-downtime)). From the change on, files can no longer be uploaded.
- **App → website** (`{"kind": "static", "delete_data": true}`): the app stops and is deleted with its versions' images, its settings, its variables and **all the data it keeps**; the confirmation says how much that is, and the API refuses the change without `delete_data`. Visitors then see the version of files that was live before (the newest such one), else the newest version of files that is not a preview of a pull request (for example one restored from a backup), else "no content yet". If the web server cannot be switched, nothing changes and the app keeps running.
- **Versions of the other kind** stay in the list but cannot be made live (`409` with `"code": "site_kind"`, also for going back to one); the site page says why. Versions of files keep their previews on both kinds. Versions of an app have previews only while the site is an app; after changing back to an app they must be built again.
- **Refused while something of the old kind runs:** a build of the site, a version being made live, or a restore of the app's data (`409`, the answer says what to wait for). A build that started before and ends after the change publishes nothing into the new kind; its run fails and says so.

### Changing what a running app gets

A new port or new variables restart the live version **without downtime**, the same way a new version goes live: the live version's image starts a second time with the new settings next to the one that runs, and visitors move over once it answers on the address to check; the old one finishes its requests and stops 10 seconds later. If it does not answer in time (for example because a variable is wrong), nothing changes: the old settings stay, the app keeps running with them, and the answer says why. A change of the address to check, the seconds to wait, the Dockerfile or the kind of app restarts nothing. An app stopped on purpose stays stopped and starts with the new settings when it is started again; without a live version the settings are used by the first one that goes live. Previews of other versions run with the settings saved when they start.

If the stored variables cannot be read any more (the server's secret key was replaced, see [[Backup and Restore|Backup-and-Restore]]), the live app keeps running as it is, and the site page says so. Until all variables are entered again, new versions do not go live, going back and previews are refused, and other settings cannot be changed; the port is kept. Entering them again starts the app next to the running one as above.

### Data of an app

Every app has one folder for what it saves, **`/data`** inside the app: uploads, a SQLite database, caches. It is the app's, not a version's: a new version, going back, a restart of the app, the panel or the server keep it, and it is deleted only with the site or when the site [becomes a website](#changing-between-website-and-app).

- **Both versions use it during a switch.** While a new version starts next to the live one, and for 10 seconds after the switch, two versions of the app run with the same `/data`; a preview of another version uses it too while it runs. Apps must cope with that: open a database so that two processes may use it (SQLite in WAL mode does), and don't keep a lock file forever.
- **Limit.** The space it may take is limited (shown on the site page under **Settings → Stored data** as "12 MB of 1 GB used", with the number of files and folders, `GET /api/sites/{name}/app/data`). A new app gets its share of the room for apps' data on this server (at most 1 GB); administrators change it there (`PUT /api/sites/{name}/app/data` with `{"limit_bytes": n}`, at least 16 MB, never below what the app keeps). When it is full, writing fails in the app ("disk quota exceeded"); nothing else is affected. Files and folders are limited too (one per 16 KB of the limit, at least 1000).
- **Who sees it.** Everyone who sees the site sees how much it uses. Nobody but the app can read the files: not the panel, other apps or other users of the server. Files in `/data` cannot be run (`noexec`).
- **Backups.** It is backed up with the sites, and can be restored on the site page (**Stored data → Restore from a backup**; `GET /api/sites/{name}/app/data/backups`, `POST /api/sites/{name}/app/data/restore` with `{"target", "backup"}`): the app stops for a moment while the data is replaced. See [[Backup and Restore|Backup-and-Restore#the-data-of-apps]].

### Going live without downtime

Making a version of an app live (a new build, **Make live**, or going back):

1. The new version starts next to the live one.
2. The panel waits until it answers on the address to check, at most the seconds to wait.
3. It answers: the web server sends visitors to it. Requests already under way finish on the old version, which keeps running for 10 more seconds and then stops. Its image is kept, so going back starts it again.
4. It does not answer in time, or keeps crashing: nothing changes for visitors. The live version keeps serving, and the new one is stopped and marked **Didn't start** with the reason. It can be tried again.

Only one switch runs per site at a time. If the panel restarts while it waits, the new version is marked as not started ("interrupted by a restart") and the live one stays. The panel checks every 15 seconds that the live version of every app runs, and starts it again if the app service lost it; versions that are neither live nor in use as a preview are stopped (their images stay). Someone who stops an app on purpose (on the [site page](#the-site-page)) keeps it stopped.

### What visitors of an app see

| Situation | Answer |
|---|---|
| The live version runs | the app's answer. Requests up to 100 MB, WebSockets, answers that start within 5 minutes. The app gets the visitor's address in `X-Forwarded-For` and `X-Real-Ip`, the original `Host`, `X-Forwarded-Host` and `X-Forwarded-Proto`; such headers sent by the visitor are replaced or removed, never passed on. |
| The live version is stopped or does not run | `502` with "This site is not running right now." |
| No version is live yet | `503` with "This site has no content yet." |

### Previews of apps

The [preview](#previews) of a version of an app that is not live **starts it when someone opens the link**: the page says that it is starting and reloads by itself until the version answers. A preview without visits for 15 minutes is stopped again (its image stays). At most two previews of an app run at once; opening a third stops the one used longest ago. The preview of the live version is the live version. When versions are [kept no longer](#versions), their preview address goes at once; a version that still ran as a preview, or still served requests after a switch, is stopped as soon as that ends.

## Versions

Every publish creates a version. Its id starts with a UTC timestamp, for example `20260131T120000.000Z-ab12cd`, so ids sort by time.

The panel keeps the newest five versions of a site. Besides them it always keeps two more, however many versions were published after them without being made live:

- the **live version**, and
- the version **going back** would return to: the newest version older than the live one that was live itself.

Older versions are removed when a new one is published. So a burst of versions that are not live can push out older ones, but never what is live or the version you would roll back to.

**Previews of pull requests** ([below](#previews-of-pull-requests)) do not count against these five: each site keeps the newest preview of each pull request, for at most 10 pull requests (those built most recently), besides its normal versions. However many pull requests there are, they cannot push out the live version, the one to go back to or the newest normal versions. A preview that is made live becomes a normal version.

Making a version live is an atomic switch of a symlink (`current`), so visitors never see a half-written site, and no web server reload is needed. For apps, see [Going live without downtime](#going-live-without-downtime).

### Making a version live

- Web interface: pick a version in the site's version list.
- API: `POST /api/sites/{name}/rollback` with `{"release": "<id>"}`, or with no body to go back to the version before the live one.
- MCP: `make_version_live` with an optional `version`.

Going back with no id returns to the last version before the live one that was live itself: versions that were published without being made live, and never were live, are skipped. It fails with a conflict if there is no such version. Making an older version live does not delete newer ones; they remain until pruned.

### Getting an older version back from a backup

A version that is no longer kept on the server can still be in a backup, when the server makes [[scheduled backups|Backup-and-Restore#scheduled-backups-in-the-panel]]. Whoever may publish to a site may look for them and get one back:

- Web interface: on the site's page, **Versions → Older versions in backups** → **Look in backups**. It lists each version that is in a backup but not on the server, newest first, with the newest backup that holds it, its number of files and size. **Restore** gets one back. (The section is only there when backup targets are set up.)
- API: `GET /api/sites/{name}/backup-versions`, then `POST /api/sites/{name}/backup-versions/restore` with `{"target", "backup", "version"}` (see [[API|API#sites]]).
- MCP: `list_site_versions_in_backups`, then `restore_site_version_from_backup`.

A restored version is added as a **new version that is not live**, exactly like a version published with `live: false`: it gets a new id, nothing on the server is overwritten, and visitors keep seeing the live version until you make it live as above. Its entry says which version it was restored from (`restored_from`), and that version is no longer offered. Like any new version it counts toward the five that are kept, so restoring can push out the oldest kept one (which a backup then offers in turn).

Looking through the backups connects to every backup target and can take a while. The files that come back are checked like an upload: only files and folders (no links), every name stays inside the version, and the limits of an archive apply. A target that cannot be reached is reported and the others are still listed; so is a target where some backups could not be read through (versions in them may be missing). One look through the backups and one restore run per site at a time; a second one is told to wait until the first is done.

Only the versions published **since the site was created** are offered. A site name can be used again after a site is deleted, and the backups still hold the versions of the earlier site under that name: they are not offered to the new site, not even to admins. Sites from panels too old to have kept the time they were created offer their versions in backups only to admins (signed in, or with an unrestricted write token).

### Leaving a site out of backups

A site that is built again from its repository anyway does not need to be
in backups. On the site's page, **Settings → Backups** → **Leave out of backups**
leaves its files out of every backup made from now on, so its versions
cannot be brought back from there; backups made before keep what they
hold. Switch it off to back it up again from the next backup on. The switch
is only there when a backup target backs up sites and you may change the
site (its owner and admins; not a read-only token), and on a site that is
left out already, so it can be taken in again. At most 10,000 sites can be
left out. Switching
it on asks first; switching it off happens at once. While a site is left out,
**Older versions in backups** says so: it can only offer versions from
backups made before. The activity log notes the change
(`site.backup_excluded`).

- API: `PUT /api/sites/{name}/backup` with `{"excluded": true}` or `false`; the site's `backup_excluded` shows the state and `backup_exclusion_offered` whether the switch applies (see [[API|API#sites]]).
- MCP: `set_site_backup_excluded` (see [[MCP|MCP#backups]]).
- See also [[Backup and Restore|Backup-and-Restore#what-is-backed-up]].

## Previews

Every kept version, live or not, can be opened on an address of its own once an administrator has set a **domain for previews** (Settings → Sites → Preview addresses; see [[Configuration|Configuration]]). Without it, versions can still be published without making them live, but they have no address.

- **Address:** `https://<label>.<preview domain>/`. The label is 26 lowercase letters and digits derived with a secret of this panel from the site name and the version id (130 bits); it reveals neither and cannot be guessed. The site's versions list, the API (`versions[].preview_url`), MCP and the GitHub Action give the full link.
- **The link carries a key** (`?ownpanel-preview=…`, 160 bits). Opening the link stores the key in a cookie for that one address (7 days) and removes it from the address bar; without the key the preview answers `403`. The key is needed because the address alone is not secret: with public certificates, every opened preview's name is published in the certificate logs.
- **Anyone with the link** can open the version. Share it only with people who should see it.
- Answers carry `X-Robots-Tag: noindex, nofollow`.
- A preview disappears when its version is removed (pruned or the site deleted); its address then answers `404` "Unknown preview.". Addresses stay the same across restarts and when the preview domain changes only the domain part changes; a backup restored without its `secret.key` gives every version a new address.
- **Certificates** are obtained only when a preview is opened for the first time, one per opened version, and only after the web server asked the panel that this exact name is a kept version. Names below the preview domain that are not previews get no certificate. See [[Security|Security]].
- The preview domain and everything below it are reserved: no site, redirect, panel domain or mail server name may be below it.

## Previews of pull requests

A site linked to a GitHub repository builds every pull request against its branch as a version that is **not live**, with its own [preview address](#previews), and the panel posts the address on the pull request ([[GitHub|GitHub#pull-requests]]). Visitors keep seeing the live version.

- **On by default** for pull requests from the same repository; switch it off with **Pull requests** in the Source section of the site page (`PUT /api/sites/{name}/source/previews`, MCP `set_site_pull_request_previews`). Who may change the site may change it. Linking the site anew keeps the choice.
- **Pull requests from forks** are built only with **Also from forks** on (off by default), and then without the site's variables and with an empty cache of their own ([[GitHub|GitHub#pull-requests-from-forks]]).
- Every new commit of the pull request builds a new preview that replaces the previous one: **one preview per pull request**. Its address changes with every build.
- **Closing or merging** the pull request removes its preview. The live version and the one to go back to are never removed; a preview someone made live stays as a normal version.
- The versions list marks such versions **Preview of pull request #n**; the Builds tab has **Open preview** on the pull request's newest run.
- **The link on the pull request:** with the key for private repositories; for public repositories a link to the run in the panel, where whoever may see the site finds the preview's link ([[GitHub|GitHub#who-sees-the-preview-link]]).
- A failed build of a pull request changes nothing; its comment on GitHub says that it failed.
- Without a [domain for previews](#previews), pull requests are still built, but their versions have no address.

## Source: repository and branch

A site can be linked to a **repository and branch** its code comes from, with **publish on push** on or off, and optionally a **folder** of the repository the site is in. On the site page, **Settings → Source** shows the repository (with a link to it), the branch, the folder, whether a push publishes, and who linked it; **Link a repository** or **Change** opens a dialog to choose the repository, one of its branches and the folder, **Unlink** removes the link.

A push to the linked branch is recorded as a run of the site and built with the site's [build settings](#build-settings) ([above](#building-from-the-linked-repository)). On a server without the build environment, runs wait: the answers of the API and MCP say so with `"publishing_available": false`, and you publish files as before.

- **Where repositories come from:** a GitHub account or organisation connected under Settings → Connected services → GitHub ([[GitHub|GitHub]]), or **any Git repository by its address** with a deploy key the panel makes for the site ("Other Git host" in the dialog, [[Git repositories|Git-Repositories]]). The panel keeps GitHub's numeric id of the repository, so a renamed repository stays linked; the name shown is refreshed whenever the panel sees the repository.
- **Who may link:** linking (and changing the branch or publish on push, which links anew) needs the same rights as changing the site (its owner or an administrator, a `write` token, a token limited to sites only for its sites) **and** the repository must be usable by that person: only administrators may use the connected repositories. A member therefore cannot link their site to an organisation's repository; to them those repositories do not exist. Members see a link an administrator made on their site and may unlink it.
- **Checks:** the panel asks GitHub, as the connection, whether the repository is still shared with the panel and whether the branch exists, and refuses otherwise. Branch names follow Git's rules: at most 255 characters, no spaces or control characters, none of `~ ^ : ? * [ \`, no `..`, `//` or `@{`, no leading `-` or `/`, no part starting with `.` or ending in `.lock`, not `@` or `HEAD`.
- **Status:** `linked`; `connection_missing` (the GitHub connection or its installation was removed: link again or unlink); `suspended` (access is paused on GitHub); `repository_missing` (the connection no longer sees the repository); `unchecked` (GitHub could not be asked; `problem` says why).
- **Pull requests** against the branch are built as previews (on by default, see [above](#previews-of-pull-requests)); the Source section shows which ("Pull requests: previews", "…, also from forks", "no previews").
- A site has at most one source. Deleting the site deletes its link; a new site of the same name starts without one. Linking and unlinking appear in the activity log (repository, branch, folder and publish on push; never a token).
- **Repositories by address** follow their own rules: anyone who may change the site may link it (members too), the person confirms the server's key, adds the deploy key and the notification address at the Git host, and the status is `linked`, `not_checked`, `access_failed` or `host_key_changed`. See [[Git repositories|Git-Repositories]].

### Sites in a folder of a repository (monorepos)

Several sites can come from one repository, each from its own folder, as in a monorepo with `apps/web` and `apps/docs` next to shared packages in `packages/`. Enter the folder when you link the site (leave it empty when the repository is just this site).

- **Builds run from the top of the repository**, so a workspace installs as a whole (its lock file and the packages the site uses from `packages/` are there). The **folder with the finished site** in the build settings is inside the site's folder: `dist` for a site in `apps/web` publishes `apps/web/dist`, `.` publishes all of `apps/web`.
- **The suggested settings** look into the folder and at the top of the repository. When the folder is a package of a workspace there (`pnpm-workspace.yaml`, or `workspaces` in the top `package.json` for npm and Yarn), the suggestion installs the whole workspace and builds only the site's package and the workspace packages it depends on: with Turborepo when the repository uses it (`corepack pnpm exec turbo run build --filter=<package>`), else with the package manager (`corepack pnpm --filter <package>... run build`, `npm run build --workspace=<package>`, `yarn workspace <package> run build`). npm and Yarn do not build the packages the site depends on first; the suggestion says so. A folder that is a project of its own (with its own lock file) gets a command that starts with `cd <folder>`. The package manager and its lock file come from the top of the repository; the Node.js version from the folder, else from the top.
- **pnpm** is taken from Corepack in the build environment, in the version the repository names in `packageManager` (pnpm 11 works), and kept in the site's build cache. Builds have `pnpm` on their search path, so tools that call it themselves, like Turborepo, find it.
- **Folder names** are checked strictly: a path inside the repository like `apps/web`, made of letters, digits, `.`, `_` and `-` with `/` between folders; no leading `/`, no `.` or `..`, no part starting with `-`, not inside `.git`, at most 8 levels and 200 characters. For a GitHub repository the panel asks GitHub whether the folder exists on the branch when you link; for other Git hosts that shows when settings are suggested (the panel cannot read the repository before its deploy key is added) or with the first build.
- **Every push builds the site**, also one that changes only other folders: whether a change reaches the site through a shared package cannot be told safely from the files that changed.

## Recognised kinds of sites

**Set up the build** or **Settings → Build → Change** on the site page (and `GET /api/sites/{name}/build-settings/proposal`, MCP `propose_site_build_settings`) looks at the newest commit of the linked branch, recognises how the site is made and proposes a build command, the folder with the finished site and the build environment, with notes on what to check. A site without saved settings gets the proposal filled in when the dialog opens. The proposal is a starting point you confirm or change; nothing is saved until you do.

| Kind | Recognised by | Proposed folder | Built on this server |
|---|---|---|---|
| Next.js | `next` in `package.json`, `next.config.*` | `out` (or `distDir`) | only with `output: 'export'` in the Next.js configuration; without it the proposal says so |
| Astro | `astro` in `package.json`, `astro.config.*` | `dist` (or `outDir`) | yes |
| Eleventy | `@11ty/eleventy` in `package.json`, `.eleventy.js`, `eleventy.config.*` | `_site` (or the `output` folder) | yes |
| Vite | `vite` in `package.json`, `vite.config.*` | `dist` (or `build.outDir`) | yes |
| Hugo | `hugo.toml`/`.yaml`/`.json`, or a `config.toml` with Hugo settings | `public` (or `publishDir`) | not yet: build elsewhere and publish the result |
| Jekyll | `_config.yml` and a `Gemfile` that uses Jekyll | `_site` (or `destination`) | not yet: build elsewhere and publish the result |
| Plain HTML | `index.html` and no build script | the files as they are | nothing to build |

- **Package manager:** taken from the lock file (`package-lock.json`, `pnpm-lock.yaml`, `yarn.lock`) or the `packageManager` field of `package.json`. npm, pnpm and Yarn are supported; a site that uses Bun is built with npm, with a note. Without a lock file, packages are installed fresh on every build, and the proposal says so.
- **Node.js version:** taken from `.nvmrc`, `.node-version` or `engines.node` in `package.json`. If the server does not offer that version, the closest newer one (or else the newest) is proposed, with a note.
- **When several kinds are found** (an Astro site with an Eleventy configuration, say), the proposal follows the more specific one and names the others so you can check.
- **What is read:** the panel downloads the commit once (at most 256 MB, within 2 minutes) and keeps only the plain files at the top of it and at the top of the site's folder (up to 1 MB each) in a temporary folder, which it removes afterwards. Of those, only a few small ones are read, each up to a size limit. Configuration files are read as text, never run, so a setting that is computed in the configuration is not seen; links are ignored.

### Build settings

Each site has its own build settings, kept apart from its link to a repository (unlinking keeps them). Change them on the site page under **Settings → Build** (or **Set up the build** at the top, before the first build), with `PUT /api/sites/{name}/build-settings` or MCP `set_site_build_settings`. Until they are saved, runs of the site fail and ask for them.

- **Variables** are stored encrypted as a whole. Values of **secret** variables are never shown again, in the web interface, the API or MCP: only their names. To keep a stored value, save the variable without a value; to change it, enter a new one. Changes appear in the activity log with the variable names only. Entering them is described [below](#entering-variables).

| Setting | Rule |
|---|---|
| Build command | Up to 16 KB of text; lines run one after another, at the top of the repository (also for a site in a folder), and the build stops at the first failing one. No control characters except tabs and line breaks. Empty means the folder is published as it is. |
| Folder with the finished site | A folder inside the source (`dist`, `public/site`, `.`), inside the site's folder when it has one: no absolute path, no `..`, at most 255 characters. |
| Build environment | One of the environments this server offers (Node.js 22 and 24 today). |
| Environment variables | Up to 100; names of capital letters, digits and `_`, not starting with a digit; values up to 32 KB, 256 KB together. Secret values must be at least 4 characters long and are hidden as `***` in the build log. |

Some variable names are refused because the build environment sets them itself or because they would change what runs before your command does: `PATH`, `HOME`, `PWD`, `OLDPWD`, `TMPDIR`, `IFS`, `ENV`, `BASH_ENV`, `SHELLOPTS`, `PS4`, `CDPATH`, `GCONV_PATH`, everything starting with `LD_` and everything starting with `OWNPANEL_`. To use a different search path for programs, set it in the build command itself.

### Entering variables

The variables of a build and those of a running app are entered the same way on the site page:

- **From the repository:** when the site is linked and the repository has an example file of variables (`.env.example`, `.env.sample`, `.env.template`, `.env.dist`, `example.env` or `.env.local.example`, in the site's folder, else at the root), the names in it that are not set yet are added as empty rows, marked with the file (in the build settings once the repository was looked at: for a site without build settings when the dialog opens, otherwise with **Suggest from the repository**). Only the names are read, never the values in the file. Rows from it left empty are not saved. The build settings proposal lists the names too (`env_example`, MCP `propose_site_build_settings`).
- **Pasting:** pasting `API_KEY=abc` into a name field, or several such lines into any field, adds them as variables; a name that is already there gets the new value. One line pasted into a value field stays that value, also one with `=` in it.
- **A file:** a file in that form (such as `.env`) can be chosen; it is read in the browser and its variables are added the same way. Nothing is sent until you save.
- **As text:** the list can be switched to text, one `NAME=value` per line, like a file. A stored secret shows as `NAME=` with nothing after it, which keeps its value. A removed line removes the variable; a name may appear only once.

In all of them, empty lines and lines starting with `#` are skipped, `export ` before a name is allowed, values in single quotes are taken as they are and values in double quotes understand `\n`; a value must stay on one line.

## Deleting

`DELETE /api/sites/{name}` (MCP: `delete_site`, which also needs `confirm_name` equal to the name) stops serving the site, then removes all its files and versions; for an app, also its versions in the app service and its data (`/data`; `GET /api/sites/{name}/app/data` tells how much that is, and the web interface says it before you confirm). This cannot be undone. If the web server cannot be updated at that moment, the files are removed by the next successful update; a new site of the same name always starts empty. Access tokens limited to certain sites cannot delete sites, and the site name is removed from the lists of tokens that named it.

A user who still owns sites cannot be deleted; delete the sites first (there is no way to change a site's owner; see [[Users and Access|Users-and-Access]]).

## When the web server is behind

If the database change is saved but Caddy could not be updated (for example, Caddy is down), the API answers `502` with "saved, but the web server could not be updated yet". The background loop keeps retrying every few seconds and then every 30 seconds ([[Architecture|Architecture]]).
