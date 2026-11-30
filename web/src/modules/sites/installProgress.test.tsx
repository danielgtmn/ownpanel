import { renderToStaticMarkup } from 'react-dom/server'
import { describe, expect, it } from 'vitest'
import { createTestQueryClient, withQuery } from '../../shared/query/testing.tsx'
import { SessionContext, type Session } from '../../shared/session/context.ts'
import { MissingSite, SiteDetail } from './SiteDetail.tsx'
import { installSteps, templateInstallKey, type TemplateInstallState } from './templates.ts'
import type { Site } from './types.ts'

const session: Session = {
  user: { id: 'u1', name: 'root', email: '', role: 'admin', created_at: '2026-11-01T00:00:00Z' },
  isAdmin: true,
  refresh: async () => {},
  signOut: async () => {},
  signOutEverywhere: async () => {},
}

const installing: TemplateInstallState = {
  site: 'stats',
  template: 'umami',
  template_name: 'Umami',
  state: 'installing',
  step: 'databases',
  databases: [{ name: 'stats-db', state: 'creating' }],
  started_at: '2026-11-30T10:00:00Z',
  updated_at: '2026-11-30T10:00:05Z',
}

const failed: TemplateInstallState = {
  ...installing,
  state: 'failed',
  message: 'Umami could not be installed, so nothing of it was kept: the database stats-db could not be created: no room',
  databases: [{ name: 'stats-db' }],
}

const site: Site = {
  name: 'stats',
  owner: 'root',
  kind: 'app',
  app: { health_path: '/api/heartbeat', health_timeout_seconds: 120, port: 3000, preset: '', image: 'ghcr.io/umami-software/umami:3' },
  domains: ['stats.example.com'],
  current_release: '',
  releases: [],
  versions: [],
  install: installing,
} as Site

function renderMissing(install: TemplateInstallState | null) {
  const client = createTestQueryClient()
  client.setQueryData(templateInstallKey('stats'), install)
  return renderToStaticMarkup(withQuery(<MissingSite name="stats" />, client))
}

function render(setup: (client: ReturnType<typeof createTestQueryClient>) => void) {
  const client = createTestQueryClient()
  setup(client)
  client.setQueryData(['sites', 'stats', 'source'], { site: 'stats', source: null, publishing_available: true, last_run: null })
  client.setQueryData(['sites', 'stats', 'app'], null)
  client.setQueryData(['redirects'], [])
  client.setQueryData(['sites', 'stats', 'redirects'], [])
  return renderToStaticMarkup(
    withQuery(
      <SessionContext.Provider value={session}>
        <SiteDetail name="stats" />
      </SessionContext.Provider>,
      client,
    ),
  )
}

describe('setting up an app from a template', () => {
  it('lists the steps with the one that runs', () => {
    expect(installSteps(installing).map((s) => [s.label, s.status])).toEqual([
      ['Add the site and its settings', 'done'],
      ['Start the database stats-db', 'current'],
      ['Connect the app to its databases', 'waiting'],
      ['Start the first build', 'waiting'],
    ])
    const ready = { ...installing, databases: [{ name: 'stats-db', state: 'ready' as const }] }
    expect(installSteps(ready)[1].status).toBe('done')
    expect(installSteps({ ...installing, step: 'build' }).map((s) => s.status)).toEqual(['done', 'done', 'done', 'current'])
    expect(installSteps({ ...installing, databases: [], step: 'build' }).map((s) => s.label)).toEqual([
      'Add the site and its settings',
      'Start the first build',
    ])
    expect(installSteps(failed)[1].status).toBe('failed')
  })

  it("shows the progress on the site's page, without its usual next steps", () => {
    const html = render((client) => client.setQueryData(['sites', 'stats'], site))
    expect(html).toContain('Setting up Umami')
    expect(html).toContain('Start the database stats-db')
    expect(html).toContain('This can take a few minutes')
    expect(html).toContain('Being set up')
    expect(html).not.toContain('Next: link the repository')
    expect(html).not.toContain('Fetch again')
  })

  it('says why it failed once the site was removed again', () => {
    const html = renderMissing(failed)
    expect(html).toContain('Umami couldn&#x27;t be set up')
    expect(html).toContain('no room')
    expect(html).toContain('Try again')
    expect(html).not.toContain('Site not found')
  })

  it('is just not found without an install', () => {
    const html = renderMissing(null)
    expect(html).toContain('Site not found')
  })

  it('shows the progress while the site is not there yet', () => {
    expect(renderMissing(installing)).toContain('Setting up Umami')
  })
})
