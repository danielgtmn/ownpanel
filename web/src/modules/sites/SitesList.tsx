import { Button } from '@ui-sdk/react/button'
import { toast } from '@ui-sdk/react/toast'
import { useState } from 'react'
import { errorMessage, isSavedButNotApplied } from '../../shared/api/index.ts'
import { ADD, AREA } from '../../shared/areas/index.ts'
import { usePageTitle } from '../../shared/hooks/index.ts'
import { useMutation, useQuery } from '../../shared/query/index.ts'
import { clearQuery, hrefFor, navigate, navigateTo, prefilledDomain, useSearchParams } from '../../shared/routing/index.ts'
import { useSession } from '../../shared/session/index.ts'
import { EmptyState, ErrorState, ExternalIcon, LoadingState, PageHeader, StatusBadge } from '../../shared/ui/index.ts'
import { appsOffered, createAppSite, listSites, saveSite } from './api.ts'
import { useSiteApp } from './useSiteApp.ts'
import { DEFAULT_APP_SETTINGS, hasContent, isApp, releaseTimestamp } from './releases.ts'
import { appVersionsOf, kindText, mainAddress, publishedText, siteStatus } from './sitePage.ts'
import { SiteFormDialog, type SiteKind } from './SiteFormDialog.tsx'
import { templatesHref } from './templates.ts'
import type { Site } from './types.ts'

function SiteRow({ site, showOwner }: { site: Site; showOwner: boolean }) {
  const app = isApp(site)
  const appState = useSiteApp(site.name, { enabled: app && hasContent(site), poll: false })
  const status = siteStatus(
    site,
    app ? appVersionsOf(appState) : undefined,
  )
  const address = mainAddress(site.domains)
  const published = publishedText(site)
  return (
    <li className="site-row">
      <div className="site-row-status">
        <StatusBadge tone={status.tone}>{status.label}</StatusBadge>
      </div>
      <div className="site-row-main">
        <a className="site-row-name" href={hrefFor('sites', site.name)}>
          {site.name}
        </a>
        {address ? (
          <a className="inline-link site-row-address" href={address} target="_blank" rel="noreferrer noopener">
            {site.domains[0]}
            {site.domains.length > 1 ? <span className="muted"> +{site.domains.length - 1}</span> : null}
            <span className="visually-hidden"> (opens in a new tab)</span>
            <ExternalIcon />
          </a>
        ) : (
          <span className="muted site-row-address">No domain yet</span>
        )}
      </div>
      <ul className="site-row-facts">
        <li>{kindText(site)}</li>
        {showOwner ? <li>Owner: {site.owner}</li> : null}
        <li>
          {published ? (
            <>
              Published <time dateTime={releaseTimestamp(site.current_release)}>{published}</time>
            </>
          ) : (
            'Nothing published yet'
          )}
        </li>
      </ul>
    </li>
  )
}

export function SitesList() {
  const sites = useQuery({ queryKey: ['sites'], queryFn: listSites })
  const offer = useQuery({ queryKey: ['apps-offered'], queryFn: () => appsOffered().catch(() => false) })
  const { isAdmin } = useSession()
  const [creating, setCreating] = useState(false)
  const query = useSearchParams()
  const wantsNew = query.has('new')
  const domain = prefilledDomain(query)
  usePageTitle(AREA.sites)
  const createSite = useMutation({
    mutationFn: ({ name, domains, kind, image }: { name: string; domains: string[]; kind: SiteKind; image: string }) =>
      kind === 'app' ? createAppSite(name, domains, { ...DEFAULT_APP_SETTINGS, image }) : saveSite(name, domains),
  })

  const canRunApps = offer.status === 'success' && offer.data
  const newSiteButton = (
    <>
      {canRunApps ? <Button onClick={() => navigateTo(templatesHref())}>{ADD.template}</Button> : null}
      <Button data-variant="solid" onClick={() => setCreating(true)}>
        {ADD.site}
      </Button>
    </>
  )

  async function create(name: string, domains: string[], kind: SiteKind, image: string) {
    try {
      await createSite.mutateAsync({ name, domains, kind, image })
    } catch (error) {
      if (!isSavedButNotApplied(error)) throw error
      toast.warning(errorMessage(error))
    }
    setCreating(false)
    navigate('sites', name)
  }

  return (
    <>
      <PageHeader
        title={AREA.sites}
        description={isAdmin ? 'Every site on this server.' : 'Everything you publish on this server.'}
        actions={sites.status === 'success' && sites.data.length > 0 ? newSiteButton : null}
      />
      {sites.status === 'pending' ? <LoadingState label="Loading your sites…" /> : null}
      {sites.status === 'error' ? (
        <ErrorState title="Couldn't load your sites" message={errorMessage(sites.error)} onRetry={() => sites.refetch()} />
      ) : null}
      {sites.status === 'success' && sites.data.length === 0 ? (
        <EmptyState
          title="No sites yet"
          description="Add your first site, then upload its files to put it online."
          action={newSiteButton}
        />
      ) : null}
      {sites.status === 'success' && sites.data.length > 0 ? (
        <ul className="site-list" aria-label="Your sites">
          {sites.data.map((site) => (
            <SiteRow key={site.name} site={site} showOwner={isAdmin} />
          ))}
        </ul>
      ) : null}
      <SiteFormDialog
        open={creating || wantsNew}
        onOpenChange={(open) => {
          setCreating(open)
          if (!open) clearQuery()
        }}
        mode="create"
        initialDomains={wantsNew && domain ? [domain] : undefined}
        takenNames={sites.status === 'success' ? sites.data.map((site) => site.name) : []}
        offerApps={canRunApps}
        onSubmit={create}
        onChooseTemplate={() => {
          setCreating(false)
          navigateTo(templatesHref())
        }}
      />
    </>
  )
}
