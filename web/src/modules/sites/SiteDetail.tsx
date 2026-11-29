import { confirm } from '@ui-sdk/react/alert-dialog'
import { Button } from '@ui-sdk/react/button'
import { toast } from '@ui-sdk/react/toast'
import { useState } from 'react'
import {
  errorMessage,
  isNotFound,
  isSavedButNotApplied,
  listRedirects,
  listSiteRedirects,
} from '../../shared/api/index.ts'
import { usePageTitle } from '../../shared/hooks/index.ts'
import { useMutation, useQuery } from '../../shared/query/index.ts'
import { hrefFor, navigate } from '../../shared/routing/index.ts'
import { useSession } from '../../shared/session/index.ts'
import {
  ArrowLeftIcon,
  EmptyState,
  ErrorState,
  LoadingState,
  PageHeader,
  Section,
  StatusBadge,
} from '../../shared/ui/index.ts'
import { deleteSite, getSite, saveSite } from './api.ts'
import { AppSection } from './AppSection.tsx'
import { AppDataSection } from './AppDataSection.tsx'
import { AppSettingsSection, AppVariablesSection } from './AppSettingsSection.tsx'
import { deleteDataText, getAppData } from './appData.ts'
import { BackupExclusionSection } from './BackupExclusionSection.tsx'
import { showsSiteBackupSwitch } from './backupExclusion.ts'
import { BackupVersionsSection } from './BackupVersionsSection.tsx'
import { DomainsStatus } from './DomainsStatus.tsx'
import { MainAddressSection } from './MainAddressSection.tsx'
import { PathRedirectsSection } from './PathRedirectsSection.tsx'
import { PublishSection } from './PublishSection.tsx'
import { formatReleaseDate, hasContent, isApp } from './releases.ts'
import { RunsSection } from './RunsSection.tsx'
import { SiteFormDialog } from './SiteFormDialog.tsx'
import { SourceSection } from './SourceSection.tsx'
import { VersionsSection } from './VersionsSection.tsx'
import type { Site } from './types.ts'

const backLink = (
  <a className="inline-link" href={hrefFor('sites')}>
    <ArrowLeftIcon />
    All sites
  </a>
)

function Loaded({ site, reload }: { site: Site; reload: () => Promise<void> }) {
  const [editing, setEditing] = useState(false)
  const { isAdmin } = useSession()
  const live = hasContent(site)
  const app = isApp(site)
  const redirects = useQuery({ queryKey: ['redirects'], queryFn: listRedirects })
  const pathRedirects = useQuery({ queryKey: ['sites', site.name, 'redirects'], queryFn: () => listSiteRedirects(site.name) })
  const saveSiteDomains = useMutation({ mutationFn: (domains: string[]) => saveSite(site.name, domains) })
  const removeSite = useMutation({ mutationFn: () => deleteSite(site.name), meta: { errorToast: true, notAppliedWarning: true } })

  async function redirectsChanged() {
    await Promise.all([redirects.refetch(), pathRedirects.refetch()])
  }

  async function mainAddressChanged() {
    await Promise.all([reload(), redirectsChanged()])
  }

  async function saveDomains(_name: string, domains: string[]) {
    try {
      await saveSiteDomains.mutateAsync(domains)
      toast.success('Domains saved.')
    } catch (error) {
      if (!isSavedButNotApplied(error)) throw error
      toast.warning(errorMessage(error))
    }
    setEditing(false)
    await Promise.all([reload(), redirectsChanged()])
  }

  async function remove() {
    // An app's stored data goes with it: say how much.
    const data = app ? await getAppData(site.name).catch(() => null) : null
    const yes = await confirm({
      title: `Delete ${site.name}?`,
      description: app
        ? `The site goes offline. ${deleteDataText(data)} This can't be undone.`
        : 'The site goes offline and all its files and versions are deleted. This can\'t be undone.',
      confirmLabel: 'Delete site',
      cancelLabel: 'Cancel',
    })
    if (!yes) return
    try {
      await removeSite.mutateAsync()
      toast.success(`${site.name} was deleted.`)
    } catch (error) {
      // The toast is already shown (meta.errorToast). Saved but not applied yet: the site is gone anyway.
      if (!isSavedButNotApplied(error)) {
        await reload().catch(() => undefined)
        return
      }
    }
    navigate('sites')
  }

  return (
    <>
      <PageHeader
        back={backLink}
        title={site.name}
        meta={
          <>
            <StatusBadge tone={live ? 'positive' : 'neutral'}>{live ? 'Live' : 'No content yet'}</StatusBadge>
            {live ? <span className="muted">Published {formatReleaseDate(site.current_release)}</span> : null}
            {app ? <span className="muted">App</span> : null}
            {isAdmin ? <span className="muted">Owner: {site.owner}</span> : null}
          </>
        }
      />
      <AppSection site={site.name} />
      {app ? null : (
        <PublishSection name={site.name} previewAddresses={site.preview_addresses === true} onPublished={reload} />
      )}
      <VersionsSection site={site} onChanged={reload} />
      {app ? <AppDataSection site={site.name} /> : null}
      {app ? <AppSettingsSection site={site} onChanged={reload} /> : null}
      {app ? <AppVariablesSection site={site} onChanged={reload} /> : null}
      {site.backups && !app ? (
        <BackupVersionsSection
          key={site.backup_excluded ? 'left-out' : 'backed-up'}
          site={site.name}
          excluded={site.backup_excluded === true}
          onRestored={reload}
        />
      ) : null}
      <SourceSection site={site.name} />
      <RunsSection site={site.name} app={app} />
      <Section
        title="Domains"
        description="Visitors reach this site on these domains."
        actions={
          <Button onClick={() => setEditing(true)}>
            Change<span className="visually-hidden"> domains</span>
          </Button>
        }
      >
        {site.domains.length > 0 ? (
          <DomainsStatus siteName={site.name} domains={site.domains} />
        ) : (
          <p className="muted">No domains yet. Add one so visitors can find your site.</p>
        )}
      </Section>
      <MainAddressSection
        site={site}
        redirects={redirects}
        pathRedirects={pathRedirects.status === 'success' ? pathRedirects.data : []}
        onChanged={mainAddressChanged}
      />
      <PathRedirectsSection site={site} redirects={pathRedirects} onChanged={redirectsChanged} />
      {showsSiteBackupSwitch(site) ? <BackupExclusionSection site={site} onChanged={reload} /> : null}
      <Section
        title="Delete site"
        description={
          app
            ? 'Takes the site offline and removes the app, all its versions and the data it stores.'
            : 'Takes the site offline and removes its files and all versions.'
        }
        tone="danger"
      >
        <Button data-variant="destructive" onClick={remove}>
          Delete site
        </Button>
      </Section>
      <SiteFormDialog
        open={editing}
        onOpenChange={setEditing}
        mode="edit"
        initialName={site.name}
        initialDomains={site.domains}
        onSubmit={saveDomains}
      />
    </>
  )
}

export function SiteDetail({ name }: { name: string }) {
  const site = useQuery({ queryKey: ['sites', name], queryFn: () => getSite(name) })
  usePageTitle(site.status === 'success' ? site.data.name : null)

  if (site.status === 'pending') return <LoadingState label="Loading site…" />
  if (site.status === 'error') {
    if (isNotFound(site.error)) {
      return (
        <EmptyState
          title="Site not found"
          description={`There's no site called "${name}". It may have been deleted.`}
          action={<a href={hrefFor('sites')}>Back to all sites</a>}
        />
      )
    }
    return (
      <>
        {backLink}
        <ErrorState title="Couldn't load this site" message={errorMessage(site.error)} onRetry={() => site.refetch()} />
      </>
    )
  }
  async function reload() {
    await site.refetch()
  }
  return <Loaded site={site.data} reload={reload} />
}
