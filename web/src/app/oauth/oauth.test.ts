import { describe, expect, it } from 'vitest'
import { consentParams, hostOf, programFacts, returnTo } from './oauth.ts'

describe('returnTo', () => {
  it('takes paths on this site only', () => {
    expect(returnTo('?return_to=%2Fapi%2Fauth%2Foauth2%2Fauthorize%3Fa%3Db')).toBe('/api/auth/oauth2/authorize?a=b')
    expect(returnTo('?return_to=https%3A%2F%2Fevil.example')).toBeNull()
    expect(returnTo('?return_to=%2F%2Fevil.example')).toBeNull()
    expect(returnTo('?return_to=%2F%5Cevil.example')).toBeNull()
    expect(returnTo('')).toBeNull()
  })
})

describe('consentParams', () => {
  it('reads the request or the error on the consent page only', () => {
    expect(consentParams('/oauth/consent', '?request=abc')).toEqual({ request: 'abc' })
    expect(consentParams('/oauth/consent', '?error=invalid_request&error_description=Wrong')).toEqual({
      error: 'invalid_request',
      description: 'Wrong',
    })
    expect(consentParams('/', '?request=abc')).toBeNull()
  })
})

describe('programFacts', () => {
  it('shows where a self-describing program comes from and where it returns to', () => {
    const client = { client_id: 'https://claude.ai/oauth/mcp', client_name: 'Claude', redirect_uris: [], kind: 'metadata' }
    expect(programFacts(client, 'https://claude.ai/api/callback')).toEqual([
      { label: 'Program published by', value: 'claude.ai' },
      { label: 'Returns to', value: 'claude.ai' },
    ])
    const local = { client_id: 'abc', client_name: 'Tool', redirect_uris: [], kind: 'dynamic' }
    expect(programFacts(local, 'http://127.0.0.1:5000/cb')).toEqual([{ label: 'Returns to', value: '127.0.0.1:5000' }])
    expect(hostOf('app:/callback')).toBe('')
  })
})
