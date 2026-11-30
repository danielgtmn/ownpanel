import { appStateText, type AppVersion } from './app.ts'
import type { BuildSettings } from './builds.ts'
import { formatReleaseDate, hasContent, isApp } from './releases.ts'
import { servesFiles } from './siteKind.ts'
import type { SiteSource } from './source.ts'
import type { Site } from './types.ts'

// What the site page shows for a site: which tabs, which action comes
// first, its status and the facts of the overview card. Pure, so which
// parts show for which source and kind is tested in one place.

/**
 * What is known of the site's source: linked to a repository, not linked,
 * or not known (still loading, or it couldn't be read).
 */
export type SourceKnown = 'repository' | 'none' | 'unknown'

export function sourceKnown(state: { status: string; data?: { source: SiteSource | null } }): SourceKnown {
  if (state.status !== 'success' || !state.data) return 'unknown'
  return state.data.source ? 'repository' : 'none'
}

export type SiteTab = 'versions' | 'domains' | 'builds' | 'output' | 'settings'

export const tabLabels: Record<SiteTab, string> = {
  versions: 'Versions',
  domains: 'Domains',
  builds: 'Builds',
  output: 'Output',
  settings: 'Settings',
}

/**
 * The tabs of a site, in order. Builds only with a repository (or while
 * that isn't known, so a link to a build still opens) or for an app,
 * Output only for an app.
 */
export function siteTabs(app: boolean, source: SourceKnown): SiteTab[] {
  const tabs: SiteTab[] = ['versions', 'domains']
  if (app || source !== 'none') tabs.push('builds')
  if (app) tabs.push('output')
  tabs.push('settings')
  return tabs
}

/** The tab to show for the address: the one asked for if the site has it, else the first. */
export function selectedTab(requested: string | undefined, tabs: SiteTab[]): SiteTab {
  return tabs.find((tab) => tab === requested) ?? tabs[0]
}

/** The address segments of a tab: the first tab is the site's own address. */
export function tabSegments(site: string, tab: SiteTab): string[] {
  return tab === 'versions' ? ['sites', site] : ['sites', site, tab]
}

/**
 * upload: publish files from the computer. build: build from the source
 * now. setup-build: choose how the site is built first. link-source: link
 * the repository an app comes from.
 */
export type SiteAction = 'upload' | 'build' | 'setup-build' | 'link-source' | 'fetch'

export type ActionInput = {
  app: boolean
  /** The app runs a ready-made image (fetch: fetch it again). */
  image?: boolean
  source: SourceKnown
  /** Pushes are built on this server. Unknown while the source loads. */
  publishingAvailable?: boolean
  /** Build settings of a site of files with a repository; undefined while they load or can't be read. */
  buildSettings?: Pick<BuildSettings, 'configured' | 'builds_available'>
}

/** The one action the overview leads with, and the rarer ones in its "More" menu. */
export function siteActions({ app, image, source, publishingAvailable, buildSettings }: ActionInput): {
  primary: SiteAction | null
  more: SiteAction[]
} {
  if (app && image) return { primary: publishingAvailable === false ? null : 'fetch', more: [] }
  if (app) {
    if (source === 'none') return { primary: 'link-source', more: [] }
    if (source === 'repository' && publishingAvailable) return { primary: 'build', more: [] }
    return { primary: null, more: [] }
  }
  if (source !== 'repository') return { primary: 'upload', more: [] }
  if (publishingAvailable && buildSettings?.builds_available) {
    return { primary: buildSettings.configured ? 'build' : 'setup-build', more: ['upload'] }
  }
  // Building isn't possible here (or not known yet): uploading still is.
  if (publishingAvailable === false || buildSettings) return { primary: 'upload', more: [] }
  return { primary: null, more: ['upload'] }
}

/**
 * The first step of a site that has no version yet: upload or link a
 * repository for a site of files, link the source for an app. null once
 * there is a version, a source or a ready-made image.
 */
export function firstStep(site: Site, source: SourceKnown): 'upload-or-link' | 'link-source' | null {
  if ((site.versions ?? site.releases).length > 0 || source !== 'none' || site.app?.image) return null
  return isApp(site) ? 'link-source' : 'upload-or-link'
}

export type Tone = 'positive' | 'neutral' | 'warning'

/**
 * Whether visitors get the site. For an app it comes from its live running
 * version: appVersions undefined while not known yet, null when it couldn't
 * be read. Without that, the live version's own state is all there is.
 */
export function siteStatus(site: Site, appVersions?: AppVersion[] | null): { label: string; tone: Tone } {
  const versions = site.versions ?? []
  if (!isApp(site)) {
    return hasContent(site) ? { label: 'Live', tone: 'positive' } : { label: 'No content yet', tone: 'neutral' }
  }
  // It became an app and serves its files until the app's first version answers.
  if (servesFiles(site)) return { label: 'Live', tone: 'positive' }
  if (!hasContent(site)) {
    if (versions.some((v) => v.app?.state === 'switching')) return { label: 'Starting', tone: 'neutral' }
    return { label: 'Not built yet', tone: 'neutral' }
  }
  if (appVersions === undefined) return { label: 'Checking…', tone: 'neutral' }
  if (appVersions === null) return { label: 'State unknown', tone: 'neutral' }
  const live = appVersions.find((v) => v.live)
  if (!live) return { label: 'Not running', tone: 'warning' }
  const state = appStateText(live)
  if (live.state === 'running' && state.tone === 'positive') return { label: 'Live', tone: 'positive' }
  return { label: state.label, tone: state.tone }
}

/**
 * The running versions of an app for siteStatus from its query: undefined
 * while loading, null when it couldn't be read or isn't an app.
 */
export function appVersionsOf(query: { data?: { versions: AppVersion[] } | null; isError: boolean }): AppVersion[] | null | undefined {
  if (query.data !== undefined) return query.data?.versions ?? null
  return query.isError ? null : undefined
}

/** The address visitors open, or null without a domain. */
export function mainAddress(domains: string[]): string | null {
  return domains.length > 0 ? `https://${domains[0]}/` : null
}

/** Where the site comes from, in a few words: "owner/repo · main". */
export function sourceText(source: SiteSource): string {
  // For other Git hosts the repository is its whole address already.
  const parts = [source.repository, source.branch]
  if (source.folder) parts.push(source.folder)
  return parts.join(' · ')
}

/** What a site is, for people. */
export function kindText(site: Site): string {
  return isApp(site) ? 'App' : 'Website'
}

/** When the live version was published, or null without one. */
export function publishedText(site: Site): string | null {
  return hasContent(site) ? formatReleaseDate(site.current_release) : null
}
