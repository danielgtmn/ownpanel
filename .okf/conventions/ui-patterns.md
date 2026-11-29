---
type: Convention
title: UI patterns
description: Pages show state and dialogs change it; UI text describes the effect for the person, never the technology.
tags: [web, ui, copy]
generated: { by: claude-code/claude-opus-5-5, at: 2026-11-29T23:30:00Z }
sources:
  - id: commit-settings-dialogs
    resource: https://github.com/danielgtmn/ownpanel/commit/c62ee85
    title: "Commit c62ee85: feat(web): change settings in dialogs"
  - id: commit-mail-dialogs
    resource: https://github.com/danielgtmn/ownpanel/commit/249d357
    title: "Commit 249d357: feat(web): change the mail server settings in dialogs"
  - id: commit-address-dialog
    resource: https://github.com/danielgtmn/ownpanel/commit/ad0723b
    title: "Commit ad0723b: feat(web): set up a domain's addresses in a dialog"
  - id: commit-dns-shown
    resource: https://github.com/danielgtmn/ownpanel/commit/dbf8ecf
    title: "Commit dbf8ecf: fix(web): show DNS record changes right away"
  - id: commit-sidebar
    resource: https://github.com/danielgtmn/ownpanel/commit/b824a6a
    title: "Commit b824a6a: feat(web): keep the sidebar's top and bottom in place while the domains scroll"
  - id: issue-212
    resource: https://github.com/danielgtmn/ownpanel/issues/212
    title: "Issue #212: UX pass: denser pages, first run with e-mail and apps"
  - id: issue-213
    resource: https://github.com/danielgtmn/ownpanel/issues/213
    title: "Issue #213: Site page: overview card, tabs and only what fits the source and kind"
  - id: issue-217
    resource: https://github.com/danielgtmn/ownpanel/issues/217
    title: "Issue #217: Setting up e-mail without dead ends"
  - id: row-actions
    resource: https://github.com/danielgtmn/ownpanel/blob/main/web/src/shared/ui/RowActions.tsx
    title: web/src/shared/ui/RowActions.tsx (actions of a list row with a More menu)
  - id: issue-215
    resource: https://github.com/danielgtmn/ownpanel/issues/215
    title: "Issue #215: First run: e-mail and server capabilities in setup, start page with getting-started list"
  - id: wizard
    resource: https://github.com/danielgtmn/ownpanel/blob/main/web/src/app/setup/wizard.ts
    title: web/src/app/setup/wizard.ts (steps of the first-run setup)
  - id: start-page
    resource: https://github.com/danielgtmn/ownpanel/blob/main/web/src/app/start/start.ts
    title: web/src/app/start/start.ts (getting-started list and problems of the start page)
  - id: site-page
    resource: https://github.com/danielgtmn/ownpanel/blob/main/web/src/modules/sites/sitePage.ts
    title: web/src/modules/sites/sitePage.ts (tabs, actions and status of a site)
  - id: issue-214
    resource: https://github.com/danielgtmn/ownpanel/issues/214
    title: "Issue #214: Split Settings, group the mailbox page, link DNS to what uses it"
  - id: settings-pages
    resource: https://github.com/danielgtmn/ownpanel/blob/main/web/src/modules/settings/pages.ts
    title: web/src/modules/settings/pages.ts (the Settings sub-pages and where old links go)
  - id: used-by
    resource: https://github.com/danielgtmn/ownpanel/blob/main/web/src/shared/dns/uses.ts
    title: web/src/shared/dns/uses.ts (what uses a domain, as links)
  - id: issue-218
    resource: https://github.com/danielgtmn/ownpanel/issues/218
    title: "Issue #218: Consistent names, actions, headings and small dead ends across the web interface"
  - id: areas
    resource: https://github.com/danielgtmn/ownpanel/blob/main/web/src/shared/areas/index.ts
    title: web/src/shared/areas/index.ts (the names of the areas and what adding says)
  - id: agents
    resource: https://github.com/danielgtmn/ownpanel/blob/main/AGENTS.md
    title: AGENTS.md
  - id: web-agents
    resource: https://github.com/danielgtmn/ownpanel/blob/main/web/AGENTS.md
    title: web/AGENTS.md
---

# Show state, change in a dialog

A page shows the current state of a setting or resource. A "Change" (or
similarly named) button opens a dialog with Cancel/Save, or a confirmation of
what will happen, instead of editable fields or several save mechanisms on
the page itself.[^commit-settings-dialogs] [^commit-mail-dialogs]

Once a dialog's change is confirmed, the page keeps showing it even if the next
read from a slow provider still lags.[^commit-dns-shown]

# Dense pages

Summaries come first: a compact key-value grid instead of one section per
fact, list rows that carry the important facts (status, address, kind, last
change), section descriptions of one sentence. A page has one primary action;
rarer ones go into a "More" menu. Long pages split into tabs, and the tab is
part of the address (`#/sites/<name>/<tab>`, the first tab is the plain
address) so links and Back work; choosing a tab adds a history entry, arrow
keys replace it.[^issue-212]

The site page is the first page built this way: an overview card (status,
main address, live version, source, kind, owner; for apps the running state
with Start/Restart/Stop), then Versions · Domains · Builds · Output ·
Settings. Which tabs and which primary action a site gets for its source and
kind is one pure function with unit tests, not conditions spread over the
page. An app's status comes from its live running version, never only from
having a version.[^issue-213] [^site-page]

List rows follow the same rule: `RowActions` (`web/src/shared/ui`) shows the
one or two actions people use most as buttons and puts the rest in a "More"
menu, destructive ones last. Mailboxes use it first (Set password and
Connect a device; the other ten in More); People keep Set new password and
put e-mail address, role, two-factor and Remove in More.[^issue-217] [^row-actions] [^issue-214]

A page's order follows the state of what it shows: a mail domain that waits
for its records shows them right after its status; once it receives mail,
mailboxes and the settings for mail programs come first and the records move
down. A setting another page needs is linked to its sub-page with a query
that, where it helps, opens its dialog (`#/settings/mail?mail=name`). A
button that can't succeed in the current state (checking records while the
mail server has no name) isn't shown; a destructive one that can't work
(deleting a read-only or used DNS zone) stays visible but disabled, with
the reason next to it.[^issue-217] [^issue-214]

Settings for administrators is split into sub-pages with a side list, each
in the address: Server and addresses (`#/settings`), Connected services,
E-mail, Sites (previews, builds, apps), Updates. The list becomes a row
that scrolls sideways on narrow screens. `settingsHref()` builds links, and
old links that carry only a query (`?mail=`, `?connect=`, GitHub's
`?github=`) are sent to the right sub-page, so nothing that was linked
before breaks. The mailbox self-service page is one long page grouped into
Mail, Sign-in and devices, Sharing and Rules, with a sticky row of in-page
links; sections inside a group get the next heading level
(`SectionLevel`).[^issue-214] [^settings-pages]

Things that belong together link to each other: what uses a domain (sites,
redirects, e-mail, the panel address) is one shared `UsedBy` component on
the DNS list, a zone's page, the domain overview and a refused delete. It
reads the structured `uses` (`{kind, name, domains}`) the server sends next
to the `used_by` text, also in a refused delete (code `in_use`), and never
parses text; things of other people come without a name and stay plain
text.[^issue-214] [^used-by]

Changing the address inside a page leaves focus where it is (the shell only
moves focus to the page when the focused element went away), so keyboard
users stay on the tab they chose. Opening another page moves focus to its
`h1` (waiting for it while the page loads) and names `<main>` with the page
title, which the phone's top bar shows too.[^issue-218]

# First run and start page

The first-run setup has six steps: account, server addresses, panel address,
e-mail (can be skipped), what this server can do (builds and apps), and a
summary. The e-mail step suggests `mail.<registrable panel domain>` and the
certificate e-mail as postmaster address, and shows the checks only the
hosting provider can fix (reverse name, outgoing mail) in place, for the name
being typed, without blocking. The panel runs without root, so when builds,
apps or the mail service are missing the step shows the installer command to
run on the server instead of a switch. The done screen has no automatic
redirect; it offers to open the panel and to turn on e-mail for the panel's
domain. Step order, suggestions and what is saved are pure functions with
unit tests.[^issue-215] [^wizard]

`#/` is a start page, not a module list: counts, the domains that need
attention, and a getting-started list (DNS account, a domain, first site,
e-mail) that ticks itself off from what exists and disappears when all is
done. "All domains" and "Go to the start page" lead there.[^start-page]

# Text

UI text describes the effect for the person, never the technology: no
library, protocol or implementation names in labels, titles, hints or
messages ("Cache time", not "TTL").[^web-agents] [^agents]

An area has one name everywhere: the rail, the rows of "All domains", the
Add menu, its page title and links in text all read it from one table
(`AREA`, e.g. "Domains & DNS"), and modules can't give the rail or the
overview row a name of their own. Program access is one pair: Access tokens
and Connected programs. "Add …" creates something (never "New" or
"Create"); e-mail is turned on. A list's add button is in the header once
the list has entries, in the empty state while it has none. "Delete"
destroys, "Remove" only takes off the panel or a list; confirm buttons name
the thing. Lists sit in a `Section` with `h3` row titles; empty and error
states take the level below their section by themselves. Where the panel
can't finish something itself (restoring a whole server, using a new token)
it links to the guide. Activity entries link what they name when the action
and target say where it lives.[^issue-218] [^areas] [^web-agents]

# Navigation

A sidebar with a fixed top (all domains, add), a scrolling list of domain
families and a fixed bottom (modules, account).[^commit-sidebar] A domain's page
lists every address with what it serves; an unused address is set up through
one dialog.[^commit-address-dialog]

[^issue-218]: Issue #218: Consistent names, actions, headings and small dead ends across the web interface
[^areas]: web/src/shared/areas/index.ts (the names of the areas and what adding says)
[^commit-settings-dialogs]: Commit c62ee85: feat(web): change settings in dialogs
[^commit-mail-dialogs]: Commit 249d357: feat(web): change the mail server settings in dialogs
[^commit-dns-shown]: Commit dbf8ecf: fix(web): show DNS record changes right away
[^web-agents]: web/AGENTS.md
[^agents]: AGENTS.md
[^issue-212]: Issue #212: UX pass: denser pages, first run with e-mail and apps
[^issue-213]: Issue #213: Site page: overview card, tabs and only what fits the source and kind
[^issue-215]: Issue #215: First run: e-mail and server capabilities in setup, start page with getting-started list
[^wizard]: web/src/app/setup/wizard.ts (steps of the first-run setup)
[^start-page]: web/src/app/start/start.ts (getting-started list and problems of the start page)
[^site-page]: web/src/modules/sites/sitePage.ts (tabs, actions and status of a site)
[^issue-217]: Issue #217: Setting up e-mail without dead ends
[^row-actions]: web/src/shared/ui/RowActions.tsx (actions of a list row with a More menu)
[^issue-214]: Issue #214: Split Settings, group the mailbox page, link DNS to what uses it
[^settings-pages]: web/src/modules/settings/pages.ts (the Settings sub-pages and where old links go)
[^used-by]: web/src/shared/dns/uses.ts (what uses a domain, as links)
[^commit-sidebar]: Commit b824a6a: feat(web): keep the sidebar's top and bottom in place while the domains scroll
[^commit-address-dialog]: Commit ad0723b: feat(web): set up a domain's addresses in a dialog
