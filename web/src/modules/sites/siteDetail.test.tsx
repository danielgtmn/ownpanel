import { renderToStaticMarkup } from 'react-dom/server'
import { describe, expect, it } from 'vitest'
import { createTestQueryClient, withQuery } from '../../shared/query/testing.tsx'
import { SessionContext, type Session } from '../../shared/session/context.ts'
import type { SiteApp } from './app.ts'
import { SiteDetail } from './SiteDetail.tsx'
import type { SiteSourceState } from './source.ts'
import type { Site } from './types.ts'

const session: Session = {
  user: { id: 'u1', name: 'root', email: '', role: 'admin', created_at: '2026-11-01T00:00:00Z' },
  isAdmin: true,
  refresh: async () => {},
  signOut: async () => {},
  signOutEverywhere: async () => {},
}

const files: Site = {
  name: 'blog',
  owner: 'root',
  kind: 'static',
  domains: ['blog.example.com'],
  current_release: '20261129T100000.000Z-aaaaaa',
  releases: ['20261129T100000.000Z-aaaaaa'],
  versions: [{ id: '20261129T100000.000Z-aaaaaa', live: true, pending: false, preview_url: '' }],
}

const noSource: SiteSourceState = { site: 'blog', source: null, publishing_available: true, last_run: null }

function render(site: Site, source: SiteSourceState, app?: SiteApp | null, tab?: string) {
  const client = createTestQueryClient()
  client.setQueryData(['sites', site.name], site)
  client.setQueryData(['sites', site.name, 'source'], source)
  if (app !== undefined) client.setQueryData(['sites', site.name, 'app'], app)
  client.setQueryData(['redirects'], [])
  client.setQueryData(['sites', site.name, 'redirects'], [])
  return renderToStaticMarkup(
    withQuery(
      <SessionContext.Provider value={session}>
        <SiteDetail name={site.name} tab={tab} />
      </SessionContext.Provider>,
      client,
    ),
  )
}

describe('site page', () => {
  it('leads a site without a repository with uploading, without builds', () => {
    const html = render(files, noSource)
    expect(html).toContain('Upload files')
    expect(html).not.toContain('Build now')
    expect(html).not.toContain('>Builds<')
    expect(html).not.toContain('>Output<')
    expect(html).toContain('Files you upload')
    expect(html).toContain('href="https://blog.example.com/"')
    // The upload area is a dialog now, not part of the page.
    expect(html).not.toContain('Drop your archive here')
  })

  it('shows a new site its first step', () => {
    const fresh = { ...files, current_release: '', releases: [], versions: [] }
    const html = render(fresh, noSource)
    expect(html).toContain('Next: upload the files of your site, or link a repository')
    expect(html).toContain('Link a repository')
  })

  it('offers an app without a source only linking it, and its output', () => {
    const app: Site = { ...files, name: 'shop', kind: 'app', current_release: '', releases: [], versions: [] }
    const html = render(app, { ...noSource, site: 'shop' }, null)
    expect(html).toContain('Link the source')
    expect(html).not.toContain('Upload files')
    expect(html).not.toContain('Build now')
    expect(html).toContain('>Output<')
    expect(html).toContain('Next: link the repository your app comes from')
  })

  it('never calls a stopped app live', () => {
    const app: Site = { ...files, name: 'shop', kind: 'app' }
    const limits = { memory_bytes: 1, cpu_millis: 1, processes: 1, log_bytes: 1 }
    const html = render(app, { ...noSource, site: 'shop' }, {
      site: 'shop',
      versions: [{ version: 'v1', live: true, state: 'stopped', stopped: true, restarts: 0, limits }],
    })
    const status = html.slice(html.indexOf('<dt>Status</dt>'), html.indexOf('<dt>Address</dt>'))
    expect(status).toContain('Stopped')
    expect(status).not.toContain('Live')
  })

  it('opens the tab from the address', () => {
    const html = render(files, noSource, undefined, 'domains')
    expect(html).toContain('Visitors reach this site on these domains.')
    expect(html).not.toContain('Every publish becomes a version')
  })
})
