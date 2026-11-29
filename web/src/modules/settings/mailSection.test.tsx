import { renderToStaticMarkup } from 'react-dom/server'
import { describe, expect, it } from 'vitest'
import { createTestQueryClient, withQuery } from '../../shared/query/testing.tsx'
import { MailHealthList } from './MailSection.tsx'
import { mailServiceKey, type MailHealth } from '../../shared/settings/index.ts'

function render(installed: boolean, health?: MailHealth) {
  const client = createTestQueryClient()
  client.setQueryData(mailServiceKey, { installed })
  if (health) client.setQueryData(['settings', 'mail-health', 'v'], health)
  return renderToStaticMarkup(withQuery(<MailHealthList version="v" />, client))
}

const check = (id: string, state: string, canApply = false) => ({
  id,
  state,
  found: [],
  expected: ['203.0.113.5'],
  detail: '',
  can_apply: canApply,
})

describe('mail server health in Settings', () => {
  it("says e-mail isn't installed instead of hiding the list", () => {
    const html = render(false)
    expect(html).toContain("E-mail isn&#x27;t installed on this server.")
    expect(html).not.toContain('How the mail server is doing')
  })

  it('offers to add the records of the mail server name when its zone is connected', () => {
    const html = render(true, { mail_host: 'mail.example.com', checks: [check('mail_host_dns', 'error', true)] })
    expect(html).toContain('mail.example.com doesn&#x27;t point to this server yet.')
    expect(html).toContain('Add the records')
  })

  it('offers nothing to click when the zone is elsewhere', () => {
    const html = render(true, { mail_host: 'mail.example.com', checks: [check('mail_host_dns', 'error')] })
    expect(html).not.toContain('Add the records')
  })
})
