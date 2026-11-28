import { describe, expect, it } from 'vitest'
import { consentErrorText, consentParams, hostOf, programFacts, returnTo } from './oauth.ts'

const origin = 'https://panel.example.com'

describe('returnTo', () => {
  it('goes back to a request for access on this site only', () => {
    expect(returnTo('?return_to=%2Fapi%2Fauth%2Foauth2%2Fauthorize%3Fa%3Db', origin)).toBe('/api/auth/oauth2/authorize?a=b')
    for (const bad of [
      'https%3A%2F%2Fevil.example',
      '%2F%2Fevil.example',
      '%2F%5Cevil.example',
      '%2F%09%2Fevil.example%2Fapi%2Fauth%2Foauth2%2Fauthorize',
      '%2F%0A%2Fevil.example%2Fapi%2Fauth%2Foauth2%2Fauthorize',
      '%2Fapi%2Ftokens',
      '%2F',
    ]) {
      expect(returnTo('?return_to=' + bad, origin)).toBeNull()
    }
    expect(returnTo('', origin)).toBeNull()
  })
})

describe('consentParams', () => {
  it('reads the request or the error on the consent page only', () => {
    expect(consentParams('/oauth/consent', '?request=abc')).toEqual({ request: 'abc' })
    expect(consentParams('/oauth/consent', '?error=invalid_request&error_description=Sign+in+at+evil.example')).toEqual({
      error: 'invalid_request',
    })
    expect(consentErrorText('made_up')).not.toContain('evil')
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
