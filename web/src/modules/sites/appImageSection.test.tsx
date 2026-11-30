import { renderToStaticMarkup } from 'react-dom/server'
import { describe, expect, it } from 'vitest'
import { withQuery } from '../../shared/query/testing.tsx'
import { AppImageSection } from './AppImageSection.tsx'
import { AppSettingsSection } from './AppSettingsSection.tsx'
import { RunRow } from './RunsSection.tsx'
import type { Run } from './source.ts'
import type { Site } from './types.ts'
import { VersionsSection } from './VersionsSection.tsx'

const digest = 'sha256:' + '1a'.repeat(32)

const site: Site = {
  name: 'web',
  owner: 'root',
  kind: 'app',
  app: { health_path: '/', health_timeout_seconds: 60, preset: '', image: 'nginx:1.27' },
  domains: [],
  current_release: '20261130T100000.000Z-aaaaaa',
  releases: [],
  preview_addresses: true,
  versions: [
    {
      id: '20261130T100000.000Z-aaaaaa',
      live: true,
      pending: false,
      preview_url: '',
      app: { state: 'ready', recipe: 'image', from: 'nginx:1.27', from_digest: digest },
    },
  ],
}

describe('an app from a ready-made image', () => {
  it('shows the image and the digest of the live version, and fetches it again', () => {
    const html = renderToStaticMarkup(withQuery(<AppImageSection site={site} />))
    expect(html).toContain('<code>nginx:1.27</code>')
    expect(html).toContain('sha256:1a1a1a1a1a1a')
    expect(html).toContain('Fetch again')
    expect(html).toContain('Remove image')
  })

  it('offers to choose an image when there is none', () => {
    const none: Site = { ...site, app: { ...site.app!, image: undefined }, versions: [] }
    const html = renderToStaticMarkup(withQuery(<AppImageSection site={none} />))
    expect(html).toContain('Choose an image')
    expect(html).not.toContain('Fetch again')
  })

  it('leaves out how the app would be built', () => {
    const html = renderToStaticMarkup(withQuery(<AppSettingsSection site={site} />))
    expect(html).toContain('Address to check')
    expect(html).not.toContain('Dockerfile')
    expect(html).not.toContain('Kind of app')
  })

  it('names the digest of each version', () => {
    const html = renderToStaticMarkup(withQuery(<VersionsSection site={site} />))
    expect(html).toContain(`title="${digest}"`)
  })

  it('lists a build by its image, not a commit', () => {
    const run: Run = {
      id: 'r1',
      site: 'web',
      trigger: 'manual',
      status: 'succeeded',
      repository: '',
      image: 'nginx:1.27',
      ref: '',
      commit: '',
      short_commit: '',
      message: '',
      author_name: '',
      created_at: '2026-11-30T10:00:00Z',
    }
    const html = renderToStaticMarkup(withQuery(<RunRow run={run} onOpen={() => {}} />))
    expect(html).toContain('Ready-made image')
    expect(html).toContain('<code class="run-commit">nginx:1.27</code>')
  })
})
