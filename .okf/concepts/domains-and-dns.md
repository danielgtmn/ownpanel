---
type: Core Concept
title: Domains, DNS connections and record templates
description: How domains enter the panel (chosen DNS zones or hand-entered), the four domain states, and the preview-first DNS record templates.
tags: [dns, domains]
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
  - id: dns-go
    resource: https://github.com/danielgtmn/ownpanel/blob/main/internal/panel/dns.go
    title: internal/panel/dns.go
    last_modified: 2026-11-28
  - id: wiki-dns
    resource: https://github.com/danielgtmn/ownpanel/blob/main/wiki/DNS.md
    title: wiki/DNS.md
---

# Domain states

`points_here`, `points_elsewhere`, `no_record`, `lookup_failed`, checked at the
authoritative name servers. "Point here" writes A/AAAA with TTL 300 from the
configured server addresses and never removes CNAME records.[^dns-go]

# DNS connections

A **DNS connection** is a sealed Hetzner Cloud API token (one project per
token), owned by whoever added it. Connecting grants access only. A person's
panel shows the zones they **chose** to manage (`AdoptDNSZone`,
`ReleaseDNSZone`, `AvailableDNSZones`) plus zones their own sites, redirects,
mail domains (or, for admins, the panel domain) use. Another person's use does
not pull a zone into your panel or block releasing it; deleting a zone at the
provider is refused while anyone still uses it.[^commit-dns-chosen] [^commit-dns-own-use]

A domain managed elsewhere can be **entered by hand** (`/api/domains`, MCP
`list_domains`/`add_domain`/`remove_domain`); the entry is dropped
automatically once the panel manages that zone itself.[^commit-dns-by-hand] [^commit-dns-forget]

# Record templates

Catalogue: confirm ownership (TXT), Google Workspace, Microsoft 365, Fastmail.
The first call is always a preview listing each record set as *add*, *change*,
*already right* or *conflict*; nothing is written without confirmation, and a
single conflict blocks the whole template.[^wiki-dns] SPF always ends as one
value with the new provider merged in. See
[DNS templates are all or nothing](/decisions/dns-templates-all-or-nothing.md).

[^dns-go]: internal/panel/dns.go
[^commit-dns-chosen]: Commit db000ea: feat(dns): manage only the domains you choose
[^commit-dns-own-use]: Commit 7460c07: fix(dns): only your own use keeps a domain in your panel
[^commit-dns-by-hand]: Commit 926b8e5: feat(dns): add a domain whose DNS is managed elsewhere
[^commit-dns-forget]: Commit 04b0e44: feat(dns): forget a domain entered by hand once its DNS is managed here
[^wiki-dns]: wiki/DNS.md
