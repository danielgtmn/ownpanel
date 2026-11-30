---
type: Decision
title: DNS templates are all or nothing
description: A DNS record template is applied completely or not at all, after a preview, because a half-applied mail provider setup is worse than none.
tags: [decision, dns]
generated: { by: claude-code/claude-opus-5-5, at: 2026-11-30T23:45:00Z }
sources:
  - id: pr-118
    resource: https://github.com/danielgtmn/ownpanel/pull/118
    title: Pull request #118: DNS record templates
  - id: wiki-dns
    resource: https://github.com/danielgtmn/ownpanel/blob/main/wiki/DNS.md
    title: wiki/DNS.md
---

# Decision

If any entry of a template cannot be set, nothing is written (issue #20).
The first call always returns a preview.[^pr-118] [^wiki-dns]

# Why

This was stricter than the mail-record setup of the former mail service,
which skipped conflicting records one by one (e-mail has since moved to
[OwnMail](/decisions/email-moved-to-ownmail.md)). A half-applied mail provider configuration
was judged worse than an untouched one.[^pr-118]

# Related choices

* SPF: always one value; the provider is merged in. Two SPF values, an
  excluded provider or more than ten lookups is a conflict.[^wiki-dns]
* The panel has no "e-mail on this server" entry any more; OwnMail tells
  the person which records to enter.
* Providers whose values cannot be confirmed as text are left out, and
  records that would take over the website (for example `www`, `*`) are not
  part of a mail template.[^pr-118]

[^pr-118]: Pull request #118: DNS record templates
[^wiki-dns]: wiki/DNS.md
