# Agent skills

Skills that coding agents (Claude Code reads `.claude/skills/`) can use in this
repository.

| Skill | Use |
|-------|-----|
| [`okf`](okf/SKILL.md) | read, write and maintain the knowledge bundle in [`.okf/`](../../.okf/index.md) |
| [`okf-validate`](okf-validate/SKILL.md) | check that `.okf/` follows the format (run before committing changes to it) |

`okf` and `okf-validate` are vendored from
[scaccogatto/okf-skills](https://github.com/scaccogatto/okf-skills) v0.6.0
(MIT, see each folder's `LICENSE`). Local changes: the validator skill is named
`okf-validate` instead of `validate`, and `okf` (`SKILL.md`,
`scripts/okf_init.py`) points at it. The
format specification in `okf/reference/SPEC.md` is © Google LLC under the
Apache License 2.0 (`okf/reference/APACHE-2.0.txt`).

The scripts need Python 3.11+ and PyYAML; `uv run` installs PyYAML on the fly:

```sh
uv run .claude/skills/okf-validate/scripts/okf_validate.py .okf --strict
```
