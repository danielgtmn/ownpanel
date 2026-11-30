---
type: Core Concept
title: Users, sessions and access tokens
description: The two roles, cookie sessions with their lifetimes, sign-in throttling, and op_ access tokens with scopes and expiry.
tags: [auth, sessions, tokens, security]
generated: { by: claude-code/claude-opus-5-5, at: 2026-11-30T23:55:00Z }
sources:
  - id: wiki-security
    resource: https://github.com/danielgtmn/ownpanel/blob/main/wiki/Security.md
    title: wiki/Security.md
  - id: commit-auth-hardening
    resource: https://github.com/danielgtmn/ownpanel/commit/8cb3b17
    title: "Commit 8cb3b17: feat(auth): harden sign-in, sessions and access tokens"
  - id: commit-sesam-v2
    resource: https://github.com/danielgtmn/ownpanel/commit/20236ca
    title: "Commit 20236ca: feat(auth)!: sign-in data in the panel's ablage store (sesam v2)"
  - id: wiki-users
    resource: https://github.com/danielgtmn/ownpanel/blob/main/wiki/Users-and-Access.md
    title: wiki/Users-and-Access.md
---

# Roles

Exactly two: **admin** (all sites, users, activity, settings) and **member**
(only the sites they created).[^wiki-users]

# Sign-in and sessions

* Sign-in with a name or e-mail address plus password, handled by the
  `sesam/v2` module whose `auth_*` tables live in the panel's own ablage store;
  `users.auth_user_id` is a restrict reference to `auth_users`.[^commit-sesam-v2]
* Cookie `__Host-ownpanel_session` over HTTPS (`ownpanel_session` over plain
  HTTP). 3 days idle (sliding), 30 days at most. "Sign out everywhere" is
  `POST /api/account/logout-everywhere`.[^commit-auth-hardening]
* Cookie-authenticated state changes need the `X-Ownpanel-Request` header.
  A preview domain below the panel's own domain is "same site" and weakens this
  protection, so a separate preview domain is recommended.[^wiki-security]
* Throttling: 5 failures per account, 20 failures per client address within 15 minutes,
  persisted across restarts; at most 16 concurrent password checks, excess
  answered 429.[^commit-auth-hardening] [^wiki-security]
* There is no password reset by e-mail: the panel sends no mail since e-mail
  moved to OwnMail. An admin sets a new password under Users; without
  another admin, root runs `ownpaneld set-password` on the server
  (`SetPasswordOnServer`, only for the System actor: new password, every
  session ended, an activity entry). A person's
  e-mail address stays as the account's contact and sign-in name.[^wiki-users]
  See [E-mail moved to OwnMail](/decisions/email-moved-to-ownmail.md).

# Access tokens

`op_…` Bearer tokens, read or write, for all sites or a list of sites,
expiring after 1–3650 days (UI: 30/90/365/never). A token never has more
rights than its owner has now, and its value is shown once.[^commit-auth-hardening] [^wiki-users]

[^wiki-users]: wiki/Users-and-Access.md
[^commit-sesam-v2]: Commit 20236ca: feat(auth)!: sign-in data in the panel's ablage store (sesam v2)
[^commit-auth-hardening]: Commit 8cb3b17: feat(auth): harden sign-in, sessions and access tokens
[^wiki-security]: wiki/Security.md
