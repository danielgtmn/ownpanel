import { renderToStaticMarkup } from 'react-dom/server'
import { describe, expect, it } from 'vitest'
import { AppsList } from './AppsSection.tsx'
import {
  appActivityText,
  appStateLabel,
  appSummary,
  appUsageText,
  type AppAvailability,
  type AppOverview,
  type AppOverviewVersion,
  AppsStatus,
} from '../../shared/settings/index.ts'

const ready: AppAvailability = {
  available: true,
  apps: 2,
  max_apps: 20,
  running: 3,
  failing: 0,
  unhealthy: 0,
  max_memory_bytes: 4 * 1024 ** 3,
  max_cpu_millis: 4000,
  default_memory_bytes: 512 * 1024 ** 2,
  default_cpu_millis: 1000,
  app_bytes: 128 * 1024 ** 2,
  disk_bytes: 6 * 1024 ** 3,
  free_bytes: 5 * 1024 ** 3,
}

describe('app availability', () => {
  it('says the server can run apps, with the limits of an app', () => {
    const html = renderToStaticMarkup(<AppsStatus info={ready} />)
    expect(html).toContain('This server can run apps')
    expect(html).toContain('Up to 20 apps.')
    expect(html).toContain('4 GB of memory and 128 MB of disk space of its own')
    expect(html).toContain('Right now: 3 running.')
  })

  it('says why not, in words for people', () => {
    for (const reason of ['off', 'system', 'runtime', 'install', 'limits', 'disk', 'network', 'worker', 'not_configured', 'something-new']) {
      const summary = appSummary({ ...ready, available: false, reason, detail: 'podman 3.4.4 nft cgroup' })
      expect(summary.tone).toBe('warning')
      expect(summary.title).toBe("This server can't run apps")
      expect(summary.text.length).toBeGreaterThan(20)
      // No technical detail or names of programs reach the page.
      expect(summary.text).not.toMatch(/podman|nft|cgroup|container|namespace|caddy|loopback/i)
    }
    expect(appSummary({ ...ready, available: false, reason: 'preparing' }).tone).toBe('neutral')
  })

  it('says what runs and what does not work', () => {
    expect(appActivityText({ ...ready, running: 0 })).toBe('')
    expect(appActivityText({ ...ready, running: 2, failing: 1 })).toBe('2 running, 1 not working')
    expect(appActivityText({ ...ready, running: 2, unhealthy: 1 })).toBe('2 running, 1 not answering properly')
    expect(appActivityText({ ...ready, available: false })).toBe('')
  })
})

describe('every app on the server', () => {
  const limits = { memory_bytes: 512 * 1024 ** 2, cpu_millis: 1000, processes: 512 }
  const running: AppOverviewVersion = {
    version: 'v2',
    live: true,
    state: 'running',
    stopped: false,
    restarts: 3,
    limits,
    usage: { memory_bytes: 100 * 1024 ** 2, cpu_millis: 500, processes: 9 },
  }
  const list: AppOverview[] = [
    {
      site: 'shop',
      owner: 'bob',
      known: true,
      versions: [running, { version: 'v1', live: false, state: 'stopped', stopped: true, restarts: 0, limits }],
    },
    {
      site: 'gone',
      owner: '',
      known: false,
      versions: [{ version: 'v1', live: false, state: 'crash_loop', stopped: false, restarts: 9, limits }],
    },
  ]

  it('lists them with their state and what they use', () => {
    const html = renderToStaticMarkup(<AppsList list={list} />)
    expect(html).toContain('href="#/sites/shop"')
    expect(html).toContain('Belongs to bob')
    expect(html).toContain('100 MB of 512 MB memory, 50% of its processor time, 9 of 512 processes')
    expect(html).toContain('1 more version on the server')
    expect(html).toContain('Keeps crashing')
    expect(html).toContain('Being removed')
    expect(html).not.toContain('href="#/sites/gone"')
  })

  it('shows nothing without apps', () => {
    expect(renderToStaticMarkup(<AppsList list={[]} />)).toBe('')
  })

  it('names states in words', () => {
    expect(appStateLabel({ ...running, health: 'unhealthy' }).label).toBe('Not answering properly')
    expect(appStateLabel({ ...running, state: 'new-state' }).label).toBe('Unknown')
    expect(appUsageText({ ...running, usage: undefined })).toBe('')
  })
})
