# ownpanel

ownpanel is an open-source, self-hosted hosting panel. You run it on your own server; it serves your web sites and apps and manages the pieces around them.

What it does today:

- **Static sites with automatic HTTPS.** Point a domain at the server, create a site for it, and the certificate is requested automatically.
- **Versions and going back.** Every publish creates a new version and makes it live. Earlier versions are kept, and you can switch back at any time. A version can also be published as a preview first, on an address of its own.
- **Builds from repositories.** Link a site to a GitHub repository or any Git server, a branch and optionally a folder: every push is built on the server in an isolated build environment and published, with previews for pull requests on GitHub.
- **Apps in containers.** A site can run a program of its own, built from its `Dockerfile` or recognised as Astro (Node adapter) or Next.js, isolated from the panel and from each other, with zero-downtime switching, variables and a data folder.
- **Users and access tokens.** Admins and members sign in to a web interface. Scripts, CI and AI agents use access tokens that can be read-only and limited to some sites.
- **One-command install and a setup wizard.** The installer sets up the panel, Caddy, the mail server and the isolated environments for builds and apps on a fresh server; in the browser you create the first account and choose the panel's own domain. Stable releases and nightly builds; updates with one click in the panel, with a backup first and an automatic rollback.
- **DNS at Hetzner.** Add or remove domains at Hetzner, edit their DNS records, add common records from templates with a preview of the changes, check whether a domain points at the server, and fix it with one click.
- **Redirects.** Choose whether a site lives at `example.com` or `www.example.com`, redirect old paths, or send a whole domain to another address.
- **E-mail.** Its own mail server: mailboxes for mail programs, forwarding, signed outgoing mail, spam checks, DNS records set up for you, and limits that stop a hijacked mailbox from sending.
- **Groupware.** Mailbox accounts with a page of their own, filters and out-of-office, shared mailboxes, calendars and contacts with sharing, invitations and free/busy, and rooms and equipment that answer invitations.
- **GitHub connection.** Administrators connect a GitHub account or organisation in a few clicks: the panel creates its own app on GitHub and sees the repositories you choose; sites linked to them are built and published on every push.
- **Offsite backups.** Encrypted, incremental backups to S3 or SFTP, scheduled in the panel, and restoring a whole server, a site version or a mailbox.
- **Two-factor sign-in** with an authenticator app and backup codes.
- **MCP for AI agents.** The same operations are available as tools for AI assistants such as Claude Code, under the same permission rules; connectors sign in with OAuth.

## Status

The installer and the updater have been tested on one real server (Ubuntu 24.04, amd64) and in containers (see [[Roadmap|Roadmap]]); try it on a throwaway machine first. Read [[Security|Security]] for what is protected how, and the known gaps, before you expose it to the Internet.

**E-mail** works end to end in tests between servers, but has not run on a public server yet; see [[E-Mail|E-Mail]] for what your hosting provider must allow. Webmail and databases for apps are planned.

## Pages

Start here:

- [[Getting Started|Getting-Started]]: run ownpanel on your machine, create the first admin and the first site
- [[Installation|Installation]]: install, update and uninstall on a Linux server with systemd
- [[Configuration|Configuration]]: all command-line flags and the data directory

Using it:

- [[Sites and Publishing|Sites-and-Publishing]]: sites, domains, archives, versions, builds and apps
- [[GitHub Action|GitHub-Action]]: publish a folder from a GitHub workflow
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
- [[E-Mail architecture|E-Mail-Architecture]]: how the mail server is built
- [[Groupware architecture|Groupware-Architecture]]: mailbox accounts, calendars, contacts and sharing
- [[Development|Development]]: build, test and contribute
- [[Roadmap|Roadmap]]: what is done, what is next

The source is at <https://github.com/danielgtmn/ownpanel>.
