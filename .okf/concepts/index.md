# Core concepts

* [Actor and permission checks](actor-and-permissions.md) - Every panel operation takes the acting Actor, and permission checks exist only in internal/panel; API and MCP only translate.
* [Domains, DNS connections and record templates](domains-and-dns.md) - How domains enter the panel (chosen DNS zones or hand-entered), the four domain states, and the preview-first DNS record templates.
* [Typed errors and the activity log](errors-and-activity.md) - Panel errors carry a Kind that the API maps to a status; internal details stay in the server log, and every change becomes a specific activity entry without secrets.
* [Ids are strings at the boundary](ids-at-the-boundary.md) - Every id the panel hands out through API, MCP or web is a JSON string; ids owned by an external system keep that system's numeric type.
* [Sealed secrets and purpose strings](secrets.md) - Secrets in the database are sealed with panzerschrank and <data>/secret.key; the purpose string of each kind is part of the stored format and must never change.
* [Sites, versions and previews](sites-and-versions.md) - A site is a named web property whose uploads become immutable versions; going live or back is an atomic symlink switch, and every kept version has a secret preview address.
* [Users, sessions and access tokens](users-sessions-tokens.md) - The two roles, cookie sessions with their lifetimes, sign-in throttling, and op_ access tokens with scopes and expiry.
