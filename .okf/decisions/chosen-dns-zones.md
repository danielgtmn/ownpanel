---
type: Decision
title: The panel manages only chosen DNS zones
description: Connecting a DNS account only grants access; zones appear in the panel when a person chooses them or their own sites use them.
tags: [decision, dns]
generated: { by: claude-code/claude-opus-5-5, at: 2026-11-28T21:00:00Z }
sources:
  - id: commit-dns-chosen
    resource: https://github.com/danielgtmn/ownpanel/commit/db000ea
    title: "Commit db000ea: feat(dns): manage only the domains you choose"
  - id: commit-dns-own-use
    resource: https://github.com/danielgtmn/ownpanel/commit/7460c07
    title: "Commit 7460c07: fix(dns): only your own use keeps a domain in your panel"
  - id: commit-dns-by-hand
    resource: https://github.com/danielgtmn/ownpanel/commit/926b8e5
    title: "Commit 926b8e5: feat(dns): add a domain whose DNS is managed elsewhere"
  - id: commit-dns-forget
    resource: https://github.com/danielgtmn/ownpanel/commit/04b0e44
    title: "Commit 04b0e44: feat(dns): forget a domain entered by hand once its DNS is managed here"
---

# Decision

A DNS connection no longer imports every zone it can see. A person adopts
zones explicitly; zones their own sites, redirects or mail domains use are
shown too.[^commit-dns-chosen]

# Why

A connected account can hold zones that have nothing to do with the panel.
Connecting it should grant access, not take over every zone it can see.[^commit-dns-chosen]

# Consequences

* Only your own use keeps a zone in your panel; the panel domain counts only
  for admins.[^commit-dns-own-use]
* Deleting a zone at the provider is refused while anyone still uses it.[^commit-dns-own-use]
* Domains managed elsewhere can be entered by hand and are dropped once the
  panel manages them.[^commit-dns-by-hand] [^commit-dns-forget]

[^commit-dns-chosen]: Commit db000ea: feat(dns): manage only the domains you choose
[^commit-dns-own-use]: Commit 7460c07: fix(dns): only your own use keeps a domain in your panel
[^commit-dns-by-hand]: Commit 926b8e5: feat(dns): add a domain whose DNS is managed elsewhere
[^commit-dns-forget]: Commit 04b0e44: feat(dns): forget a domain entered by hand once its DNS is managed here
