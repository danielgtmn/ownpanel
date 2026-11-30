# Decisions

* [Typed ablage repositories instead of hand-written SQL](ablage-store.md) - internal/store moved from SQL migrations and joins to typed ablage repositories with string ids, converted once at startup.
* [Project quotas for the data of apps](app-data-project-quota.md) - Each app's /data is limited by an ext4 project quota on the existing app disk, set by root from limits the app service asks for, instead of a loop image per app or a FUSE layer.
* [Backups in two layers](backup-two-layers.md) - Blob transport (depot) is a separate module from the backup format (internal/backup/repo), so the transport can be reused beyond backups.
* [The panel manages only chosen DNS zones](chosen-dns-zones.md) - Connecting a DNS account only grants access; zones appear in the panel when a person chooses them or their own sites use them.
* [DNS templates are all or nothing](dns-templates-all-or-nothing.md) - A DNS record template is applied completely or not at all, after a preview, because a half-applied provider setup is worse than none.
* [E-mail moved to OwnMail](email-moved-to-ownmail.md) - The mail service left ownpanel for its own project, OwnMail; the panel no longer sends mail itself, and updates stop the old mail service but keep its data.
* [Git fetch inside the panel process](git-fetch-in-process.md) - Deploy-key sites are fetched by ownpanel's own Git protocol code in internal/gitsource instead of the git binary or ssh.
* [ownpanel.dev serves the stable installer](install-script-from-stable.md) - The website's /install.sh is taken from the latest stable release tag at build time, not from main.
* [Own Sieve interpreter for mail filters](own-sieve-interpreter.md) - Deprecated: e-mail moved to OwnMail. Mail filters and out-of-office use a Sieve interpreter written for ownpanel, because the available Go library lacked needed extensions and limits.
* [Preview links carry a key](preview-link-secrecy.md) - A preview address alone is not secret because certificate transparency publishes host names, so every preview link also carries a 160-bit key.
* [Rootless Podman for builds and apps](rootless-podman-builds.md) - Untrusted build and app code runs in rootless Podman under dedicated users, controlled through narrow sockets the panel cannot use to pass paths, mounts or options.
* [App templates as folders compiled into the binary](templates-in-folders.md) - App templates are one folder each under templates/ (template.json, icon.svg, README.md), embedded into ownpaneld and validated all or nothing, instead of a downloadable catalog.
