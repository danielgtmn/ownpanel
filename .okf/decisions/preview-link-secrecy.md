---
type: Decision
title: Preview links carry a key
description: A preview address alone is not secret because certificate transparency publishes host names, so every preview link also carries a 160-bit key.
tags: [decision, sites, security]
generated: { by: claude-code/claude-opus-5-5, at: 2026-11-28T21:00:00Z }
sources:
  - id: wiki-security
    resource: https://github.com/danielgtmn/ownpanel/blob/main/wiki/Security.md
    title: wiki/Security.md
  - id: wiki-sites
    resource: https://github.com/danielgtmn/ownpanel/blob/main/wiki/Sites-and-Publishing.md
    title: wiki/Sites-and-Publishing.md
  - id: previews-go
    resource: https://github.com/danielgtmn/ownpanel/blob/main/internal/panel/previews.go
    title: internal/panel/previews.go
---

# Decision

A preview lives at a 26-character label derived from site and version with a
panel secret, and the link also carries a 160-bit key that is moved into a
host-only cookie on first visit. Without it the preview answers 403.[^wiki-sites]

# Why

As soon as a certificate is issued for a preview, its host name appears in
public certificate logs, so the name cannot be the secret.[^wiki-security]

# Consequences

* One wildcard route, but never a wildcard certificate: a certificate is
  requested on first open, after the panel confirms the name is a kept version.[^wiki-sites]
* No storage for labels and no new table: preview domain and secret are rows
  in the settings table.[^previews-go]
* A preview domain below the panel's own domain is "same site"; a separate
  domain is safer.[^wiki-security]

[^wiki-sites]: wiki/Sites-and-Publishing.md
[^wiki-security]: wiki/Security.md
[^previews-go]: internal/panel/previews.go
