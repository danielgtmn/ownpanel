import { describe, expect, it } from 'vitest'
import { ApiError } from '../api/index.ts'
import { linkFor, usesFromError, usesOf } from './uses.ts'

describe('what uses a domain', () => {
  it('links each use to where it is opened', () => {
    expect(linkFor({ kind: 'site', name: 'blog', domains: ['example.com', 'www.example.com'] })).toEqual({
      label: 'Site blog',
      href: '#/sites/blog',
      detail: 'example.com, www.example.com',
    })
    expect(linkFor({ kind: 'redirect', name: 'go.shop.example.co.uk', domains: ['go.shop.example.co.uk'] })).toEqual({
      label: 'Redirect of go.shop.example.co.uk',
      href: '#/redirects?family=example.co.uk',
    })
    expect(linkFor({ kind: 'mail', name: 'example.com', domains: ['example.com'] })).toEqual({
      label: 'E-mail for example.com',
      href: '#/mail/example.com',
    })
    expect(linkFor({ kind: 'panel', name: 'panel.example.com', domains: ['panel.example.com'] })).toEqual({
      label: 'Panel address',
      href: '#/settings',
      detail: 'panel.example.com',
    })
  })

  it('names things of other people without a link', () => {
    expect(linkFor({ kind: 'site', name: '', domains: ['shop.example.com'] })).toEqual({
      label: 'A site of another person',
      detail: 'shop.example.com',
    })
    expect(linkFor({ kind: 'mail', name: '', domains: ['example.com'] }).href).toBeUndefined()
  })

  it('keeps only well-formed uses from the server', () => {
    expect(usesOf(null)).toEqual([])
    expect(
      usesOf([
        { kind: 'site', name: 'blog', domains: ['a.com', 7] },
        { kind: 'printer', name: 'x', domains: [] },
        { kind: 'mail', name: 3 },
        'nope',
        { kind: 'redirect', name: 'go.a.com' },
      ]),
    ).toEqual([
      { kind: 'site', name: 'blog', domains: ['a.com'] },
      { kind: 'redirect', name: 'go.a.com', domains: [] },
    ])
  })

  it('reads the uses out of a refused delete', () => {
    const uses = [{ kind: 'site', name: 'blog', domains: ['example.com'] }]
    expect(usesFromError(new ApiError(409, 'The domain example.com is still in use', 'in_use', { uses }))).toEqual(uses)
    expect(usesFromError(new ApiError(409, 'Protected', '', { uses }))).toEqual([])
    expect(usesFromError(new Error('x'))).toEqual([])
  })
})
