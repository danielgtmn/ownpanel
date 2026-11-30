import { renderToStaticMarkup } from 'react-dom/server'
import { describe, expect, it } from 'vitest'
import { createTestQueryClient, withQuery } from '../../shared/query/testing.tsx'
import { categoriesOf, inputError, licenseLabel, templatesHref, templatesKey, type AppTemplate } from './templates.ts'
import { TemplateCatalog, TemplateInstall } from './TemplatesView.tsx'

const miniflux: AppTemplate = {
  id: 'miniflux',
  name: 'Miniflux',
  summary: 'Minimalist feed reader',
  category: 'productivity',
  website: 'https://miniflux.app',
  license: 'Apache-2.0',
  image: 'docker.io/miniflux/miniflux:2.3.6',
  port: 8080,
  memory_mb: 256,
  databases: [{ name: 'db', engine: 'postgres', engine_label: 'PostgreSQL', major: '17' }],
  inputs: [
    { name: 'ADMIN_USERNAME', label: 'Admin user name', kind: 'text', required: true, default: 'admin' },
    { name: 'ADMIN_PASSWORD', label: 'Admin password', kind: 'password', required: true },
  ],
  needs_domain: true,
  icon_url: '/api/templates/miniflux/icon.svg',
  readme:
    '# Miniflux\n\n**After installing**\n\n1. Sign in with the admin you chose.\n2. Add a feed under *Feeds*.\n\nLicense: `Apache-2.0`.',
}

const n8n: AppTemplate = {
  ...miniflux,
  id: 'n8n',
  name: 'n8n',
  category: 'automation',
  license: 'LicenseRef-Sustainable-Use',
  databases: [],
  inputs: [],
}

function render(node: React.ReactNode) {
  const client = createTestQueryClient()
  client.setQueryData(templatesKey, [miniflux, n8n])
  client.setQueryData(['apps-offered'], true)
  return renderToStaticMarkup(withQuery(node, client))
}

describe('app templates', () => {
  it('lists the templates with their icon, category and license', () => {
    const html = render(<TemplateCatalog />)
    expect(html).toContain('Add app from a template')
    expect(html).toContain(`href="${templatesHref('miniflux')}"`)
    expect(html).toContain('src="/api/templates/miniflux/icon.svg"')
    expect(html).toContain('Productivity · Apache-2.0 · with a database')
    expect(html).toContain('Automation · Sustainable Use')
    expect(html).toContain('All categories')
    expect(html).not.toContain('open source')
  })

  it('asks for the name, domain and inputs, a password masked, and shows what it adds', () => {
    const html = render(<TemplateInstall template={miniflux} takenNames={[]} />)
    expect(html).toContain('Add Miniflux')
    expect(html).toContain('Site name')
    expect(html).toContain('value="miniflux"')
    expect(html).toContain('Domain<')
    expect(html).not.toContain('Domain (optional)')
    expect(html).toContain('Admin user name')
    expect(html).toContain('value="admin"')
    expect(html).toMatch(/type="password"/)
    expect(html).toContain('A database (PostgreSQL 17) named <code>miniflux-db</code>')
    expect(html).toContain('with 256 MB of memory')
    expect(html).toContain('<h3>After installing</h3>')
    expect(html).toContain(
      '<ol><li>Sign in with the admin you chose.</li><li>Add a feed under <em>Feeds</em>.</li></ol>',
    )
    expect(html).toContain('<p>License: <code>Apache-2.0</code>.</p>')
    expect(html).not.toContain('**')
    // The text describes the effect, never the technology.
    const text = html.replace(/<[^>]*>/g, ' ')
    for (const word of ['image', 'container', 'Docker', 'socket', 'environment']) expect(text).not.toContain(word)
  })

  it('makes the domain optional when the app does not use its address', () => {
    const html = render(<TemplateInstall template={{ ...n8n, needs_domain: false }} takenNames={[]} />)
    expect(html).toContain('Domain (optional)')
    expect(html).not.toContain('A database')
  })

  it('shows notes as text, never as markup', () => {
    const html = render(
      <TemplateInstall template={{ ...n8n, readme: 'Hi <script>alert(1)</script> **b**' }} takenNames={[]} />,
    )
    expect(html).toContain('Hi &lt;script&gt;')
    expect(html).not.toContain('<script>')
  })

  it('checks inputs', () => {
    const [user, pw] = miniflux.inputs
    expect(inputError(pw, '')).toBe('Enter admin password.')
    expect(inputError(pw, 'short')).toBe('Use at least 8 characters.')
    expect(inputError(pw, 'long enough')).toBeNull()
    expect(inputError(user, '')).toBeNull() // it has a default
    expect(inputError({ name: 'E', label: 'E-mail', kind: 'email', required: true }, 'nope')).toContain('e-mail')
    expect(licenseLabel('LicenseRef-MSCL-1.0-GPL')).toBe('MSCL 1.0 GPL')
    expect(categoriesOf([n8n, miniflux])).toEqual(['automation', 'productivity'])
  })
})
