# Roadmap

This page separates what exists from what is only planned. Planned items are intentions, not promises, and have no dates.

## Done

- **Static sites** with automatic HTTPS, served by Caddy; versions, making an older version live, deleting ([[Sites and Publishing|Sites-and-Publishing]]).
- **Preview versions:** publish without making a version live, open every version on an address of its own, make it live with one click ([[Sites and Publishing|Sites-and-Publishing#previews]], [#14](https://github.com/danielgtmn/ownpanel/issues/14)).
- **Users and access tokens:** admins and members, sign-in sessions, read-only and site-limited tokens, an activity log ([[Users and Access|Users-and-Access]]).
- **Web interface** for all of the above.
- **MCP** for AI agents, with the same permission rules, including DNS records and "point to this server" ([[MCP|MCP]]).
- **DNS with Hetzner:** add and delete domains, edit records, domain status, "point to this server" ([[DNS|DNS]]).
- **Redirects:** main address with or without www, path redirects, whole-domain redirects ([[Redirects|Redirects]]).
- **First-run setup wizard** in the browser and a Settings page for the panel's domain and the server's addresses ([[Getting Started|Getting-Started]]).
- **Backups** with a command, and a documented restore ([[Backup and Restore|Backup-and-Restore]]); offsite backups below.
- **Installer** for Debian and Ubuntu with upgrade and uninstall, stable releases from the `release` branch and a nightly build of every change to `main` ([[Installation|Installation]]).
- **E-mail** with its own mail server: receiving, mailboxes for mail programs, sending with signatures, forwarding, spam checks, DNS records, limits and mail health ([[E-Mail|E-Mail]], [[E-Mail architecture|E-Mail-Architecture]]).
- **Navigation by domain:** a sidebar with one entry per domain that bundles its site, DNS and redirects.
- **GitHub connection:** administrators connect accounts and organisations through an app the panel creates on GitHub, and see their repositories ([[GitHub|GitHub]], [#107](https://github.com/danielgtmn/ownpanel/issues/107)).
- **Sites from a repository:** link a site to a GitHub repository or any Git server (deploy key), a branch and optionally a folder (monorepos); every push is built on the server in an isolated build environment and published, with logs, **Build now** and, for GitHub repositories, previews for pull requests ([[Sites and Publishing|Sites-and-Publishing]], [[Git repositories|Git-Repositories]], [#55](https://github.com/danielgtmn/ownpanel/issues/55)). Publishing from a GitHub Action works too ([[GitHub Action|GitHub-Action]]).
- **Apps in containers**, first version: sites that run as a server program, built from their `Dockerfile` (also one in a folder of a monorepo, chosen from those in the repository) or recognised as Astro with the Node adapter or Next.js; isolated from the panel and from each other, with zero-downtime switching, variables and secrets, a data folder of their own and live output ([[Sites and Publishing|Sites-and-Publishing#sites-that-run-as-an-app]], [#32](https://github.com/danielgtmn/ownpanel/issues/32)). A site can change between files and app.
- **Entering variables** of builds and apps by pasting, from a `.env` file, as text, and from the repository's `.env.example` ([[Sites and Publishing|Sites-and-Publishing#entering-variables]]).
- **Offsite backups:** encrypted, incremental backups to S3 or SFTP, scheduled in the panel, with a recovery key, a choice of what each target holds, and restoring a whole server, a site version or a mailbox ([[Backup and Restore|Backup-and-Restore]]).
- **Groupware** on the mail server, first version: mailbox accounts with a page of their own, filters and out-of-office, shared mailboxes, calendars and contacts with sharing, invitations and free/busy inside an organisation and to the outside, rooms and equipment that answer invitations, and AI programs connected per mailbox ([[E-Mail|E-Mail]], [[Groupware architecture|Groupware-Architecture]], [#84](https://github.com/danielgtmn/ownpanel/issues/84)).
- **Two-factor sign-in** with an authenticator app and backup codes, and **MCP connectors that sign in with OAuth** ([[Users and Access|Users-and-Access]], [[MCP|MCP]]).
- **DNS** record templates with a preview of the changes, and domains whose DNS is managed elsewhere ([[DNS|DNS]]).
- **Updates** from the panel (Settings → Updates, optionally automatic) or with `update.sh`, with a backup first and an automatic rollback ([[Installation|Installation#updating]]).

## Next

The live plan is the **[roadmap board](https://github.com/users/danielgtmn/projects/5)**. It sorts every issue into *Now*, *Next* and *Later* and by area. Planned releases are [milestones](https://github.com/danielgtmn/ownpanel/milestones). Planned next, among others:

- **Apps:** databases and app templates ([#237](https://github.com/danielgtmn/ownpanel/issues/237)), a real monorepo of server-rendered Astro sites as a test ([#148](https://github.com/danielgtmn/ownpanel/issues/148)), starting a build from a secret address ([#154](https://github.com/danielgtmn/ownpanel/issues/154)).
- **Sites:** contact forms for static sites ([#153](https://github.com/danielgtmn/ownpanel/issues/153)).
- **E-mail:** webmail ([#30](https://github.com/danielgtmn/ownpanel/issues/30)), virus scanning, reports from receivers about your mail, outgoing encryption policies (MTA-STS, DANE), changing signing keys, a daily blocklist check ([#21](https://github.com/danielgtmn/ownpanel/issues/21)).
- **DNS:** providers besides Hetzner ([#18](https://github.com/danielgtmn/ownpanel/issues/18)).

All planned work is tracked as [issues](https://github.com/danielgtmn/ownpanel/issues), labelled by area (`area: web`, `area: email`, `area: dns`, …).

## Open items

- **The installer and the updater have been tested on one real server** (Ubuntu 24.04, amd64; [#6](https://github.com/danielgtmn/ownpanel/issues/6)) and in containers. Try it on a throwaway machine first.
- **No per-site system users or quotas for sites of files:** all their files belong to one user (apps and builds are isolated and limited).
- **Sign-in throttling** trusts `X-Forwarded-For` from local connections.
- **Only Hetzner** is supported as a DNS provider ([#18](https://github.com/danielgtmn/ownpanel/issues/18)).
- **E-mail has not run on a public server yet:** sending and receiving were tested between servers in containers.
- Details on known gaps: [[Security|Security]].
