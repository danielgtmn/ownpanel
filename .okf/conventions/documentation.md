---
type: Convention
title: Documentation
description: User docs live in wiki/ and change in the same PR as the behaviour; this bundle changes with the rules it describes; the roadmap changes once per release.
tags: [docs, wiki, process]
generated: { by: claude-code/claude-opus-5-5, at: 2026-11-28T21:00:00Z }
sources:
  - id: agents
    resource: https://github.com/danielgtmn/ownpanel/blob/main/AGENTS.md
    title: AGENTS.md, incl. "Project knowledge (.okf)"
    last_modified: 2026-11-28
---

# Rules

* User documentation lives in `wiki/` and is copied to the GitHub wiki by
  `wiki.yml`. Edit it in the repository.
* Update the area's page, `wiki/API.md` and `wiki/MCP.md` in the same PR as
  the behaviour they describe (and the README where it covers the same).
* **Not** `wiki/Roadmap.md`: it changes once, in the PR that prepares a
  release, because per-feature roadmap edits kept conflicting.
* Rules for agents are in `AGENTS.md` and `web/AGENTS.md`; this bundle
  (`.okf/`) summarises them and the reasons behind them, and links back
  rather than replacing them.[^agents]
* A PR that changes a rule, decision, stored format or subsystem updates the
  matching concept here in the same PR and adds a dated line to `log.md`.
  Retired concepts are marked `status: deprecated`, not deleted.
* The skills `okf` and `okf-validate` in `.claude/skills/` write and check the
  bundle; run the validator with `--strict` before committing.

[^agents]: AGENTS.md, incl. "Project knowledge (.okf)"
