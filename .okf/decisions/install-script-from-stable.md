---
type: Decision
title: ownpanel.dev serves the stable installer
description: The website's /install.sh is taken from the latest stable release tag at build time, not from main.
tags: [decision, website, releases]
generated: { by: claude-code/claude-opus-5-5, at: 2026-11-28T21:00:00Z }
sources:
  - id: website-readme
    resource: https://github.com/danielgtmn/ownpanel/blob/main/website/README.md
    title: website/README.md
  - id: install-script
    resource: https://github.com/danielgtmn/ownpanel/blob/main/website/scripts/install-script.mjs
    title: website/scripts/install-script.mjs
---

# Decision

The ownpanel.dev build downloads `install.sh` from the latest stable release
tag and fails if it cannot.[^website-readme]

# Why

`main`'s `install.sh` can be far ahead of the stable release and expect files
only the next release ships. The copy at the tag is the one packed into that
release, so installer and archive always match.[^install-script]

# Related

Features that only exist in nightly are marked "Nightly" on the website and
planned ones "Planned"; the marks are removed after the next stable release
(see `website/README.md`).[^website-readme]

[^website-readme]: website/README.md
[^install-script]: website/scripts/install-script.mjs
