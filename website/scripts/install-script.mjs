// Puts the installer of the latest stable release at public/install.sh, so the
// site serves it at /install.sh, and records the release in
// src/generated/install.json for the pages.
//
// Why the stable release and not install.sh from this checkout: the installer
// on main may already expect files of the next release, while
// https://ownpanel.dev/install.sh installs the latest stable release. The copy
// at the release's tag is the one that was packaged into that release
// (scripts/package.sh copies install.sh from the tagged commit), so installer
// and archive always match. Releases themselves only publish the archives and
// checksums.txt, so the file is taken from the tag.
//
// The build fails when the release or the file cannot be fetched: a site
// without its installer must not go out. For a build without network access
// set OWNPANEL_INSTALL_SH to a local file (for example ../install.sh); the
// pages then say which file was used.
import { mkdir, readFile, writeFile } from 'node:fs/promises';

const repo = 'danielgtmn/ownpanel';
const out = new URL('../public/install.sh', import.meta.url);
const meta = new URL('../src/generated/install.json', import.meta.url);
const maxBytes = 1024 * 1024;

async function get(url, accept) {
  const headers = { Accept: accept, 'User-Agent': 'ownpanel-website-build' };
  if (process.env.GITHUB_TOKEN && url.startsWith('https://api.github.com/')) {
    headers.Authorization = `Bearer ${process.env.GITHUB_TOKEN}`;
  }
  const res = await fetch(url, { headers, redirect: 'follow', signal: AbortSignal.timeout(30_000) });
  if (!res.ok) throw new Error(`${url} answered ${res.status}`);
  return res;
}

function check(script, from) {
  if (script.length > maxBytes) throw new Error(`${from} is larger than ${maxBytes} bytes`);
  if (!script.startsWith('#!/usr/bin/env bash\n')) throw new Error(`${from} does not start with the bash line`);
  if (!/\n\s*main "\$@"\n/.test(script)) throw new Error(`${from} does not end by calling main`);
}

let script;
let info;
const local = process.env.OWNPANEL_INSTALL_SH;
if (local) {
  script = await readFile(local, 'utf8');
  check(script, local);
  info = { version: null, source: local };
  console.warn(`install.sh: using the local file ${local}, not the latest stable release`);
} else {
  const release = await (await get(`https://api.github.com/repos/${repo}/releases/latest`, 'application/vnd.github+json')).json();
  const tag = release.tag_name;
  // releases/latest never returns a prerelease such as the nightly; check the
  // tag anyway before it goes into an address.
  if (typeof tag !== 'string' || !/^v\d+\.\d+\.\d+$/.test(tag) || release.prerelease || release.draft) {
    throw new Error(`the latest release has an unexpected tag: ${JSON.stringify(tag)}`);
  }
  const url = `https://raw.githubusercontent.com/${repo}/${tag}/install.sh`;
  script = await (await get(url, 'text/plain')).text();
  check(script, url);
  info = { version: tag, source: url };
  console.log(`install.sh: the installer of ${tag} (${script.length} bytes)`);
}

await writeFile(out, script, { mode: 0o644 });
await mkdir(new URL('.', meta), { recursive: true });
await writeFile(meta, JSON.stringify(info, null, 2) + '\n');
