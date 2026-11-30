# App templates

Ready-made apps the panel installs in one step (#243): an app site that runs
a ready-made image, the databases it needs and the links between them.
Afterwards they are ordinary sites and databases.

## Adding a template

Add a folder named after the template's id with three files:

```
templates/<id>/
  template.json   what to install
  icon.svg        a square icon, at most 16 KB: plain shapes only (svg, g,
                  path, rect, circle, …, gradients; no href, style, script,
                  embedded image, entity or xlink namespace)
  README.md       what it is and the first steps after installing (shown in
                  the panel), at most 16 KB
```

Nothing else changes: the folders are embedded into the binary, and
`go test ./templates` loads and checks every one of them.

## template.json

```json
{
  "id": "umami",
  "name": "Umami",
  "summary": "Simple, privacy-friendly web analytics without cookies",
  "category": "analytics",
  "website": "https://umami.is",
  "license": "MIT",
  "image": "ghcr.io/umami-software/umami:3.5.0",
  "port": 3000,
  "health": { "path": "/api/heartbeat", "start_seconds": 180 },
  "memory_mb": 512,
  "databases": [ { "name": "db", "engine": "postgres", "major": "17" } ],
  "env": {
    "APP_SECRET": { "generate": 32, "secret": true },
    "BASE_URL":   { "value": "{{site.url}}" },
    "ADMIN":      { "value": "{{input.ADMIN_EMAIL}}" }
  },
  "links": { "db": { "DATABASE_URL": "url" } },
  "inputs": [
    { "name": "ADMIN_EMAIL", "label": "Admin e-mail", "kind": "email", "required": true }
  ]
}
```

| Field | Meaning |
|---|---|
| `id` | The folder's name: lower-case letters, digits, hyphens |
| `category` | `analytics`, `automation`, `content`, `dev`, `monitoring`, `productivity`, `security` or `other` |
| `license` | SPDX identifier of the app's license; `LicenseRef-<name>` for a source-available license without one (`LicenseRef-Sustainable-Use`) |
| `image` | A registry reference with a version tag, never `latest` ("fetch again" stays on that line). Prefer a tag that names a version line (`postgresql-v2.20`) over a floating one |
| `user` | Optional `"UID:GID"` (1 to 65535 each) the app starts as, for an image that would otherwise start as root and switch users |
| `port`, `health` | Where the app listens in its container and the path that answers when it is ready; `start_seconds` (up to 600) for apps that set up their database on the first start |
| `databases` | Databases to create: a local `name`, the `engine` (`postgres`) and its `major` version. Installed as `<site>-<name>` |
| `env` | Variables: a `value` (may use `{{input.NAME}}`, `{{site.domain}}`, `{{site.url}}`) or `generate: n` (a random secret of n bytes, 16 to 64). `secret: true` hides the value in the panel and the app's log; values made from a password input are secret anyway |
| `links` | For each database, which variables of the app get which part of its connection: `url`, `host` (the folder of the database's socket), `port`, `user`, `password`, `database`. The `url` (`postgresql://…@localhost/…?host=<folder>`) works only for clients that honour `host=`; most need the fields (libpq's `PGHOST`, `PGPORT`, `PGUSER`, `PGPASSWORD`, `PGDATABASE` or the app's own names) |
| `inputs` | Asked for when installing: `kind` is `text`, `email` or `password` |

## What an app must cope with

Every app runs isolated: a read-only file system except `/tmp` (memory) and
`/data` (its own persistent folder), no extra privileges (images that start
as root and switch users do not work: set `user`, or the image's variable
that skips the switch), no ports below 1024, its own user ids, outbound Internet
but nothing on the server, and a database only over its socket, which the
app sees at `/run/ownpanel/db/<site>-<name>` (the `host` field). Point the
app's data folders at `/data` with its variables, and test the template on a
server before adding it.
