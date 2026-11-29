import { renderToStaticMarkup } from 'react-dom/server'
import { describe, expect, it } from 'vitest'
import { withQuery } from '../../shared/query/testing.tsx'
import { versionLabel } from './app.ts'
import { AppSettingsSection, AppVariablesSection } from './AppSettingsSection.tsx'
import { appVariableRows, checkAppVariables, portText, validatePort } from './appSettings.ts'
import { isApp, validateAppSettings, versionState } from './releases.ts'
import type { Site } from './types.ts'
import { VersionsSection } from './VersionsSection.tsx'

const site: Site = {
  name: 'acme',
  owner: 'root',
  kind: 'app',
  app: { health_path: '/health', health_timeout_seconds: 45, preset: 'astro' },
  domains: ['acme.example.com'],
  current_release: '20261129T100000.000Z-aaaaaa',
  releases: [],
  preview_addresses: true,
  versions: [
    {
      id: '20261129T120000.000Z-cccccc',
      live: false,
      pending: true,
      preview_url: 'https://c.preview.example.net/?k=1',
      app: { state: 'failed', message: 'the new version did not answer at /health within 45 seconds' },
    },
    { id: '20261129T110000.000Z-bbbbbb', live: false, pending: false, preview_url: 'https://b.preview.example.net/?k=1', app: { state: 'ready', image_gone: true } },
    { id: '20261129T100000.000Z-aaaaaa', live: true, pending: false, preview_url: 'https://a.preview.example.net/?k=1', app: { state: 'ready' } },
  ],
}

const noop = async () => undefined

describe('app sites', () => {
  it('tells apps from sites of files', () => {
    expect(isApp(site)).toBe(true)
    expect(isApp({ ...site, kind: 'static' })).toBe(false)
    expect(isApp({ ...site, kind: undefined })).toBe(false)
  })

  it('names what a version of an app is', () => {
    const [failed, gone, live] = site.versions ?? []
    expect(versionState(live)).toEqual({ text: 'Live', tone: 'positive' })
    expect(versionState(gone).text).toBe('Needs a new build')
    expect(versionState(failed).text).toBe("Didn't start")
    expect(versionState({ ...failed, app: { state: 'switching' } }).text).toBe('Starting')
  })

  it('checks the settings as the server does', () => {
    expect(validateAppSettings('/', 60)).toBeNull()
    expect(validateAppSettings('/health?full=1', 5)).toBeNull()
    expect(validateAppSettings('health', 60)).toMatch(/starts with \//)
    expect(validateAppSettings('//other.example', 60)).toMatch(/starts with \//)
    expect(validateAppSettings('/a b', 60)).not.toBeNull()
    expect(validateAppSettings('/', 4)).toMatch(/5 and 600/)
    expect(validateAppSettings('/', 601)).toMatch(/5 and 600/)
    expect(validateAppSettings('/', 1.5)).not.toBeNull()
  })

  it('shows why a version did not start and which need a new build', () => {
    const html = renderToStaticMarkup(withQuery(<VersionsSection site={site} onChanged={noop} />))
    expect(html).toContain('did not answer at /health within 45 seconds')
    expect(html).toContain('Build it again to make it live')
    expect(html).toContain('Every build of your app becomes a version')
    // Only the failed one can be made live: the live one is live, the
    // other needs a new build.
    expect(html.match(/Make live/g)?.length).toBe(1)
    expect(html).not.toContain('b.preview.example.net')
  })

  it('never shows an old failure next to the live version', () => {
    const live = { ...site, versions: [{ ...(site.versions ?? [])[2], app: { state: 'failed' as const, message: 'old reason' } }] }
    const html = renderToStaticMarkup(withQuery(<VersionsSection site={live} onChanged={noop} />))
    expect(html).toContain('Live')
    expect(html).not.toContain('old reason')
  })

  it('shows the settings without technology names', () => {
    const withPort: Site = { ...site, app: { ...site.app!, port: 3000 } }
    const html = renderToStaticMarkup(withQuery(<AppSettingsSection site={withPort} onChanged={noop} />))
    expect(html).toContain('Address to check')
    expect(html).toContain('<code>/health</code>')
    expect(html).toContain('45')
    expect(html).toContain('3000')
    expect(html).toContain('Change')
    expect(html).not.toMatch(/health check|container|image|docker|environment/i)
    expect(portText({})).toMatch(/declares/)
  })

  it('shows the variables, never a secret value', () => {
    const variables = [
      { name: 'API_KEY', secret: true },
      { name: 'MODE', value: 'production', secret: false },
    ]
    const withVars: Site = { ...site, app: { ...site.app!, variables } }
    const html = renderToStaticMarkup(withQuery(<AppVariablesSection site={withVars} onChanged={noop} />))
    expect(html).toContain('API_KEY')
    expect(html).toContain('Secret, hidden')
    expect(html).toContain('<code>production</code>')
    expect(html).not.toMatch(/environment|container|encrypt/i)
    expect(renderToStaticMarkup(withQuery(<AppVariablesSection site={site} onChanged={noop} />))).toContain('No variables yet')
    const unreadable: Site = { ...site, app: { ...site.app!, variables_unreadable: true } }
    expect(renderToStaticMarkup(withQuery(<AppVariablesSection site={unreadable} onChanged={noop} />))).toContain(
      'enter all variables again',
    )
    expect(appVariableRows(variables)[0]).toMatchObject({ name: 'API_KEY', value: '', secret: true, stored: true })
  })

  it('checks variables and the port as the server does', () => {
    const row = (name: string, value = 'x', secret = false) => ({ key: 0, name, value, secret, stored: false })
    expect(checkAppVariables([row('API_KEY', 'abcd', true), { ...row('MODE'), key: 1 }])).toBeNull()
    expect(checkAppVariables([row('PORT')])).toMatch(/port the app listens on/)
    expect(checkAppVariables([row('HOME')])).toMatch(/set by the server/)
    expect(checkAppVariables([row('LD_PRELOAD')])).toMatch(/kept for the server/)
    expect(checkAppVariables([row('OWNPANEL_X')])).toMatch(/kept for the server/)
    expect(checkAppVariables([row('A', 'x\ny')])).toMatch(/one line/)
    expect(checkAppVariables([row('A', 'abc', true)])).toMatch(/at least 4/)
    expect(checkAppVariables([row('a')])).toMatch(/upper-case/)
    expect(validatePort('')).toBeNull()
    expect(validatePort('3000')).toBeNull()
    expect(validatePort('0')).not.toBeNull()
    expect(validatePort('70000')).not.toBeNull()
    expect(validatePort('80.5')).not.toBeNull()
  })

  it('names a copy started again after its settings changed', () => {
    expect(versionLabel({ version: 'v1', release: 'v1' })).toBe('Version v1')
    expect(versionLabel({ version: 'v1' })).toBe('Version v1')
    expect(versionLabel({ version: 'v1-s2', release: 'v1' })).toBe('Version v1, with its earlier settings')
  })
})
