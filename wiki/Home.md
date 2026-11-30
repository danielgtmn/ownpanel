# ownpanel

ownpanel is an open-source, self-hosted hosting panel. You run it on your own server; it serves your web sites and manages the pieces around them.

What it does today:

- **Static sites with automatic HTTPS.** Point a domain at the server, create a site for it, and the certificate is requested automatically.
- **Versions and going back.** Every publish creates a new version and makes it live. Earlier versions are kept, and you can switch back at any time.
- **Users and access tokens.** Admins and members sign in to a web interface. Scripts, CI and AI agents use access tokens that can be read-only and limited to some sites.
- **One-command install and a setup wizard.** The installer sets up the panel and Caddy on a fresh server; in the browser you create the first account and choose the panel's own domain. Stable releases and nightly builds; updates with one click in the panel, with a backup first and an automatic rollback.
- **DNS at Hetzner.** Add or remove domains at Hetzner, edit their DNS records, check whether a domain points at the server, and fix it with one click.
- **Redirects.** Choose whether a site lives at `example.com` or `www.example.com`, redirect old paths, or send a whole domain to another address.
- **E-mail.** Its own mail server: mailboxes for mail programs, forwarding, signed outgoing mail, spam checks, DNS records set up for you, and limits that stop a hijacked mailbox from sending.
- **GitHub connection.** Administrators connect a GitHub account or organisation in a few clicks: the panel creates its own app on GitHub and sees the repositories you choose. Publishing from them on push is planned.
- **MCP for AI agents.** The same operations are available as tools for AI assistants such as Claude Code, under the same permission rules.

## Status

ownpanel is **early and not production-hardened**. The core idea works for static sites, but expect rough edges. The installer has been tested on one real server and in containers (see [[Roadmap|Roadmap]]). Read [[Security|Security]] for the known gaps before you expose it to the Internet.

**E-mail is new.** It works end to end in tests between servers, but has not run on a public server yet; see [[E-Mail|E-Mail]] for what your hosting provider must allow. **Apps are planned, not built.**

## Pages

Start here:

- [[Getting Started|Getting-Started]]: run ownpanel on your machine, create the first admin and the first site
- [[Installation|Installation]]: install, update and uninstall on a Linux server with systemd
- [[Configuration|Configuration]]: all command-line flags and the data directory

Using it:

- [[Sites and Publishing|Sites-and-Publishing]]: sites, domains, archives, versions
- [[Databases|Databases]]: PostgreSQL databases next to the apps, linked to app sites
- [[App Templates|App-Templates]]: ready-made apps (web analytics, a feed reader, …) set up in one step
- [[Users and Access|Users-and-Access]]: roles, sign-in, access tokens, activity log
- [[DNS|DNS]]: connect Hetzner, manage domains and records, point domains at the server
- [[GitHub|GitHub]]: connect GitHub accounts and organisations
- [[Git repositories|Git-Repositories]]: link a site to any Git repository with a deploy key
- [[Redirects|Redirects]]: main address with or without www, path and domain redirects
- [[E-Mail|E-Mail]]: mailboxes, forwarding, mail programs, DNS records, limits
- [[MCP|MCP]]: connect AI agents
- [[API|API]]: the HTTP API
- [[Backup and Restore|Backup-and-Restore]]: back up and restore a server

Background:

- [[Security|Security]]: what is protected how, and what is not
- [[Architecture|Architecture]]: components and how they fit together
- [[Development|Development]]: build, test and contribute
- [[Roadmap|Roadmap]]: what is done, what is next

The source is at <https://github.com/danielgtmn/ownpanel>.
