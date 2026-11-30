# Databases

A database runs on the server next to your apps. You add it in the panel, link it to an app site, and the app gets everything it needs to connect in its variables. PostgreSQL 17 is the first engine; more follow.

Databases need the app service: on a server that does not run apps, the page says so and nothing can be added ([[Installation|Installation#running-apps]]).

## Add a database

**Databases → Add database**, or **Add → Add database** in the sidebar. Choose:

- **Name**: lower-case letters, digits and `-`. Sites and databases share their names, so a database cannot be called like a site and the other way round.
- **Version**: the major version of PostgreSQL.
- **Size**: how much data it may keep, in MB. Empty takes the server's default (1 GB). Members may choose up to the default; administrators up to what the room for data has left.

The panel then fetches the program of the database (the official image, pinned to the exact build ownpanel was tested with) through the same isolated pipeline as a ready-made image of an app, starts it and waits until it accepts connections. That takes a minute or two the first time; the page shows **Being set up** meanwhile, then **Ready**.

Right after adding it, the panel shows the **password** once, with the connection address. Linked apps get it by themselves; copy it only if you need it elsewhere. It is never shown again: **Make a new password** on the database's page gives it a new one.

## Link it to an app

On the database's page, **Linked apps → Link an app**, choose an app site and the variables the app gets. By default that is one variable, `DATABASE_URL`, with the connection address. Apps that want the parts one by one (n8n, Directus, Gitea) get more variables, each holding one of:

| Holds | Value |
|---|---|
| Connection address | `postgresql://postgres:<password>@localhost/postgres?host=/run/ownpanel/db/<name>` |
| Connection folder | `/run/ownpanel/db/<name>` |
| Port | `5432` |
| User name | `postgres` |
| Password | the password |
| Database name | `postgres` |

The app starts again with the link, without a break for visitors, like after a change of its variables. Variables that hold the password are secret: they are hidden in the app's output and never shown. While the link exists, the site cannot set a variable of the same name itself; the app's variables list them with the database they come from.

**How the app reaches the database.** Not over the network: the database listens only on a socket in a folder of its own, and only the apps linked to it see that folder (read-only, at `/run/ownpanel/db/<name>`). libpq, node-postgres and Prisma read the folder from the `host` parameter of the address. A database cannot be reached from outside the server; exposing one on a public port with TLS follows in a later release.

**Unlink** takes the database away from the app again: it starts again without the folder and the variables. Its data in the database stays.

When an app site is deleted, or becomes a site of files, its links go with it.

## On the database's page

- **How it runs**: whether it accepts connections, how much space it uses of its limit, its memory.
- **Connecting**: the connection address (without the password), the folder, the port, the user and database names.
- **Make a new password**: changes the password inside the database (the old one stops working at once), restarts the database for a few seconds with it and starts the linked apps again with the new variables. The new password is shown once. If an app does not start with it, the answer says which.
- **Limits** (administrators only): memory and space. A new memory limit restarts the database for a few seconds.
- **Backups → Restore from a backup**, see below.
- **Delete database**: deletes it with all its data. A database with linked apps is unlinked first (they start again without it); the panel asks before.

## Who may do what

| | Who |
|---|---|
| See a database | its owner and administrators; an access token limited to sites sees it when its name is in the token's list |
| Add one | everyone who may add sites (not a read-only token, not one limited to sites) |
| Link, unlink, new password, restore, delete | who may see it, not with a read-only token; linking also needs the right to change the site. A token limited to sites cannot delete one |
| Limits | administrators |

The activity log records every change (`database.create`, `database.link`, `database.unlink`, `database.password-reset`, `database.data-limit`, `database.memory-limit`, `database.restored`, `database.delete`), never a password.

## Backups

Every backup of the sites (`ownpaneld backup` and backup targets with the part **sites**) holds each database as its **dump**: the database's own export, made while it runs, never a copy of its files. See [[Backup and Restore|Backup-and-Restore#databases]] for the format.

**Restore from a backup** on the database's page lists the backups of every target that hold a complete dump of this database (made after it was added: a new database with the name of a deleted one never gets the deleted one's content) and restores the one you choose. The linked apps stop while it runs and start again afterwards; everything saved since the backup is gone. The database keeps its current password.

A whole-server restore leaves the databases out: they come back one by one from their page once the server and its apps run again. A database whose program the server no longer has (a new machine) is set up again by itself, as **creating**, empty and with its password; then restore it from its backups.

## In programs

The same through the [[API|API#databases]] and as [[MCP tools|MCP#databases]] (`list_databases`, `create_database`, `link_database`, …).
