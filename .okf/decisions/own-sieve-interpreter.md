---
type: Decision
title: Own Sieve interpreter for mail filters
description: "Deprecated: e-mail moved to OwnMail. Mail filters and out-of-office use a Sieve interpreter written for ownpanel, because the available Go library lacked needed extensions and limits."
tags: [decision, mail]
generated: { by: claude-code/claude-opus-5-5, at: 2026-11-30T23:45:00Z }
status: deprecated
sources:
  - id: ownmail
    resource: https://github.com/danielgtmn/ownmail
    title: OwnMail repository
  - id: commit-sieve
    resource: https://github.com/danielgtmn/ownpanel/commit/df64c9c
    title: "Commit df64c9c: feat(email): filters and out-of-office with an own Sieve interpreter and ManageSieve"
  - id: commit-sieve-hardening
    resource: https://github.com/danielgtmn/ownpanel/commit/7e3383e
    title: "Commit 7e3383e: fix(email): harden filter delivery, out-of-office and regular expressions"
  - id: match-go
    resource: https://github.com/danielgtmn/ownpanel/blob/main/internal/mail/sieve/match.go
    title: internal/mail/sieve/match.go
---

# Deprecated

ownpanel no longer has mail filters: e-mail, and with it the Sieve
interpreter, moved to [OwnMail](https://github.com/danielgtmn/ownmail).[^ownmail]
See [E-mail moved to OwnMail](/decisions/email-moved-to-ownmail.md). The
record below is kept for history.

# Decision

ownpanel implements Sieve and ManageSieve itself (issue #87).

# Why

The existing Go Sieve library lacked vacation, date, include, duplicate,
spamtest and cost/time limits, all needed for out-of-office, forwarding and
safe filtering on a shared server.[^commit-sieve]

# Consequences

* Limits are ours to enforce: `:regex`/`:matches` look at most at 64 KiB of a
  value, a regular expression compiles to at most 2000 instructions with
  counted repetitions up to 50, and each match is charged against a cost
  budget.[^match-go] [^commit-sieve-hardening]
* Filters run once per recipient at every local delivery, after spam checks;
  delivery stores to every mailbox before forwards and replies, so retries
  repeat nothing.[^commit-sieve] [^commit-sieve-hardening]
* Out-of-office replies go only to confirmed senders (SPF pass or aligned DKIM
  pass), to avoid backscatter.[^commit-sieve-hardening]

[^commit-sieve]: Commit df64c9c: feat(email): filters and out-of-office with an own Sieve interpreter and ManageSieve
[^match-go]: internal/mail/sieve/match.go
[^commit-sieve-hardening]: Commit 7e3383e: fix(email): harden filter delivery, out-of-office and regular expressions
[^ownmail]: OwnMail repository
