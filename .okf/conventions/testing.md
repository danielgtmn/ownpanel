---
type: Convention
title: Testing and "done means tested"
description: What has to run before a change counts as done, how CI splits Go tests, and the habits for flaky, concurrent and security-relevant code.
tags: [testing, ci, quality]
generated: { by: claude-code/claude-opus-5-5, at: 2026-11-30T09:15:00Z }
sources:
  - id: contributing
    resource: https://github.com/danielgtmn/ownpanel/blob/main/CONTRIBUTING.md
    title: CONTRIBUTING.md
  - id: ci-yml
    resource: https://github.com/danielgtmn/ownpanel/blob/main/.github/workflows/ci.yml
    title: .github/workflows/ci.yml
  - id: gitsource-fuzz
    resource: https://github.com/danielgtmn/ownpanel/blob/main/internal/gitsource/fuzz_test.go
    title: internal/gitsource/fuzz_test.go
  - id: permissions-test
    resource: https://github.com/danielgtmn/ownpanel/blob/main/internal/panel/permissions_test.go
    title: internal/panel/permissions_test.go
  - id: mcp-test
    resource: https://github.com/danielgtmn/ownpanel/blob/main/internal/mcp/mcp_test.go
    title: internal/mcp/mcp_test.go
  - id: agents
    resource: https://github.com/danielgtmn/ownpanel/blob/main/AGENTS.md
    title: AGENTS.md, Commands and "Done means tested"
    last_modified: 2026-11-28
  - id: appsettings-test
    resource: https://github.com/danielgtmn/ownpanel/blob/main/internal/panel/appsettings_test.go
    title: internal/panel/appsettings_test.go
    last_modified: 2026-11-29
  - id: go-test-group
    resource: https://github.com/danielgtmn/ownpanel/blob/main/scripts/go-test-group.sh
    title: scripts/go-test-group.sh
    last_modified: 2026-11-30
  - id: apps-db-test
    resource: https://github.com/danielgtmn/ownpanel/blob/main/internal/apps/worker/db_test.go
    title: internal/apps/worker/db_test.go
    last_modified: 2026-11-30
---

# Commands

```sh
make test                        # go vet + go test
go test -race ./...              # what CI runs
cd web && npm ci && npm run lint && npm test -- --run && npm run build
INSECURE=1 scripts/smoke.sh      # end-to-end against scripts/dev.sh
actions/publish/publish_test.sh  # the publish action against a real ownpaneld
```

Opt-in tests behind build tags: `-tags live` (real Hetzner DNS), `-tags caddy`
(needs `bin/caddy`, files `real_*_test.go`), `-tags podman` (build and app
isolation, run as root on a prepared server).[^agents]

# Done means tested

Run what you touched. UI changes: run the app and click through the flow in
light and dark, at desktop width and 375 px. Install/update changes: test in a
systemd container. Say explicitly what could not be tested end to end.[^agents]

# CI

`go (vet)` checks formatting and vet and proves that the test groups cover
every package and every `internal/panel` test exactly once. `go (<group>)`
jobs run `scripts/go-test-group.sh` in parallel: `internal/panel` in 5 shards
(slow tests dealt first), `internal/mail/...`, and the rest.[^go-test-group]
Each test binary gets `-timeout 10m`, below the jobs' 15-minute limit, so a
test that hangs fails with the stacks of every goroutine instead of the job
being stopped without a trace.[^go-test-group]
A `changes` job skips jobs whose files did not change.[^ci-yml]

# Habits

* Tests come with the change, in the same pull request.[^contributing]
* Parsers of untrusted input get fuzz tests (for example Git server input in
  `internal/gitsource`, Sieve scripts in `internal/mail/sieve`).[^gitsource-fuzz]
* Permissions are tested as a table of actor kinds against operations.[^permissions-test]
* Each area lists its own MCP tools in its own `_test.go` (`expectTools`), so
  parallel PRs do not edit the same lines.[^mcp-test]
* A test that counts or checks calls to a fake service first stops the
  panel's own timers from calling it meanwhile: the app service fakes drain
  replaced copies after 30 ms, so such tests set `appDrain = time.Hour`
  (#226). Wait for an event instead of sleeping; no retries.[^appsettings-test]
* A test of a size bound sets the smallest limit first and streams the
  oversized input (`io.LimitReader` of zeros) instead of building it in
  memory or keeping it in a fake. Under the race detector, with other
  packages in parallel, a test that held a few GB made the CI runner swap
  until the job's time limit, and the job could not even be cancelled
  (#264).[^apps-db-test]

[^agents]: AGENTS.md, Commands and "Done means tested"
[^go-test-group]: scripts/go-test-group.sh
[^ci-yml]: .github/workflows/ci.yml
[^contributing]: CONTRIBUTING.md
[^gitsource-fuzz]: internal/gitsource/fuzz_test.go
[^permissions-test]: internal/panel/permissions_test.go
[^mcp-test]: internal/mcp/mcp_test.go
[^appsettings-test]: internal/panel/appsettings_test.go
[^apps-db-test]: internal/apps/worker/db_test.go
