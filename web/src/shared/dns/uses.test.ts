import { describe, expect, it } from 'vitest'
import { staysBecause } from './zones.ts'
import { parseUse, usesFromMessage } from './uses.ts'

// The phrases come from domainUses in internal/panel/dnszones.go.
describe('what uses a domain', () => {
  it('turns each phrase of the server into a link', () => {
    expect(parseUse('the site blog (example.com, www.example.com)')).toEqual({
      kind: 'site',
      label: 'Site blog',
      href: '#/sites/blog',
      detail: 'example.com, www.example.com',
    })
    expect(parseUse('the redirect of go.shop.example.co.uk')).toEqual({
      kind: 'redirect',
      label: 'Redirect of go.shop.example.co.uk',
      href: '#/redirects?family=example.co.uk',
    })
    expect(parseUse('e-mail for example.com')).toEqual({ kind: 'mail', label: 'E-mail for example.com', href: '#/mail/example.com' })
    expect(parseUse('the panel itself (panel.example.com)')).toEqual({
      kind: 'panel',
      label: 'Panel address',
      href: '#/settings',
      detail: 'panel.example.com',
    })
  })

  it('leaves things of other people and unknown phrases as text', () => {
    expect(parseUse('a site of another person (shop.example.com)')).toEqual({
      kind: 'other',
      label: 'A site of another person (shop.example.com)',
    })
    expect(parseUse('e-mail of another person (example.com)').href).toBeUndefined()
  })

  it('reads the uses out of the answer to deleting a domain', () => {
    const message =
      'The domain example.com is still in use by the site blog (example.com, www.example.com), the redirect of go.example.com, a site of another person (shop.example.com), the panel itself (panel.example.com); remove those first'
    expect(usesFromMessage(message)).toEqual([
      'the site blog (example.com, www.example.com)',
      'the redirect of go.example.com',
      'a site of another person (shop.example.com)',
      'the panel itself (panel.example.com)',
    ])
    expect(usesFromMessage('Not deleted: type the domain name example.com exactly to confirm')).toEqual([])
  })

  it('names the uses that keep a domain in the panel', () => {
    expect(staysBecause({ name: 'example.com', used_by: [] })).toBeNull()
    expect(staysBecause({ name: 'example.com', used_by: ['the site blog (example.com)', 'e-mail for example.com'] })).toBe(
      'example.com stays here while it is used by: Site blog (example.com), E-mail for example.com.',
    )
  })
})
