# website

The ownpanel.dev site: a landing page and an install page, built with Astro
as plain static files (`output: "static"`, no adapter, no server code). Any
static host can serve `dist/`, ownpanel itself included. No tracking, no
cookies, no fonts or scripts from other servers (Geist is served from the site).

## Build

Node and npm are pinned in `.nvmrc` and `package.json` (`engines`,
`packageManager`).

```sh
export NVM_DIR="$HOME/.nvm"; . "$NVM_DIR/nvm.sh"   # on the maintainer's machine
cd website
nvm use
npm ci
npm run build        # writes dist/
npm run preview      # serves dist/ on http://localhost:4321
```

`npm run build` first runs `scripts/install-script.mjs` (see below), then
`astro check` and `astro build`. It needs network access to GitHub. Without
it, `OWNPANEL_INSTALL_SH=../install.sh npm run build` uses a local installer
instead (the install page then shows no version); do not publish such a build.

CI builds the site in the `website` job of `.github/workflows/ci.yml` when
something under `website/` changes. That job is not a required check, and
changes under `website/` do not run the Go, web or build jobs and do not
publish a nightly (`release.yml` only reacts to files of the release).

## `/install.sh`

The site serves the installer at `https://ownpanel.dev/install.sh`. It is
**the installer of the latest stable release**, not the one on `main`:
`scripts/install-script.mjs` asks GitHub for the latest release
(`releases/latest`, which never returns the nightly), checks that its tag looks
like `vX.Y.Z`, downloads `install.sh` at that tag and checks that it is a
complete bash script. `scripts/package.sh` packs `install.sh` from the same
commit into the release archives, so the file is byte for byte the one inside
the release, and installer and release always match. The copy on `main` may
already expect files of the next release. The build fails when the release or
the file cannot be fetched, so the site never goes out without its installer.
The file is not committed (`public/install.sh` is ignored).

The command on the pages stays the one from `README.md` and
`wiki/Installation.md` (`raw.githubusercontent.com/.../main/install.sh`); the
install page offers the site's copy as an alternative.

**Content type.** `install.sh` is a plain text file. Caddy (and so ownpanel)
sends `application/x-sh` where the server's `/etc/mime.types` knows `.sh`
(Debian and Ubuntu with the `media-types` package), and otherwise sniffs it
as `text/plain; charset=utf-8`. Both work with `curl | bash`; no header has to
be configured. Another static host should send `text/plain; charset=utf-8` or
`application/x-sh` for `/install.sh`.

**After a release.** The `Website` workflow builds and publishes the site
again after every stable release, so `/install.sh` follows it.

## Publishing to ownpanel.dev

The site is hosted with ownpanel. Nothing is published until the maintainer
sets it up; until then the `Website` workflow skips itself.

1. In the panel on the server that should host it, create the site
   **`ownpanel-dev`** with the domains **`ownpanel.dev`** and
   **`www.ownpanel.dev`**, and point both at the server (DNS → "point here",
   or A/AAAA records at the provider). Optionally add a redirect so one of the
   two is the main address.
2. Create an access token with **write** access **limited to the site
   `ownpanel-dev`** (Access tokens, the key in the sidebar). It can publish to that site and
   nothing else.
3. In the GitHub repository (Settings → Secrets and variables → Actions):
   - variable **`OWNPANEL_PANEL`**: the panel's address, e.g.
     `https://panel.example.com`;
   - secret **`OWNPANEL_TOKEN`**: the token from step 2;
   - variable **`OWNPANEL_SITE`** only if the site has another name than
     `ownpanel-dev`.

   The job runs in the GitHub environment `website`, so the secret can also be
   stored there and protected with reviewers or a branch rule.
4. Run the `Website` workflow by hand once (Actions → Website → Run workflow).

From then on `.github/workflows/website.yml` publishes on every change under
`website/` on `main`, after every stable release, and by hand. It builds the
site and uploads `website/dist` with this repository's own action
(`actions/publish`), which makes the new version live at once.

**Alternative: let the server build it.** Once sites can be built from a
folder of a repository (#146), the server can build the site itself instead:
link the site `ownpanel-dev` to this repository with the folder `website`,
build command `npm ci && npm run build`, output `dist`, and drop the token and
the workflow's variables. The build needs network access to GitHub for
`/install.sh` (builds on ownpanel can reach the Internet), and a rebuild after
each stable release (Build now, or a push).

## Content

- Pages: `src/pages/index.astro` (landing page), `src/pages/install/`
  (install page), `404.astro`, `sitemap.xml.ts`. Addresses and the install
  command are in `src/site.ts`.
- Legal pages, in German: `src/pages/imprint/` (Impressum) and
  `src/pages/privacy/` (Datenschutzerklärung), linked in the footer of every
  page. The identity and contact details are the same as on gietmanic.com and
  danielgtmn.com and change together with them. The privacy page describes
  what this site does (no cookies, nothing from other servers, no access log in
  Caddy, the hosting provider): when that changes, change the page with it.
- Only claim what is on `main`. Features that are on `main` but not yet in a
  stable release carry the **Nightly** mark (`nightly: true` in
  `index.astro`, and "in the nightly build for now" on the install page):
  previews, builds from repositories, shared mailboxes with calendars and
  contacts. Remove the marks when a stable release contains them. Planned
  things (apps in containers, webmail) are marked as planned.
- Text describes what ownpanel does for a person; names like Caddy, Debian or
  MCP appear where that is what a self hoster looks for.
- Screenshots in `src/assets/screens/` (light and dark, 1440×900) were taken
  from a local ownpanel with made up sites and domains. Astro turns them into
  AVIF and WebP in three widths with a PNG fallback. To replace one, keep the
  file name and size. `public/og.png` (1200×630) was made from the dark
  screenshot of the list of sites with the page's heading.
