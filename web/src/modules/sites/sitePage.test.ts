import { describe, expect, it } from 'vitest'
import type { AppVersion } from './app.ts'
import {
  appVersionsOf,
  firstStep,
  mainAddress,
  selectedTab,
  siteActions,
  siteStatus,
  siteTabs,
  sourceKnown,
  sourceText,
  tabSegments,
} from './sitePage.ts'
import type { SiteSource } from './source.ts'
import type { Site } from './types.ts'

const files: Site = {
  name: 'blog',
  owner: 'root',
  kind: 'static',
  domains: ['blog.example.com', 'www.blog.example.com'],
  current_release: '20261129T100000.000Z-aaaaaa',
  releases: ['20261129T100000.000Z-aaaaaa'],
  versions: [{ id: '20261129T100000.000Z-aaaaaa', live: true, pending: false, preview_url: '' }],
}
const app: Site = { ...files, name: 'shop', kind: 'app' }
const fresh: Site = { ...files, current_release: '', releases: [], versions: [] }

const limits = { memory_bytes: 1, cpu_millis: 1, processes: 1, log_bytes: 1 }
const running: AppVersion = { version: 'v1', live: true, state: 'running', stopped: false, restarts: 0, limits }

const source: SiteSource = {
  kind: 'github',
  repository: 'acme/blog',
  branch: 'main',
  publish_on_push: true,
  folder: '',
  status: 'linked',
  linked_by: 'root',
  linked_at: '2026-11-29T10:00:00Z',
  pull_request_previews: false,
  fork_previews: false,
}

describe('site page tabs', () => {
  it('shows Builds only with a repository or for an app, Output only for an app', () => {
    expect(siteTabs(false, 'none')).toEqual(['versions', 'domains', 'settings'])
    expect(siteTabs(false, 'repository')).toEqual(['versions', 'domains', 'builds', 'settings'])
    expect(siteTabs(true, 'none')).toEqual(['versions', 'domains', 'builds', 'output', 'settings'])
    expect(siteTabs(true, 'repository')).toEqual(['versions', 'domains', 'builds', 'output', 'settings'])
    // While the source loads, a link to Builds still opens it.
    expect(siteTabs(false, 'unknown')).toContain('builds')
  })

  it('takes the tab from the address, the first one otherwise', () => {
    const tabs = siteTabs(false, 'none')
    expect(selectedTab('domains', tabs)).toBe('domains')
    expect(selectedTab(undefined, tabs)).toBe('versions')
    expect(selectedTab('builds', tabs)).toBe('versions')
    expect(selectedTab('output', tabs)).toBe('versions')
    expect(selectedTab('nonsense', tabs)).toBe('versions')
  })

  it('keeps the first tab on the site address', () => {
    expect(tabSegments('blog', 'versions')).toEqual(['sites', 'blog'])
    expect(tabSegments('blog', 'settings')).toEqual(['sites', 'blog', 'settings'])
  })

  it('knows the source only once it is loaded', () => {
    expect(sourceKnown({ status: 'pending' })).toBe('unknown')
    expect(sourceKnown({ status: 'error' })).toBe('unknown')
    expect(sourceKnown({ status: 'success', data: { source: null } })).toBe('none')
    expect(sourceKnown({ status: 'success', data: { source } })).toBe('repository')
  })
})

describe('site page actions', () => {
  const ready = { configured: true, builds_available: true }

  it('leads with uploading without a repository', () => {
    expect(siteActions({ app: false, source: 'none' })).toEqual({ primary: 'upload', more: [] })
    expect(siteActions({ app: false, source: 'unknown' })).toEqual({ primary: 'upload', more: [] })
  })

  it('leads with building for a repository with build settings, upload in the menu', () => {
    expect(siteActions({ app: false, source: 'repository', publishingAvailable: true, buildSettings: ready })).toEqual({
      primary: 'build',
      more: ['upload'],
    })
    expect(
      siteActions({
        app: false,
        source: 'repository',
        publishingAvailable: true,
        buildSettings: { configured: false, builds_available: true },
      }),
    ).toEqual({ primary: 'setup-build', more: ['upload'] })
  })

  it('never offers building where the server does not build', () => {
    expect(siteActions({ app: false, source: 'repository', publishingAvailable: false })).toEqual({
      primary: 'upload',
      more: [],
    })
    expect(
      siteActions({
        app: false,
        source: 'repository',
        publishingAvailable: true,
        buildSettings: { configured: true, builds_available: false },
      }),
    ).toEqual({ primary: 'upload', more: [] })
    // Settings still loading: nothing to lead with yet, uploading stays reachable.
    expect(siteActions({ app: false, source: 'repository', publishingAvailable: true })).toEqual({
      primary: null,
      more: ['upload'],
    })
  })

  it('offers an app only linking its source, then building, never uploading', () => {
    expect(siteActions({ app: true, source: 'none' })).toEqual({ primary: 'link-source', more: [] })
    expect(siteActions({ app: true, source: 'repository', publishingAvailable: true })).toEqual({
      primary: 'build',
      more: [],
    })
    expect(siteActions({ app: true, source: 'repository', publishingAvailable: false })).toEqual({
      primary: null,
      more: [],
    })
    expect(siteActions({ app: true, source: 'unknown' }).primary).toBeNull()
  })

  it('offers an app from a ready-made image fetching it again', () => {
    expect(siteActions({ app: true, image: true, source: 'none', publishingAvailable: true })).toEqual({
      primary: 'fetch',
      more: [],
    })
    expect(siteActions({ app: true, image: true, source: 'none' })).toEqual({ primary: 'fetch', more: [] })
    expect(siteActions({ app: true, image: true, source: 'none', publishingAvailable: false }).primary).toBeNull()
  })

  it('shows a first step only for a site with neither version nor source', () => {
    expect(firstStep(fresh, 'none')).toBe('upload-or-link')
    expect(firstStep({ ...fresh, kind: 'app' }, 'none')).toBe('link-source')
    expect(firstStep(fresh, 'repository')).toBeNull()
    expect(firstStep(fresh, 'unknown')).toBeNull()
    expect(firstStep(files, 'none')).toBeNull()
    const imageApp = { ...fresh, kind: 'app' as const, app: { health_path: '/', health_timeout_seconds: 60, preset: '', image: 'nginx' } }
    expect(firstStep(imageApp, 'none')).toBeNull()
  })
})

describe('site status', () => {
  it('is live for a site of files with a version', () => {
    expect(siteStatus(files)).toEqual({ label: 'Live', tone: 'positive' })
    expect(siteStatus(fresh)).toEqual({ label: 'No content yet', tone: 'neutral' })
  })

  it('takes an app status from its live running version', () => {
    expect(siteStatus(app, [running])).toEqual({ label: 'Live', tone: 'positive' })
    expect(siteStatus(app, [{ ...running, state: 'stopped', stopped: true }])).toEqual({
      label: 'Stopped',
      tone: 'neutral',
    })
    expect(siteStatus(app, [{ ...running, state: 'crash_loop' }]).label).toBe('Keeps crashing')
    expect(siteStatus(app, [{ ...running, health: 'unhealthy' }]).tone).toBe('warning')
    expect(siteStatus(app, [{ ...running, live: false }])).toEqual({ label: 'Not running', tone: 'warning' })
    expect(siteStatus(app, []).label).toBe('Not running')
  })

  it('never says Live for an app it could not check', () => {
    expect(siteStatus(app, undefined).label).toBe('Checking…')
    expect(siteStatus(app, null).label).toBe('State unknown')
    expect(siteStatus({ ...app, current_release: '', versions: [] }).label).toBe('Not built yet')
  })

  it('reads the running versions from the query', () => {
    expect(appVersionsOf({ data: undefined, isError: false })).toBeUndefined()
    expect(appVersionsOf({ data: undefined, isError: true })).toBeNull()
    expect(appVersionsOf({ data: null, isError: false })).toBeNull()
    expect(appVersionsOf({ data: { versions: [running] }, isError: false })).toEqual([running])
  })
})

describe('site facts', () => {
  it('opens the first domain', () => {
    expect(mainAddress(files.domains)).toBe('https://blog.example.com/')
    expect(mainAddress([])).toBeNull()
  })

  it('names repository, branch and folder', () => {
    expect(sourceText(source)).toBe('acme/blog · main')
    expect(sourceText({ ...source, folder: 'apps/web' })).toBe('acme/blog · main · apps/web')
    expect(sourceText({ ...source, kind: 'git', server: 'git.example.org', repository: 'git@git.example.org:team/site.git' })).toBe(
      'git@git.example.org:team/site.git · main',
    )
  })
})
