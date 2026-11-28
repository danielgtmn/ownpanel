---
type: Convention
title: UI patterns
description: Pages show state and dialogs change it; UI text describes the effect for the person, never the technology.
tags: [web, ui, copy]
generated: { by: claude-code/claude-opus-5-5, at: 2026-11-28T21:00:00Z }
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

# Text

UI text describes the effect for the person, never the technology: no
library, protocol or implementation names in labels, titles, hints or
messages.[^web-agents] [^agents]

# Navigation

A sidebar with a fixed top (all domains, add), a scrolling list of domain
families and a fixed bottom (modules, account).[^commit-sidebar] A domain's page
lists every address with what it serves; an unused address is set up through
one dialog.[^commit-address-dialog]

[^commit-settings-dialogs]: Commit c62ee85: feat(web): change settings in dialogs
[^commit-mail-dialogs]: Commit 249d357: feat(web): change the mail server settings in dialogs
[^commit-dns-shown]: Commit dbf8ecf: fix(web): show DNS record changes right away
[^web-agents]: web/AGENTS.md
[^agents]: AGENTS.md
[^commit-sidebar]: Commit b824a6a: feat(web): keep the sidebar's top and bottom in place while the domains scroll
[^commit-address-dialog]: Commit ad0723b: feat(web): set up a domain's addresses in a dialog
