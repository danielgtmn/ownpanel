# Users and Access

## Roles

| Role | Can |
|---|---|
| **Admin** | see and manage all sites; manage users; read the activity log; plus everything a member can |
| **Member** | create sites and see and manage only the sites they created; change their own password and e-mail address; create access tokens; connect their own DNS accounts |

The first admin is created during setup. Admins add further people under **People** (`POST /api/users`) with a name, an optional e-mail address, a password and a role. Admins can change a person's role, e-mail address or password, turn off their two-factor sign-in, and delete a person. Each person's row has **Set new password** as a button; the other actions (e-mail address, role, turning off two-factor sign-in, **Remove**) are in its **More** menu.

Refused by design:

- The last admin cannot be deleted or made a member.
- A person who still owns sites cannot be deleted.
- Deleting a person also deletes their sessions, access tokens and DNS connections.

### Names and passwords

- **User name:** 3 to 32 characters: lowercase letters, digits, dots, underscores and hyphens. Input is trimmed and lowercased.
- **Password:** 10 to 200 characters. No other rules. Stored as an argon2id hash.
- **E-mail address:** optional. Each address can belong to one person only (compared without regard to case). People can sign in with it instead of their name, and a link to choose a new password goes only to it. Admins set it when adding or editing a person; everyone can set or remove their own under **E-mail address** in the account menu, which asks for their current password.

## Forgot password

The sign-in screen offers **Forgot your password?** only when the panel can send e-mail itself: the mail service is connected, the panel has a domain, and that domain or one of its parent domains is an active mail domain. The link is sent from `no-reply@` that mail domain, through the panel's own mail server.

- Enter the e-mail address of your account. The answer is the same whether or not the address belongs to someone, so it does not reveal who has an account.
- No link is sent to an address in a mail domain of this panel that belongs to another member: they could read it. Use an address in your own mail domain, an administrator's, or one elsewhere.
- The e-mail contains a link to `https://<panel domain>/#/reset-password?token=…`, built from the panel domain at the time of the request. It works **once** and for **1 hour**.
- Choosing a new password there ends all of that person's sessions; then they sign in with the new password.
- At most 3 links per address and 20 requests per network address within an hour.
- A person without an e-mail address cannot reset their password themselves; an admin sets a new one under **People**.
- If the e-mail cannot be handed to the mail server, this is written to the log and to the activity log (`account.password_reset_failed`); the person still sees the same answer.

## Setup code

While no user exists, ownpaneld writes a one-time code to `<data>/setup-code` (mode 0600) and logs the path. Creating the first admin needs this code (letters are case-insensitive). Wrong codes count as failed attempts for the throttle below. Once the first admin exists, the file is deleted and `POST /api/setup` always answers `409`.

## Sessions

- Signing in with name and password starts a session. It ends after **3 days without use**; every use pushes that back, but never past **30 days** after signing in. Then you sign in again.
- Over HTTPS the browser gets the cookie `__Host-ownpanel_session` (`Secure`, `HttpOnly`, `SameSite=Strict`, `Path=/`, no `Domain`). Over plain HTTP, as in local development, it is `ownpanel_session` without `Secure`. After an update from a version that used `ownpanel_session` over HTTPS, the old cookie is removed and you sign in once more.
- Only a hash of the session secret is stored.
- Changing your password ends all your other sessions. An admin setting a person's password, and choosing a new password with a link, ends all of that person's sessions (for an admin setting their own password under **People**: this one too).
- Signing out ends the session. **Sign out everywhere** in the account menu ends all of your sessions on every device, this one included; access tokens keep working. Expired sessions are cleaned up whenever someone signs in.

Requests made with the cookie that change something must send the header `X-Ownpanel-Request: 1`; see [[API|API]].

## Two-factor sign-in

Everyone can turn on two-factor sign-in for their own account under **Two-factor sign-in** in the account menu. Signing in then takes the password and a 6-digit code from an authenticator app (Google Authenticator, Microsoft Authenticator, Aegis, 1Password, …), so a password alone is not enough.

- **Turning it on:** scan the QR code with the app (or type in the key shown below it), then enter a code from the app to confirm. The panel then shows **10 backup codes** once. Each one signs in one time instead of a code from the app, for when the phone is lost; keep them apart from the phone.
- **Signing in:** after the right password the sign-in page asks for the code. It may take an app code or a backup code. The waiting sign-in lasts 5 minutes; then sign in with the password again. Each app code works once, and codes from the 30 seconds before and after are accepted for clocks that are a little off.
- **New backup codes** and **Turn off** in the same dialog need a code from the app or a backup code, so a computer left signed in is not enough.
- **Codes are limited** to 5 tries per person within 15 minutes, for turning it on, signing in, new backup codes and turning it off together; a right code starts the count again. After that, codes are refused (`429`) until the window passes.
- **Lost the phone and the backup codes:** an admin turns it off for that person under **People** (**Turn off two-factor sign-in**) after checking who asks. People shows who has it on. Admins cannot do this for themselves (that needs a code); another admin can.
- **Access tokens are not affected**: they never sign in with a password, so scripts and MCP keep working with two-factor sign-in on. Managing your own two-factor sign-in needs a password sign-in, not a token; an admin turning it off for someone else follows the rules of the other admin changes to people.
- The key the app shares with the panel is stored encrypted with `<data>/secret.key`. **Back that file up**: without it (for example after restoring only the database), nobody with two-factor sign-in can sign in ("cannot be checked right now"; the reason is in the server log) until an admin turns it off for them. Backup codes are stored only as hashes.

Passkeys are not supported yet.

## Login throttling

After 5 failed attempts for the same account within 15 minutes, from whatever address, further attempts are refused (`429`, "try again in N minutes") until the window passes. A successful sign-in clears the count. The same limit applies to the "current password" check when changing your password or e-mail address, and to the setup code (per address). In addition, one address may fail at most 20 sign-ins within 15 minutes across all names; successful sign-ins do not count, so people sharing an address (an office, a VPN) are not turned away. The counts are stored in the database, so restarting ownpaneld does not reset them.

Because the limit is per account, someone who knows a name or address can keep that person from signing in for 15 minutes at a time; see [[Security|Security]].

Checking a password takes a lot of memory and time on purpose. At most 16 sign-ins and password changes are checked at once; while all are busy, further ones get `429` ("try again in a minute") right away.

A name that does not exist takes as long as a wrong password, so the answer does not reveal which names exist.


## Access tokens

Access tokens let scripts, CI and AI agents use the API and MCP without a password.

- Every user can create tokens (**Access tokens** → **Add token**). A token starts with `op_` and is **shown once**; only its SHA-256 hash is stored. The dialog that shows it also says where to use it: the address for AI assistants (`/mcp` on the panel's address), the guide for publishing from GitHub and the one for scripts.
- A token has a name (1 to 64 characters), an access level and a scope:
  - **Access:** `read` (can only look) or `write`.
  - **Scope:** all the user's sites, or a chosen list (at least one site, each must be visible to you).
- A token can expire: when creating it you choose 30 days, 90 days (suggested), 1 year or never (the API accepts 1 to 3650 days). An expired token is refused like an unknown one (`401`), including its open upload links. It stays in the list, marked as no longer working, until you delete it.
- A token never has more rights than its user has right now: if the user is demoted or deleted, the token follows.
- If a site that a limited token names is deleted, it is removed from the token's list.
- Tokens can only be created, listed and revoked when **signed in with a password**, not with another token. The list shows name, access, sites, creation time, last use and expiry.
- Revoking a token also invalidates its open upload links.

### What each kind of credential may do

"Own sites" means: sites the person created; for an admin, all sites. A limited token is further restricted to the sites in its list.

| Operation | Password sign-in | Token `read` | Token `write`, all sites | Token `write`, limited |
|---|---|---|---|---|
| List / show sites, versions | yes | yes | yes | only its sites |
| Domain status of a site | yes | yes | yes | its sites |
| Create a site | yes | no | yes | no |
| Change a site's domains | yes | no | yes | its sites |
| Delete a site | yes | no | yes | no |
| Publish, make a version live, create an upload link | yes | no | yes | its sites |
| "Point to this server" | yes | no | yes | its sites |
| Show server addresses | yes | yes | yes | yes |
| List DNS zones and records | yes | yes | yes | no |
| Change or delete DNS records | yes | no | yes | no |
| Add, check, remove DNS connections | yes | no | yes | no |
| List DNS connections | yes | yes | yes | no |
| Choose which DNS domains are in the panel | yes | no | yes | no |
| Manage access tokens | yes | no | no | no |
| Change own password or e-mail address, two-factor sign-in | yes | no | no | no |
| List, create, change, delete users; read activity log | admins only | no | admins only | no |

Notes:

- Rows marked "admins only" need the admin role **and** a password sign-in or an unrestricted `write` token. A `read` or limited token of an admin cannot manage users or read the log.
- Sites a person may not see answer "not found", the same as missing sites.
- DNS connections belong to the person who added them. Admins see everyone's connections (name and owner, never the token) and can remove them, but can only read and change records through their own. See [[DNS|DNS]].
- MCP accepts only tokens, never the cookie, and applies the same rules; see [[MCP|MCP]].
- A program a person connected by signing in (OAuth, only with a panel domain) has that person's rights, like their unrestricted `write` token, but only on `/mcp`. People see and remove their programs under **Connected programs** in the account menu.

## Activity log

Admins can read the newest entries (web interface: **Activity**; API: `GET /api/activity?limit=50`, 1 to 200, default 50). Each entry has a time, an actor, an action, a target and a detail. When a token was used, the actor reads `<user> via token <token name>`; for a connected program, `<user> via program <program>` (the address it describes itself at, or the name it gave itself).

| Action | When |
|---|---|
| `setup` | first admin created |
| `account.login` | someone signed in (detail "with two-factor sign-in" when a code was entered) |
| `account.oauth_grant`, `account.oauth_revoke` | someone allowed a program to use the panel as them (see [[MCP\|MCP#connect-with-sign-in-oauth]]), or disconnected it |
| `account.two_factor` | someone turned their two-factor sign-in on or off, or made new backup codes |
| `account.password` | someone changed their own password |
| `account.email` | someone changed or removed their own e-mail address |
| `account.password_reset` | a person chose a new password with a link from an e-mail (entries from before ownpanel named the person show "Someone") |
| `account.password_reset_failed` | a link to choose a new password could not be sent |
| `account.logout_everywhere` | someone signed out everywhere |
| `user.create`, `user.update`, `user.delete` | admin changes to people (including turning off someone's two-factor sign-in) |
| `token.create`, `token.delete` | token created or revoked |
| `site.create`, `site.domains`, `site.delete` | site changes |
| `site.publish`, `site.make-live` | new version, version switched |
| `site.upload-link` | upload link created |
| `dns.connect`, `dns.disconnect` | DNS connection added or removed |
| `dns.zone.adopt`, `dns.zone.release` | a domain is managed in the panel, or no longer |
| `domain.add`, `domain.remove` | a domain whose DNS is managed elsewhere was added to the panel, or removed |
| `dns.record.set`, `dns.record.delete`, `dns.point` | DNS changes |
| `github.connect`, `github.install`, `github.disconnect` | GitHub account connected (the app was created), repositories chosen, connection removed; never a key or secret |

Passwords, tokens, links to choose a new password and DNS API tokens are never logged, and e-mail addresses are not written to the activity log; TXT values longer than 60 characters are replaced by their length. Failed sign-ins are not logged.
