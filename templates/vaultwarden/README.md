Vaultwarden keeps your passwords in your own vault. It works with the Bitwarden apps and browser extensions: point them to this site's address as a self-hosted server.

**After installing**

1. Open the site right away and create your account. Anyone who finds the site can create an account until you turn that off.
2. Once everyone has an account, turn off new accounts: in the app's variables set `SIGNUPS_ALLOWED` to `false`.
3. The admin page (`/admin`) is locked with a random password nobody knows. To use it, set `ADMIN_TOKEN` in the app's variables to a long password of your own; there you can also invite people by e-mail.

The site must be reached over HTTPS, otherwise the vault does not open.

License: AGPL-3.0.
