# App Templates

A template is a ready-made app that ownpanel sets up in one step: an [[app site|Sites-and-Publishing#sites-that-run-as-an-app]] that runs the app's published image, the [[databases|Databases]] it needs, the connection between them, and secrets it needs generated. Afterwards they are an ordinary site and ordinary databases: change, link, back up or delete them like any other. Deleting the site offers to delete its databases with it (with their data); left unticked, they stay.

## Adding an app from a template

**Sites → Add app from a template** (also in the Add menu, and under "An app → From a template" when adding a site) shows the templates by category. Choose one, then give:

- the **site name**: the app's databases are named after it (`<site>-db`);
- a **domain**: required for apps that need to know their own address (their links, sign-in cookies and e-mails use it); point it at this server now or later. Changing the domain later does not change what the app was told: change its variables too;
- what the template asks for, such as the first administrator's e-mail and password.

"Add" creates the site with the app's settings (port, the address the panel checks, how long the first start may take, memory, variables) and its databases, and opens the site's page. There the steps that follow are shown while they run: the databases start (the first time, their software is downloaded, which can take a few minutes), are connected to the app, and the first build starts. You can leave the page meanwhile; setting up goes on, also when the panel restarts. While it is being set up, the site and its databases cannot be deleted; wait until it is done or has failed. If a step fails, everything it created is removed again, and the site's page says why (for a day). Adding the same name again while it is being set up opens its page instead of saying the name is taken. Then the first build fetches the app and the site's page shows it; it goes online once it answers. The first start of some apps sets up their database and takes a minute or two.

Read the template's notes before you use the app: some apps start with a default login that you must change right away, and in others the first person who signs up becomes the administrator.

The same works through the [[API|API#app-templates]] (`POST /api/templates/{id}/install`, then `GET /api/sites/{name}/install` for how far it got) and the [[MCP tools|MCP#app-templates]] `list_templates`, `install_template` and `get_template_install`. Who may add a site and a database may install a template; a read-only token or one limited to some sites may not.

## The templates

| App | What it is | Data | License |
|---|---|---|---|
| Directus | Headless content management and data platform with an admin app | PostgreSQL 17 | MSCL 1.0 GPL |
| Grafana | Dashboards and alerts for metrics, logs and other data | its own files | AGPL-3.0 |
| Mealie | Recipe manager and meal planner with shopping lists | its own files | AGPL-3.0 |
| Memos | Lightweight notes, like a private timeline of thoughts | its own files | MIT |
| Miniflux | Minimalist feed reader for news sites and blogs | PostgreSQL 17 | Apache-2.0 |
| n8n | Workflow automation that connects your apps and services | PostgreSQL 17 | Sustainable Use |
| NocoDB | Databases you work with like a spreadsheet | PostgreSQL 17 | Sustainable Use |
| Umami | Simple, privacy-friendly web analytics without cookies | PostgreSQL 17 | MIT |
| Uptime Kuma | Uptime monitoring for websites and services, with status pages | its own files | MIT |
| Vaultwarden | Password manager that works with the Bitwarden apps | its own files | AGPL-3.0 |

Licenses are shown as their authors name them. Some apps are source-available rather than open source (for example n8n and NocoDB under the Sustainable Use License, Directus under its own license): free to host for your own use, with limits for other uses. Read the license before you rely on it.

Apps that could not run under the app rules are left out: Gitea and Forgejo (their Git hooks live in the data folder, where nothing may run) and Linkding (its data folder cannot be moved to `/data`).

## How a template runs

Every template app runs like any app on ownpanel ([[Security|Security#apps]]): a read-only file system except `/tmp` and its own `/data`, no extra privileges, its own range of user ids, the Internet but nothing on the server, and its databases only through their connection folder. A template may choose which of the app's own user ids it starts as (for images that would otherwise start as root and switch users); this is shown under the app's settings and cannot be changed there. Its memory limit comes from the template too. Both go when the site switches to another image or to building from a repository.

## Adding a template

A template is a folder in [`templates/`](https://github.com/danielgtmn/ownpanel/tree/main/templates) with `template.json`, `icon.svg` and `README.md`; nothing else changes. The format and the rules an app must cope with are in [templates/README.md](https://github.com/danielgtmn/ownpanel/blob/main/templates/README.md). `go test ./templates` checks every folder, and `go test ./internal/panel -run InstallBuiltinTemplates` installs each through the panel against test doubles. Before a template is added, it is tested on a server with the app rules.
