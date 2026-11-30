import { afterEach, describe, expect, it, vi } from 'vitest'
import { request } from '../api/index.ts'
import { codeErrorMessage, signInErrorMessage } from './messages.ts'
import {
  changePassword,
  completeSetup,
  getSessionState,
  loadSession,
  markSetupComplete,
  PASSWORD_RESET_NOTICE,
  requestPasswordReset,
  resetPassword,
  setOwnEmail,
  signIn,
  signOutEverywhereNow,
  signOutNow,
  SIGNED_OUT_NOTICE,
  toSessionState,
  verifySignIn,
} from './store.ts'
import type { User } from './types.ts'

const anna: User = { id: '1', name: 'anna', email: '', role: 'admin', created_at: '2026-01-01T00:00:00Z' }

const json = (body: unknown, status = 200) =>
  new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } })

function mockFetch(...responses: Array<Response | Error>) {
  const queue = [...responses]
  const fn = vi.fn(async (_url: string, _init?: RequestInit) => {
    const next = queue.shift() ?? json({})
    if (next instanceof Error) throw next
    return next
  })
  vi.stubGlobal('fetch', fn)
  return fn
}

const call = (fn: ReturnType<typeof mockFetch>, index: number) => fn.mock.calls[index] as [string, RequestInit]

afterEach(() => {
  vi.unstubAllGlobals()
})

describe('toSessionState', () => {
  it('maps the three states the server can report', () => {
    expect(toSessionState({ setup_required: true, user: null, via: null })).toEqual({ status: 'setup' })
    expect(toSessionState({ setup_required: false, user: null, via: null })).toEqual({
      status: 'signedOut',
      notice: null,
      passwordReset: false,
    })
    expect(toSessionState({ setup_required: false, user: null, via: null, password_reset: true })).toEqual({
      status: 'signedOut',
      notice: null,
      passwordReset: true,
    })
    expect(toSessionState({ setup_required: false, user: anna, via: 'session' })).toEqual({
      status: 'signedIn',
      user: anna,
      setupComplete: true,
    })
  })
})

describe('session bootstrap', () => {
  it('reports an unreachable server instead of a sign-in screen', async () => {
    mockFetch(new TypeError('Failed to fetch'))
    await loadSession()
    expect(getSessionState()).toMatchObject({ status: 'unreachable', message: expect.stringMatching(/can't reach/i) })
  })

  it('shows setup when the server needs it', async () => {
    mockFetch(json({ setup_required: true, user: null, via: null }))
    await loadSession()
    expect(getSessionState()).toEqual({ status: 'setup' })
  })

  it('shows the sign-in screen when nobody is signed in', async () => {
    mockFetch(json({ setup_required: false, user: null, via: null }))
    await loadSession()
    expect(getSessionState()).toEqual({ status: 'signedOut', notice: null, passwordReset: false })
  })

  it('signs in when the server knows the person', async () => {
    mockFetch(json({ setup_required: false, user: anna, via: 'session' }))
    await loadSession()
    expect(getSessionState()).toEqual({ status: 'signedIn', user: anna, setupComplete: true })
  })

  it('keeps a notice for the sign-in screen', async () => {
    mockFetch(json({ setup_required: false, user: null, via: null }))
    await loadSession('Please sign in.')
    expect(getSessionState()).toEqual({ status: 'signedOut', notice: 'Please sign in.', passwordReset: false })
  })
})

describe('signing in and out', () => {
  it('posts the credentials with the request marker and becomes signed in', async () => {
    const fetchMock = mockFetch(json(anna))
    await signIn('anna', 'correct horse battery')
    const [url, init] = call(fetchMock, 0)
    expect(url).toBe('/api/login')
    expect(init.method).toBe('POST')
    expect(init.body).toBe('{"name":"anna","password":"correct horse battery"}')
    expect((init.headers as Record<string, string>)['X-Ownpanel-Request']).toBe('1')
    expect(getSessionState()).toEqual({ status: 'signedIn', user: anna, setupComplete: true })
  })

  it('asks for a code when two-factor sign-in is on, then signs in with it', async () => {
    const fetchMock = mockFetch(
      json({ error: 'Enter the code', code: 'two_factor_required' }, 202),
      json(anna),
      json({ setup_required: false, user: anna }),
    )
    expect(await signIn('anna', 'correct horse battery')).toBe('codeNeeded')
    expect(fetchMock).toHaveBeenCalledTimes(1)
    await verifySignIn('123456')
    expect(call(fetchMock, 1)[0]).toBe('/api/login/two-factor')
    expect(call(fetchMock, 1)[1].body).toBe('{"code":"123456"}')
    expect(getSessionState()).toEqual({ status: 'signedIn', user: anna, setupComplete: true })
  })

  it('explains a wrong or expired code', async () => {
    mockFetch(json({ error: 'wrong', code: 'invalid_code' }, 401))
    const wrong = await verifySignIn('1').catch((caught: unknown) => caught)
    expect(codeErrorMessage(wrong)).toMatch(/didn't work/)
    mockFetch(json({ error: 'late', code: 'sign_in_expired' }, 401))
    const late = await verifySignIn('1').catch((caught: unknown) => caught)
    expect(codeErrorMessage(late)).toMatch(/sign in again/i)
  })

  it('explains wrong credentials in plain words', async () => {
    mockFetch(json({ error: 'invalid name or password' }, 401))
    const error = await signIn('anna', 'nope').catch((caught: unknown) => caught)
    expect(signInErrorMessage(error)).toMatch(/don't match/i)
  })

  it('shows the server message when there were too many attempts', async () => {
    mockFetch(json({ error: 'Too many attempts. Try again in a few minutes.' }, 429))
    const error = await signIn('anna', 'nope').catch((caught: unknown) => caught)
    expect(signInErrorMessage(error)).toBe('Too many attempts. Try again in a few minutes.')
  })

  it('completes the setup with the code, name and password', async () => {
    const fetchMock = mockFetch(json(anna, 201))
    await completeSetup('abc-123', 'anna', 'correct horse battery')
    expect(call(fetchMock, 0)[0]).toBe('/api/setup')
    expect(call(fetchMock, 0)[1].body).toBe('{"setup_code":"abc-123","name":"anna","password":"correct horse battery"}')
    expect(getSessionState()).toEqual({ status: 'signedIn', user: anna, setupComplete: false })
  })

  it('signs out', async () => {
    mockFetch(json(anna))
    await signIn('anna', 'correct horse battery')
    const fetchMock = mockFetch(new Response(null, { status: 204 }))
    await signOutNow()
    expect(call(fetchMock, 0)[0]).toBe('/api/logout')
    expect(getSessionState()).toEqual({ status: 'signedOut', notice: null, passwordReset: false })
  })

  it('signs out everywhere', async () => {
    mockFetch(json(anna))
    await signIn('anna', 'correct horse battery')
    const fetchMock = mockFetch(new Response(null, { status: 204 }))
    await signOutEverywhereNow()
    expect(call(fetchMock, 0)[0]).toBe('/api/account/logout-everywhere')
    expect(call(fetchMock, 0)[1].method).toBe('POST')
    expect(getSessionState()).toEqual({ status: 'signedOut', notice: null, passwordReset: false })
  })
})

describe('the password link on the sign-in screen', () => {
  const noReset = { setup_required: false, user: null, via: null, password_reset: false }
  const withReset = { ...noReset, password_reset: true }

  it('asks again after signing out, since mail may have been set up while signed in', async () => {
    mockFetch(json(anna), json(noReset))
    await signIn('anna', 'correct horse battery')
    const fetchMock = mockFetch(new Response(null, { status: 204 }), json(withReset))
    await signOutNow()
    expect(call(fetchMock, 1)[0]).toBe('/api/session')
    expect(getSessionState()).toEqual({ status: 'signedOut', notice: null, passwordReset: true })
  })

  it('asks again after signing out everywhere', async () => {
    mockFetch(json(anna), json(noReset))
    await signIn('anna', 'correct horse battery')
    mockFetch(new Response(null, { status: 204 }), json(withReset))
    await signOutEverywhereNow()
    expect(getSessionState()).toEqual({ status: 'signedOut', notice: null, passwordReset: true })
  })

  it('asks again when the login ended', async () => {
    mockFetch(json(anna), json(noReset))
    await signIn('anna', 'correct horse battery')
    mockFetch(json({ error: 'sign in first' }, 401), json(withReset))
    await request('/sites').catch(() => undefined)
    await vi.waitFor(() =>
      expect(getSessionState()).toEqual({ status: 'signedOut', notice: SIGNED_OUT_NOTICE, passwordReset: true }),
    )
  })

  it('keeps what it knew when the server cannot be asked', async () => {
    mockFetch(json(anna), json(withReset))
    await signIn('anna', 'correct horse battery')
    mockFetch(new Response(null, { status: 204 }), new TypeError('Failed to fetch'))
    await signOutNow()
    expect(getSessionState()).toEqual({ status: 'signedOut', notice: null, passwordReset: true })
  })
})

describe('an ended login', () => {
  it('returns to the sign-in screen with a notice when any call answers 401', async () => {
    mockFetch(json(anna))
    await signIn('anna', 'correct horse battery')
    mockFetch(json({ error: 'sign in first' }, 401))
    await request('/sites').catch(() => undefined)
    expect(getSessionState()).toEqual({ status: 'signedOut', notice: SIGNED_OUT_NOTICE, passwordReset: false })
  })

  it('ignores a 401 when nobody is signed in', async () => {
    mockFetch(json({ setup_required: true, user: null, via: null }))
    await loadSession()
    mockFetch(json({ error: 'sign in first' }, 401))
    await request('/sites').catch(() => undefined)
    expect(getSessionState()).toEqual({ status: 'setup' })
  })
})

describe('changePassword', () => {
  it('sends the current and new password', async () => {
    const fetchMock = mockFetch(new Response(null, { status: 204 }))
    await changePassword('old password 1', 'new password 2')
    const [url, init] = call(fetchMock, 0)
    expect(url).toBe('/api/account/password')
    expect(init.method).toBe('PUT')
    expect(init.body).toBe('{"current":"old password 1","new":"new password 2"}')
  })

  it('keeps the person signed in when a 401 only means a wrong current password', async () => {
    mockFetch(json(anna))
    await signIn('anna', 'correct horse battery')
    mockFetch(json({ error: 'current password is wrong' }, 401), json({ setup_required: false, user: anna, via: 'session' }))
    await expect(changePassword('wrong', 'new password 2')).rejects.toThrow('current password is wrong')
    expect(getSessionState()).toEqual({ status: 'signedIn', user: anna, setupComplete: true })
  })

  it('signs out when a 401 really means the login ended', async () => {
    mockFetch(json(anna))
    await signIn('anna', 'correct horse battery')
    mockFetch(json({ error: 'sign in first' }, 401), json({ setup_required: false, user: null, via: null }))
    await expect(changePassword('x', 'new password 2')).rejects.toThrow()
    expect(getSessionState()).toEqual({ status: 'signedOut', notice: SIGNED_OUT_NOTICE, passwordReset: false })
  })
})

describe('setup progress', () => {
  it('reads whether the first-run setup is finished', () => {
    expect(toSessionState({ setup_required: false, setup_complete: false, user: anna, via: 'session' })).toEqual({
      status: 'signedIn',
      user: anna,
      setupComplete: false,
    })
    expect(toSessionState({ setup_required: false, setup_complete: true, user: anna, via: 'session' })).toMatchObject({
      setupComplete: true,
    })
  })

  it('asks the server after signing in whether the setup is finished', async () => {
    const fetchMock = mockFetch(json(anna), json({ setup_required: false, setup_complete: false, user: anna, via: 'session' }))
    await signIn('anna', 'correct horse battery')
    expect(call(fetchMock, 1)[0]).toBe('/api/session')
    expect(getSessionState()).toEqual({ status: 'signedIn', user: anna, setupComplete: false })
  })

  it('marks the setup as finished', async () => {
    mockFetch(json(anna, 201))
    await completeSetup('abc-123', 'anna', 'correct horse battery')
    markSetupComplete()
    expect(getSessionState()).toEqual({ status: 'signedIn', user: anna, setupComplete: true })
  })
})

describe('forgotten passwords and e-mail addresses', () => {
  it('asks for a link with the address', async () => {
    const fn = mockFetch(new Response(null, { status: 204 }))
    await requestPasswordReset('anna@example.com')
    const [url, init] = call(fn, 0)
    expect(url).toMatch(/\/api\/password-reset$/)
    expect(JSON.parse(String(init.body))).toEqual({ email: 'anna@example.com' })
  })

  it('shows the sign-in screen with a notice after a new password', async () => {
    const fn = mockFetch(
      new Response(null, { status: 204 }),
      json({ setup_required: false, user: null, via: null, password_reset: true }),
    )
    await resetPassword('token-1', 'new-password-1')
    expect(JSON.parse(String(call(fn, 0)[1].body))).toEqual({ token: 'token-1', password: 'new-password-1' })
    expect(getSessionState()).toEqual({ status: 'signedOut', notice: PASSWORD_RESET_NOTICE, passwordReset: true })
  })

  it('keeps the signed-in person up to date after changing their address', async () => {
    mockFetch(json({ setup_required: false, setup_complete: true, user: anna, via: 'session' }))
    await loadSession()
    const changed = { ...anna, email: 'anna@example.com' }
    const fn = mockFetch(json(changed))
    await setOwnEmail('anna@example.com', 'anna-password-1')
    expect(JSON.parse(String(call(fn, 0)[1].body))).toEqual({ email: 'anna@example.com', current: 'anna-password-1' })
    expect(getSessionState()).toMatchObject({ status: 'signedIn', user: changed })
  })
})
