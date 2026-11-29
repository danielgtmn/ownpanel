# web

The panel's web interface: React 19 + TypeScript + Vite, built with ui-sdk.

## ui-sdk

Before using ui-sdk, follow the `ui-sdk` skill if it's installed
(`.agents/skills/ui-sdk/SKILL.md`), and read
`node_modules/@ui-sdk/react/docs/llms.txt`. To build a new component, also
search `node_modules/@ui-sdk/react/docs/core.md` by heading, and read
`rendering.md` next to it.

## Structure

- `src/app/` is the shell: layout, sidebar navigation, routing, global styles.
- `src/account/` is the account area for mailbox users. It renders instead of
  the panel when the page was opened on the mail server's name (the panel
  marks `index.html` with `<meta name="ownpanel-mail-host">` there), never
  loads the panel's session and talks only to `/account/api/` of the mail
  service. It is loaded on demand like a page.
- `src/shared/` holds code every module may use: `api/` (API client, shared
  lookups), `query/` (data loading, see below), `session/` (signed-in person, `useSession()`, name and password
  rules), `format/` (dates), `routing/`, `hooks/`, `ui/` (small UI pieces and
  the inline icons; there is no icon library), `families/` (domain families,
  their status and the row type of the sidebar), `dns/` (connected accounts
  and the domains managed in the panel: requests, types and helpers used by
  the DNS module, Settings and the domain page), `backups/` (a new
  recovery key: kept in memory above the pages and shown by the shell until
  the person confirms they saved it, so going back or being signed out can't
  lose it; while it is shown the page doesn't reload for a newer panel
  version, see `holdReload()` in `api/`).
- `src/modules/<name>/` is one self-contained area of the panel (for example
  `sites`). A module exports a single `PanelModule` from its `index.ts` and is
  listed in `src/modules/registry.ts`. Modules never import from each other.
  `PanelModule.visible` hides a module (and its address) from people it
  doesn't apply to, for example administrator-only areas.
- Pages load on demand. `PanelModule.page` is a loader,
  `() => import('./SitesPage.tsx').then((page) => page.SitesPage)`, and the
  shell renders it through `ModulePage` (`src/app/ModulePage.tsx`), which
  shows the loading state and, if the download fails (for example after an
  update), an error with a reload action. Everything else in a module's
  `index.ts` (label, `railEntry`, `overviewRow`, `familyRows`, `visible`) is
  in the first download: keep it light and never import a page there
  statically, or the page lands back in the main bundle. Other parts that
  only some people see use `lazyPage()` inside `PageFrame` the same way
  (the domain overview, the start page at `#/`, the first-run wizard).
- `vite.config.ts` puts React and the parts of ui-sdk the first screen needs
  into their own files so they stay cached across updates.

## Navigation

The shell (`src/app/Shell.tsx`, `src/app/sidebar/`) draws a sidebar organised
by domain: a narrow rail with an "All" tile and an add menu at the top, one
tile per domain family in the middle (only this part scrolls) and the module
entries and account at the bottom, and a column with the rows of the
selected tile, titled by an `h2`. On a phone the sidebar is a drawer (the
rail keeps to its icons on narrow screens) and the top bar shows the page's
title. Modules hang
into it only through optional fields on `PanelModule` (the rail tile and the
overview row both show the module's `label`):

- `railEntry: { icon }` adds an icon tile to the rail's bottom group
  (Settings, People, …). It follows `visible`, so admin-only modules stay
  hidden from members.
- `overviewRow: { icon, count }` adds a row with a count to the
  column of the "All" tile. `count` gets everyone's `DomainSources`.
- `familyRows(family)` returns the rows a module contributes to one domain
  family (`FamilyRow` from `src/shared/families`): label, link, icon, an
  optional hint, count or status dot, and `isCurrent(route)`, which decides
  which row and which tile light up when a page is opened by its address.

Row order follows `registry.ts`. A family is a registrable domain
(`registrableDomain()` in `src/shared/families/suffix.ts`, a heuristic, see the
comment there); `#/d/<family>` opens its overview. The sidebar reloads after
every request that changed something, like all data on screen (see Data).
Pages can be opened with a query that starts an action: `#/sites?new=1`,
`#/redirects?new=1`, `#/dns?add=1` (with `&domain=` to fill it in),
`#/settings/services?connect=1`, `#/settings/mail?mail=1` (`mail=name`
also opens the mail server's name), `#/settings?panel=1` (the panel
address), `#/sites/<name>/settings?link=1` (link a source);
`#/redirects?family=example.com` filters the list. A page with tabs or
sub-pages keeps them in the address as a segment (`#/sites/<name>/domains`,
`#/settings/sites`); the first is the plain address. Build links to Settings
with `settingsHref()` from `src/shared/routing`; Settings still sends old
links that carry only a query (`#/settings?mail=1`, `?connect=1`,
`?github=…`) to the right sub-page. Read queries with `useSearchParams()`
and call `clearQuery()` once such a query is used up.

What uses a domain (`uses` of zones and domains, and of a refused delete
with code `in_use`, read by `usesFromError()`) is shown with `UsedBy` from
`src/shared/dns`, which turns each `{kind, name, domains}` into a link
(`linkFor()`); never parse the `used_by` text. Row actions use `RowActions`
from `src/shared/ui`: the common action as a button, the rest in More.

## Data

Pages load server data with `useQuery` from `src/shared/query` (never import
`@tanstack/react-query` directly). Keys are arrays starting with the area
(`['sites', name, 'runs']`); one key always means the same loader, so put
shared keys next to the loader. Poll with `refetchInterval`, not timers.
Failures are not retried: show `ErrorState` with
`onRetry={() => query.refetch()}`.

Changes go through `useMutation` in the component, one mutation per action
(the row's id in the variables for lists), awaited with
`mutation.mutateAsync(variables)` so buttons and dialogs show the busy state.
**Every change refreshes by itself**, also a failed one: it marks all queries
as outdated and `mutateAsync` resolves once what is on screen has loaded
again. So don't refetch after a change. Exceptions:

- `meta: { slow: true }` on a query looked up outside the panel (DNS
  answers, a provider's zones and records, mail health, panel address
  checks; the sidebar, which lists the zones): it
  loads again, but changes don't wait for it; await its `refetch()` where
  the fresh value must show right after a change.
- `meta: { refreshAfterChanges: false }` on data that is slow to look at and
  can't change by a change in the panel (the backups stored at a target).
- `meta: { changesNoData: true }` on a mutation that alters nothing on the
  pages (signing out, looking at a repository), and `changesNoData: true`
  for such a `request()` outside a mutation.

A change started from a button or a confirmation (delete, start, switch)
shows its failure as a toast: `meta: { errorToast: true }` (or a function
for its own text, `null` for none), awaited with
`wentThrough(mutation.mutateAsync(v))` instead of try/catch. A 502 the
server marks `not_applied` ("saved, but not applied yet") is a warning, any
other 502 an error (an outside service failed and nothing changed). Changes
made in a form leave `errorToast` out and show the failure next to the
fields; a mutation used by both gets two mutations. To leave a page whose
data a change removes (deleting a site), navigate in the mutation's
`onSuccess`, before the refresh would load it again.

Finished changes aren't kept (`gcTime: 0` is the default for mutations,
since their variables and answers can hold passwords, codes or new secrets);
show a secret a change returns from component state, never from
`mutation.data` or a query. Signing out clears all loaded data. In tests,
wrap with `withQuery()` from `src/shared/query/testing.tsx` and fill in
answers with `setQueryData`.

## Names, actions and headings

- **Area names** come from `AREA` in `src/shared/areas`: a module's `label`
  is the name in the rail, the row of "All domains", its page title and
  links in text ("Domains & DNS", not "DNS domains" here and "DNS" there).
  Within one domain's column an area is just its short name (`DOMAIN_DNS`).
  Program access is one pair: **Access tokens** (made here, handed to a
  program) and **Connected programs** (programs that sent you to sign in).
- **Add** creates something: the Add menu, header buttons, dialog titles and
  their submit buttons say "Add …" (`ADD` in `src/shared/areas`), never
  "New …" or "Create …". E-mail is the exception: it is **turned on** for a
  domain that exists. A list's add button sits in the page header once the
  list has loaded with entries; while it is empty the empty state carries
  it instead (never both, never neither).
- **Delete** when something is destroyed (a site, a token, a mailbox, an app
  password, a redirect, a record); **Remove** when it is only taken off the
  panel or a list and lives on elsewhere (a connected account, a backup
  place, a person's access, a connected program). An action that has its
  own opposite keeps it (Link/Unlink, Turn on/Turn off, Stop sharing). The
  confirm button names the thing ("Delete token", "Remove place"), never a
  bare "Delete", "Remove" or "Continue".
- A button "Change" opens a dialog titled "Change …", "Edit" one titled
  "Edit …".
- **Headings**: the page title is the only `h1` (`PageHeader`). Lists live in
  a `Section` (`h2`) and their row titles are `h3`. `EmptyState` and
  `ErrorState` take the next level below the `Section` they are in by
  themselves (`inSection` for a section that isn't a `Section`). After
  navigating, the shell moves focus to the page's `h1` and names `<main>`
  with the page title (`usePageTitle`), which the phone's top bar shows too.
- Things that send people outside the panel for what it can't do (restoring
  a whole server, setting up a program with a token) link to the guide with
  `guideHref()` from `src/shared/routing`.

## Rules

- Text shown to people describes what happens for them. No library,
  protocol or implementation names in labels, titles, hints or messages.
  "Cache time", not "TTL"; "point it to these addresses", not record types.
- Passwords and token secrets are never written to storage or logs.
- The build output goes to `../internal/webui/dist`, which the Go daemon embeds.
