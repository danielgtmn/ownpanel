---
type: Core Concept
title: Typed errors and the activity log
description: Panel errors carry a Kind that the API maps to a status; internal details stay in the server log, and every change becomes a specific activity entry without secrets.
resource: https://github.com/danielgtmn/ownpanel/blob/main/internal/panel/errors.go
tags: [errors, activity, security]
generated: { by: claude-code/claude-opus-5-5, at: 2026-11-28T21:00:00Z }
sources:
  - id: agents
    resource: https://github.com/danielgtmn/ownpanel/blob/main/AGENTS.md
    title: AGENTS.md, "Rules that are easy to break"
  - id: api-go
    resource: https://github.com/danielgtmn/ownpanel/blob/main/internal/api/api.go
    title: internal/api/api.go
  - id: auth-go
    resource: https://github.com/danielgtmn/ownpanel/blob/main/internal/panel/auth.go
    title: internal/panel/auth.go
  - id: errors-go
    resource: https://github.com/danielgtmn/ownpanel/blob/main/internal/panel/errors.go
    title: internal/panel/errors.go
    last_modified: 2026-11-28
---

# Errors

Every service error is a `*panel.Error` with a `Kind` and an optional `Code`.[^errors-go]

| Kind | Meaning | HTTP |
|------|---------|------|
| `Internal` | anything unexpected; detail only in the server log | 500 "something went wrong on the server" |
| `NotFound` | missing **or not visible to this actor** | 404 |
| `Invalid` | bad input | 400 |
| `Conflict` | clashes with existing state | 409 |
| `NotSynced` | saved, but the web server could not be updated yet | 502 |
| `Forbidden` | visible but not allowed (for example a read-only token) | 403 |
| `Unauthenticated` | no or bad credentials | 401 |
| `Throttled` | rate limit | 429 |
| `Unavailable` | a service the panel needs is not there | 502 |
| `TooLarge` | size limit | 413 |
| `NoSpace` | disk full | 507 |

The mapping lives in `internal/api/api.go`.

Error bodies are `{"error": "Sentence."}`;
`writeError` capitalises the first letter. Sign-in failures always say "Wrong
name or password." (`internal/panel/auth.go`).[^api-go] [^auth-go]

# Activity log

Every change is recorded with a specific type (`dns.record.set`,
`backup.recovery_key_shown`, …) and, when a token was used, its name.[^auth-go]
Secrets never appear in activity entries, logs or error messages.[^agents]
Unexpected errors are logged on the server via `slog` and answered with a
generic message.[^api-go]

[^errors-go]: internal/panel/errors.go
[^api-go]: internal/api/api.go
[^auth-go]: internal/panel/auth.go
[^agents]: AGENTS.md, "Rules that are easy to break"
