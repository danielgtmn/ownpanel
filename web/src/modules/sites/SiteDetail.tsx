import { confirm } from '@ui-sdk/react/alert-dialog'
import { Button } from '@ui-sdk/react/button'
import { Menu, MenuContent, MenuItem, MenuTrigger } from '@ui-sdk/react/menu'
import { Tabs, TabsList, TabsPanel, TabsTab } from '@ui-sdk/react/tabs'
import { toast } from '@ui-sdk/react/toast'
import { useEffect, useRef, useState, type ReactNode } from 'react'
import {
  errorMessage,
  isNotFound,
  isSavedButNotApplied,
  listRedirects,
  listSiteRedirects,
} from '../../shared/api/index.ts'
import { usePageTitle } from '../../shared/hooks/index.ts'
import { useMutation, useQuery, useQueryClient, wentThrough } from '../../shared/query/index.ts'
import { hrefFor, hrefWithQuery, navigate, navigateTo, replaceHash, useSearchParams } from '../../shared/routing/index.ts'
import { useSession } from '../../shared/session/index.ts'
import {
  ArrowLeftIcon,
  EmptyState,
  ErrorState,
  ExternalIcon,
  LoadingState,
  Section,
  StatusBadge,
} from '../../shared/ui/index.ts'
import { deleteSite, getSite, getSiteDatabases, saveSite, type SiteDatabase } from './api.ts'
import { DeleteSiteDialog } from './DeleteSiteDialog.tsx'
import { deleteFailure } from './siteDeletion.ts'
import { AppImageSection } from './AppImageSection.tsx'
import { siteImage } from './appImage.ts'
import { AppOutputSection, AppOverview } from './AppSection.tsx'
import { useSiteApp } from './useSiteApp.ts'
import { AppDataSection } from './AppDataSection.tsx'
import { AppSettingsSection, AppVariablesSection } from './AppSettingsSection.tsx'
import { deleteDataText, getAppData } from './appData.ts'
import { BackupExclusionSection } from './BackupExclusionSection.tsx'
import { showsSiteBackupSwitch } from './backupExclusion.ts'
import { BackupVersionsSection } from './BackupVersionsSection.tsx'
import { getBuildSettings, startBuild } from './builds.ts'
import { BuildSettingsDialog } from './BuildSettingsDialog.tsx'
import { BuildSettingsSection } from './BuildSettingsSection.tsx'
import { DomainsStatus } from './DomainsStatus.tsx'
import { MainAddressSection } from './MainAddressSection.tsx'
import { PathRedirectsSection } from './PathRedirectsSection.tsx'
import { isApp, releaseTimestamp } from './releases.ts'
import { RunsSection } from './RunsSection.tsx'
import { SiteFormDialog } from './SiteFormDialog.tsx'
import {
  appVersionsOf,
  firstStep,
  kindText,
  mainAddress,
  publishedText,
  selectedTab,
  siteActions,
  siteStatus,
  siteTabs,
  sourceKnown,
  sourceText,
  tabLabels,
  tabSegments,
  type SiteAction,
  type SiteTab,
} from './sitePage.ts'
import { getSiteSource } from './source.ts'
import { InstallFailed, InstallProgress } from './InstallProgress.tsx'
import { getTemplateInstall, templateInstallKey } from './templates.ts'
import { SiteKindSection } from './SiteKindSection.tsx'
import { SourceSection } from './SourceSection.tsx'
import { UploadDialog } from './UploadDialog.tsx'
import { VersionsSection } from './VersionsSection.tsx'
import type { Site } from './types.ts'

const backLink = (
  <a className="inline-link" href={hrefFor('sites')}>
    <ArrowLeftIcon />
    All sites
  </a>
)

const actionLabels: Record<SiteAction, string> = {
  upload: 'Upload files',
  build: 'Build now',
  'setup-build': 'Set up the build',
  'link-source': 'Link the source',
  fetch: 'Fetch again',
}

function Fact({ label, children }: { label: string; children: ReactNode }) {
  return (
    <div className="site-fact">
      <dt>{label}</dt>
      <dd>{children}</dd>
    </div>
  )
}

function Loaded({ site, tab: requestedTab }: { site: Site; tab?: string }) {
  const [editing, setEditing] = useState(false)
  const [uploading, setUploading] = useState(false)
  const [settingUpBuild, setSettingUpBuild] = useState(false)
  const [deleting, setDeleting] = useState<{ dataText: string; databases: SiteDatabase[] } | null>(null)
  const { isAdmin } = useSession()
  const app = isApp(site)
  const image = siteImage(site)
  const query = useSearchParams()
  const source = useQuery({ queryKey: ['sites', site.name, 'source'], queryFn: () => getSiteSource(site.name) })
  const known = sourceKnown(source)
  const buildSettings = useQuery({
    queryKey: ['sites', site.name, 'build-settings'],
    queryFn: () => getBuildSettings(site.name),
    enabled: !app && known === 'repository',
  })
  const appState = useSiteApp(site.name, { enabled: app })
  const redirects = useQuery({ queryKey: ['redirects'], queryFn: listRedirects })
  const pathRedirects = useQuery({ queryKey: ['sites', site.name, 'redirects'], queryFn: () => listSiteRedirects(site.name) })
  const saveSiteDomains = useMutation({ mutationFn: (domains: string[]) => saveSite(site.name, domains) })
  const buildSite = useMutation({ mutationFn: () => startBuild(site.name), meta: { errorToast: true } })
  // Leaves the page as soon as the site is gone, before the refresh after the change would load it again
  // and find nothing. A failure after the site went (saved but not applied yet, a database that was kept)
  // leaves it too, and says what is left on the list of sites.
  const removeSite = useMutation({
    mutationFn: (databases: string[]) => deleteSite(site.name, databases),
    meta: { errorToast: (error) => (deleteFailure(error).gone ? null : undefined) },
    onSuccess: () => navigate('sites'),
    onError: (error) => {
      const { gone, warning } = deleteFailure(error)
      if (!gone) return
      setDeleting(null)
      navigate('sites')
      if (warning) toast.warning(warning)
    },
  })

  const tabs = siteTabs(app, known)
  // A link to a build (from the Git host) has no tab: it belongs to Builds.
  const runLink = requestedTab === undefined && query.has('run')
  const tab = selectedTab(runLink ? 'builds' : requestedTab, tabs)
  useEffect(() => {
    if (runLink) replaceHash(hrefWithQuery(tabSegments(site.name, 'builds'), Object.fromEntries(query)))
  }, [runLink, site.name, query])

  const status = site.install
    ? { label: 'Being set up', tone: 'neutral' as const }
    : siteStatus(site, app ? appVersionsOf(appState) : undefined)
  const address = mainAddress(site.domains)
  const published = publishedText(site)
  const actions = siteActions({
    app,
    image: image !== '',
    source: known,
    publishingAvailable: source.data?.publishing_available,
    buildSettings: buildSettings.data,
  })
  // While it is set up from a template, its page shows how far that got instead of what to do next.
  const installing = site.install?.state === 'installing'
  const step = installing ? null : firstStep(site, known)

  function openTab(next: SiteTab, replace = false) {
    const href = hrefFor(...tabSegments(site.name, next))
    if (replace) replaceHash(href)
    else navigateTo(href)
  }

  async function run(action: SiteAction) {
    switch (action) {
      case 'upload':
        setUploading(true)
        return
      case 'setup-build':
        setSettingUpBuild(true)
        return
      case 'link-source':
        navigateTo(hrefWithQuery(tabSegments(site.name, 'settings'), { link: '1' }))
        return
      case 'fetch':
      case 'build': {
        const started = await buildSite.mutateAsync().catch(() => undefined)
        if (!started) return
        toast.success(
          started.image ? `Fetching ${started.image} again.` : `Building ${site.name} from commit ${started.short_commit}.`,
        )
        navigateTo(hrefWithQuery(tabSegments(site.name, 'builds'), { run: started.id }))
      }
    }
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
  }

  async function remove() {
    // An app's stored data goes with it: say how much. Databases it uses can go with it (a dialog of
    // its own); without any, a plain confirmation.
    const [data, databases] = app
      ? await Promise.all([getAppData(site.name).catch(() => null), getSiteDatabases(site.name).catch(() => [])])
      : [null, []]
    if (databases.length > 0) {
      setDeleting({ dataText: deleteDataText(data), databases })
      return
    }
    const yes = await confirm({
      title: `Delete ${site.name}?`,
      description: app
        ? `The site goes offline. ${deleteDataText(data)} This can't be undone.`
        : 'The site goes offline and all its files and versions are deleted. This can\'t be undone.',
      confirmLabel: 'Delete site',
      cancelLabel: 'Cancel',
    })
    if (!yes) return
    if (await wentThrough(removeSite.mutateAsync([]))) toast.success(`${site.name} was deleted.`)
  }

  async function removeWith(databases: string[]) {
    if (!(await wentThrough(removeSite.mutateAsync(databases)))) return
    setDeleting(null)
    toast.success(
      databases.length > 0 ? `${site.name} was deleted with ${databases.join(', ')}.` : `${site.name} was deleted.`,
    )
  }

  let sourceFact: ReactNode
  if (source.status === 'pending') sourceFact = <span className="muted">Loading…</span>
  else if (source.status === 'error') sourceFact = <span className="muted">Couldn't load it</span>
  else if (image) sourceFact = `Ready-made image ${image}`
  else if (source.data.source) {
    const linked = source.data.source
    sourceFact = linked.url ? (
      <a className="inline-link" href={linked.url} target="_blank" rel="noreferrer noopener">
        {sourceText(linked)}
        <span className="visually-hidden"> (opens in a new tab)</span>
        <ExternalIcon />
      </a>
    ) : (
      sourceText(linked)
    )
  } else sourceFact = app ? 'Not linked yet' : 'Files you upload'

  return (
    <>
      <header className="page-header site-header">
        {backLink}
        <div className="page-header-row">
          <div className="page-header-text">
            <h1>{site.name}</h1>
          </div>
          <div className="page-header-actions">
            {actions.primary && !installing ? (
              <Button
                data-variant="solid"
                pendingAnnouncement={
                  actions.primary === 'build' || actions.primary === 'fetch' ? 'Starting the build' : undefined
                }
                onClick={() => run(actions.primary as SiteAction)}
              >
                {actionLabels[actions.primary]}
              </Button>
            ) : null}
            {actions.more.length > 0 && !installing ? (
              <Menu>
                <MenuTrigger render={<Button />}>
                  More<span className="visually-hidden"> actions</span>
                </MenuTrigger>
                <MenuContent align="end">
                  {actions.more.map((action) => (
                    <MenuItem key={action} onSelect={() => void run(action)}>
                      {actionLabels[action]}
                    </MenuItem>
                  ))}
                </MenuContent>
              </Menu>
            ) : null}
          </div>
        </div>
      </header>

      <section className="site-overview" aria-label="Overview">
        <dl className="site-facts">
          <Fact label="Status">
            <StatusBadge tone={status.tone}>{status.label}</StatusBadge>
          </Fact>
          <Fact label="Address">
            {address ? (
              <a className="inline-link" href={address} target="_blank" rel="noreferrer noopener">
                {site.domains[0]}
                <span className="visually-hidden"> (opens in a new tab)</span>
                <ExternalIcon />
              </a>
            ) : (
              <a className="inline-link" href={hrefFor(...tabSegments(site.name, 'domains'))}>
                Add a domain
              </a>
            )}
          </Fact>
          <Fact label="Live version">
            {published ? (
              <time dateTime={releaseTimestamp(site.current_release)}>{published}</time>
            ) : (
              <span className="muted">None yet</span>
            )}
          </Fact>
          <Fact label="Source">{sourceFact}</Fact>
          <Fact label="Kind">{kindText(site)}</Fact>
          {isAdmin ? <Fact label="Owner">{site.owner}</Fact> : null}
        </dl>
        {site.install ? <InstallProgress install={site.install} /> : null}
        {app ? <AppOverview site={site.name} /> : null}
        {step ? (
          <div className="site-first-step">
            <p>
              {step === 'link-source'
                ? 'Next: link the repository your app comes from, or choose a ready-made image to run. Every push to the branch builds a new version.'
                : 'Next: upload the files of your site, or link a repository to publish it from a branch.'}
            </p>
            {step === 'upload-or-link' ? (
              <div className="site-first-step-actions">
                <Button onClick={() => run('link-source')}>Link a repository</Button>
              </div>
            ) : null}
            {step === 'link-source' ? (
              <div className="site-first-step-actions">
                <Button onClick={() => navigateTo(hrefWithQuery(tabSegments(site.name, 'settings'), { image: '1' }))}>
                  Choose an image
                </Button>
              </div>
            ) : null}
          </div>
        ) : null}
      </section>

      <Tabs
        className="site-tabs"
        value={tab}
        onValueChange={(next, details) => {
          // Arrow keys replace the address; choosing a tab adds a step to go back to.
          if (next) openTab(next as SiteTab, details.reason !== 'item-press')
        }}
      >
        <TabsList aria-label={`Parts of ${site.name}`}>
          {tabs.map((t) => (
            <TabsTab key={t} value={t}>
              {tabLabels[t]}
            </TabsTab>
          ))}
        </TabsList>
        <TabsPanel value="versions">
          <VersionsSection site={site} />
          {site.backups && !app ? (
            <BackupVersionsSection
              key={site.backup_excluded ? 'left-out' : 'backed-up'}
              site={site.name}
              excluded={site.backup_excluded === true}
            />
          ) : null}
        </TabsPanel>
        <TabsPanel value="domains">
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
          />
          <PathRedirectsSection site={site} redirects={pathRedirects} />
        </TabsPanel>
        {tabs.includes('builds') ? (
          <TabsPanel value="builds">
            <RunsSection site={site.name} app={app} image={image} />
          </TabsPanel>
        ) : null}
        {app ? (
          <TabsPanel value="output">
            <AppOutputSection site={site.name} />
          </TabsPanel>
        ) : null}
        <TabsPanel value="settings">
          {image ? null : <SourceSection site={site.name} app={app} />}
          {app && (image || known === 'none') ? <AppImageSection site={site} /> : null}
          <SiteKindSection site={site} source={source.status === 'success' ? source.data.source : undefined} />
          {!app && known === 'repository' ? <BuildSettingsSection site={site.name} /> : null}
          {app ? <AppSettingsSection site={site} /> : null}
          {app ? <AppVariablesSection site={site} /> : null}
          {app ? <AppDataSection site={site.name} /> : null}
          {showsSiteBackupSwitch(site) ? <BackupExclusionSection site={site} /> : null}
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
        </TabsPanel>
      </Tabs>

      <DeleteSiteDialog
        site={site.name}
        open={deleting !== null}
        dataText={deleting?.dataText ?? ''}
        databases={deleting?.databases ?? []}
        pending={removeSite.isPending}
        onOpenChange={(open) => {
          if (!open) setDeleting(null)
        }}
        onDelete={removeWith}
      />
      <SiteFormDialog
        open={editing}
        onOpenChange={setEditing}
        mode="edit"
        initialName={site.name}
        initialDomains={site.domains}
        onSubmit={saveDomains}
      />
      {app ? null : (
        <UploadDialog
          open={uploading}
          onOpenChange={setUploading}
          name={site.name}
          previewAddresses={site.preview_addresses === true}
        />
      )}
      {buildSettings.data ? (
        <BuildSettingsDialog
          open={settingUpBuild}
          onOpenChange={setSettingUpBuild}
          site={site.name}
          settings={buildSettings.data}
          onSaved={() => {
            setSettingUpBuild(false)
            toast.success(`The build settings of ${site.name} are saved.`)
          }}
        />
      ) : null}
    </>
  )
}

// How often the page reads the site again while it is being set up from a template.
const INSTALL_REFRESH_MS = 2000

export function SiteDetail({ name, tab }: { name: string; tab?: string }) {
  const site = useQuery({
    queryKey: ['sites', name],
    queryFn: () => getSite(name),
    refetchInterval: (query) => (query.state.status === 'success' && query.state.data?.install ? INSTALL_REFRESH_MS : false),
  })
  usePageTitle(site.status === 'success' ? site.data.name : null)
  // Setting it up from a template ended (it finished, or failed and the site was removed): what else is
  // shown, like the sidebar, changed without a request from this page, so it is loaded again.
  const client = useQueryClient()
  const installing = site.status === 'success' && site.data.install !== undefined
  const wasInstalling = useRef(false)
  useEffect(() => {
    if (wasInstalling.current && !installing) void client.invalidateQueries()
    wasInstalling.current = installing
  }, [installing, client])

  if (site.status === 'pending') return <LoadingState label="Loading site…" />
  if (site.status === 'error') {
    if (isNotFound(site.error)) return <MissingSite name={name} />
    return (
      <>
        {backLink}
        <ErrorState title="Couldn't load this site" message={errorMessage(site.error)} onRetry={() => site.refetch()} />
      </>
    )
  }
  return <Loaded site={site.data} tab={tab} />
}

/** A site that isn't there: maybe setting it up from a template failed and it was removed again. */
export function MissingSite({ name }: { name: string }) {
  const install = useQuery({
    queryKey: templateInstallKey(name),
    queryFn: ({ signal }) => getTemplateInstall(name, signal).catch((error) => (isNotFound(error) ? null : Promise.reject(error))),
    refetchInterval: (query) => (query.state.data?.state === 'installing' ? INSTALL_REFRESH_MS : false),
  })
  if (install.status === 'pending') return <LoadingState label="Loading site…" />
  if (install.status === 'success' && install.data?.state === 'failed') return <InstallFailed install={install.data} />
  if (install.status === 'success' && install.data?.state === 'installing') {
    return (
      <>
        {backLink}
        <InstallProgress install={install.data} />
      </>
    )
  }
  return (
    <EmptyState
      title="Site not found"
      description={`There's no site called "${name}". It may have been deleted.`}
      action={<a href={hrefFor('sites')}>Back to all sites</a>}
    />
  )
}
