import { renderToStaticMarkup } from 'react-dom/server'
import { describe, expect, it } from 'vitest'
import { AIProgramsSection } from './AIProgramsSection.tsx'
import { claudeCommand, programSettings } from './aiPrograms.ts'

const url = 'https://mail.example.com/mcp'

describe('AI programs', () => {
  it('builds the settings with a placeholder, never a password', () => {
    expect(claudeCommand(url)).toBe(
      'claude mcp add --transport http mail https://mail.example.com/mcp --header "Authorization: Bearer <app password>"',
    )
    const settings = JSON.parse(programSettings(url))
    expect(settings.mcpServers.mail).toEqual({
      type: 'http',
      url,
      headers: { Authorization: 'Bearer <app password>' },
    })
  })

  it('shows the address and the examples when allowed', () => {
    const html = renderToStaticMarkup(<AIProgramsSection ai={{ allowed: true, url }} />)
    expect(html).toContain('AI programs')
    expect(html).toContain(url)
    expect(html).toContain('claude mcp add')
    expect(html).toContain('can&#x27;t send mail')
  })

  it('says it is turned off, without settings', () => {
    const html = renderToStaticMarkup(<AIProgramsSection ai={{ allowed: false, url }} />)
    expect(html).toContain('turned this off')
    expect(html).not.toContain(url)
  })
})
