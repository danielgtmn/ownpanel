---
type: Subsystem
title: Web UI
description: The React app embedded in ownpaneld, its module layout, lazy-loaded pages, strict CSP, and the self-reload after an update.
resource: https://github.com/danielgtmn/ownpanel/tree/main/web
tags: [web, react, csp]
generated: { by: claude-code/claude-opus-5-5, at: 2026-11-28T21:00:00Z }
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
  - id: web-agents
    resource: https://github.com/danielgtmn/ownpanel/blob/main/web/AGENTS.md
    title: web/AGENTS.md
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
[^commit-bundle-split]: Commit bf59848: perf(web): load module pages on demand and split vendor code
[^commit-reload]: Commit 98faf8d: fix(web): reload the page when the panel was updated
[^commit-csp]: Commit 8e39cbf: feat(web): send a strict Content Security Policy
[^wiki-security]: wiki/Security.md
