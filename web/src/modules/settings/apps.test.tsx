import { renderToStaticMarkup } from 'react-dom/server'
import { describe, expect, it } from 'vitest'
import { AppsStatus } from './AppsSection.tsx'
import { appActivityText, appSummary, type AppAvailability } from './apps.ts'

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
