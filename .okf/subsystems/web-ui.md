---
type: Subsystem
title: Web UI
description: The React app embedded in ownpaneld, its module layout, lazy-loaded pages, data loading and changes with TanStack Query, strict CSP, and the self-reload after an update.
resource: https://github.com/danielgtmn/ownpanel/tree/main/web
tags: [web, react, csp, tanstack-query]
generated: { by: claude-code/claude-opus-5-5, at: 2026-11-30T03:00:00Z }
sources:
  - id: web-src
    resource: https://github.com/danielgtmn/ownpanel/tree/main/web/src
    title: web/src (folder layout)
  - id: commit-bundle-split
    resource: https://github.com/danielgtmn/ownpanel/commit/bf59848
    title: "Commit bf59848: perf(web): load module pages on demand and split vendor code"
  - id: commit-reload
    resource: https://github.com/danielgtmn/ownpanel/commit/98faf8d
    title: "Commit 98faf8d: fix(web): reload the page when the panel was updated"
  - id: commit-csp
    resource: https://github.com/danielgtmn/ownpanel/commit/8e39cbf
    title: "Commit 8e39cbf: feat(web): send a strict Content Security Policy"
  - id: wiki-security
    resource: https://github.com/danielgtmn/ownpanel/blob/main/wiki/Security.md
    title: wiki/Security.md
  - id: web-query
    resource: https://github.com/danielgtmn/ownpanel/tree/main/web/src/shared/query
    title: web/src/shared/query (query client and its defaults)
  - id: web-client
    resource: https://github.com/danielgtmn/ownpanel/blob/main/web/src/shared/api/client.ts
    title: web/src/shared/api/client.ts (request and onDataChange)
  - id: web-agents
    resource: https://github.com/danielgtmn/ownpanel/blob/main/web/AGENTS.md
    title: web/AGENTS.md
  - id: web-variables
    resource: https://github.com/danielgtmn/ownpanel/blob/main/web/src/modules/sites/variables.ts
    title: web/src/modules/sites/variables.ts (parsing and merging variables)
  - id: wiki-sites
    resource: https://github.com/danielgtmn/ownpanel/blob/main/wiki/Sites-and-Publishing.md
    title: wiki/Sites-and-Publishing.md
---

# Layout

React + TypeScript, Vite, Vitest, oxlint, components from `ui-sdk`. `web/src`
has `app` (setup, sidebar), `account`, `modules` (sites, dns, mail, redirects, settings,
activity, … each with `index.ts`, `api.ts`, `types.ts` and one component per
page or dialog) and `shared`. Tests sit next to sources.[^web-src] [^web-agents]
Rules for UI work are in `web/AGENTS.md`; see also
[UI patterns](/conventions/ui-patterns.md).

# Loading

`PanelModule.page` is a loader returning the page component; sidebar metadata
stays synchronous. This took the entry chunk from 793 kB to 37 kB. A chunk
that fails to load (old files removed by an update) shows an error with a
reload action.[^commit-bundle-split]

# Data

Pages load server data with TanStack Query (`useQuery`, imported only from
`shared/query`). Defaults: `staleTime: 0` (cached data shows at once and loads
again when a page opens), `retry: false` (failures show at once with a retry
action), no refetch on window focus except the sidebar. Keys are arrays that
start with the area (`['sites', name, 'runs']`); one key always goes with the
same loader. Polling uses `refetchInterval`.[^web-query]

Changes go through `useMutation`. The mutation cache refreshes after every
change, also a failed one (it may have changed something, or shown that the
screen is outdated): all queries are marked outdated and `mutateAsync`
resolves once the active ones have loaded again, so code after a change sees
fresh data and doesn't refetch by hand. Queries with `meta.slow` (DNS
lookups, provider records, mail health, panel checks) load again without
being waited for; `meta.refreshAfterChanges: false` leaves data out entirely
(stored backups); `changesNoData` skips the refresh (signing out). A request
outside a mutation that changed something (`onDataChange` in `request()`)
marks everything outdated without waiting. Finished mutations aren't kept
(`gcTime: 0`), since their variables and answers can hold secrets; signing
out clears the cache.[^web-query] [^web-client]

Failures of changes started from a button or a confirmation are shown as a
toast by the mutation cache (`meta.errorToast`, `shared/query/failures.ts`);
changes in a form show the failure at the fields instead, so a toast never
repeats a form error. The server answers 502 both for "saved, the web or
mail server catches up" and for an outside service that failed (nothing
saved); the first carries `"code": "not_applied"` and is shown as a warning,
the second as an error. Loads that fail show `ErrorState` in place.

`request()` over `fetch` stays the transport: it carries the panel's own
rules (the change header, the reload after an update, sign-in on 401,
"saved but not applied"), which axios would only move into interceptors. A
normalized cache (Normy) was left out because many things are identified by
name rather than an id and the lists are small on a nearby server, so
loading again is cheap; GraphQL was left out because the REST API is public
(publish action, tokens) and the MCP server already covers agents.

# Variables

* The build variables and the variables of a running app share one editor
  (`VariablesEditor`, state in `useVariables`); each place keeps its own
  checks (`checkVariables`, `checkAppVariables`).[^web-variables]
* `NAME=value` text is parsed in the browser (`variables.ts`): pasted into
  any field, read from a chosen file (at most 256 KB, never uploaded as a
  file), or edited in the text view. Errors name the line, never a value.
* **Why the text view never shows more than the list:** a secret, stored or
  just typed, is always `NAME=` there, and an empty value keeps the stored
  one, the same rule as the list.
* Names from an example file in the repository (`env_example` of the build
  settings proposal: names only, the server never sends its values) are
  added as empty rows; rows left empty are not saved. The app editor loads
  the proposal under the same query key as the Dockerfile list, so one
  download serves both; the build dialog only uses a proposal it already
  has.[^wiki-sites]

# Reload after an update

Every API response carries `X-Ownpanel-Build` (a short hash of `index.html`).
The app remembers the first value and reloads itself when it changes, at most
once per value (kept in session storage).[^commit-reload]

# Content Security Policy

`default-src 'self'; script-src 'self'; style-src 'self'; img-src 'self' data:;
font-src 'self'; connect-src 'self'; object-src 'none'; base-uri 'none';
form-action 'self'; frame-ancestors 'none'`. No `unsafe-inline`, no nonce: an
empty `csp-nonce` meta tag makes ui-sdk use constructed style sheets. API
responses get `default-src 'none'; frame-ancestors 'none'` plus `nosniff`.[^commit-csp] [^wiki-security]

[^web-src]: web/src (folder layout)
[^web-agents]: web/AGENTS.md
[^web-query]: web/src/shared/query (query client and its defaults)
[^web-client]: web/src/shared/api/client.ts (request and onDataChange)
[^commit-bundle-split]: Commit bf59848: perf(web): load module pages on demand and split vendor code
[^commit-reload]: Commit 98faf8d: fix(web): reload the page when the panel was updated
[^commit-csp]: Commit 8e39cbf: feat(web): send a strict Content Security Policy
[^wiki-security]: wiki/Security.md
