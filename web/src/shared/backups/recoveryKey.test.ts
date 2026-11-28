import { afterEach, describe, expect, it, vi } from 'vitest'
import { request } from '../api/index.ts'
import { getSessionState, loadSession } from '../session/index.ts'
import {
  checkRecoveryKeyOnce,
  clearRecoveryKey,
  fetchRecoveryKey,
  finishRecoveryKey,
  getRecoveryKey,
  hashWhileKeyPending,
  resetRecoveryKeyCheck,
  showRecoveryKey,
  subscribeRecoveryKey,
} from './recoveryKey.ts'

const json = (body: unknown, status = 200) =>
  new Response(status === 204 ? null : JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } })

function answer(...responses: Array<Response | Error>) {
  const queue = [...responses]
  const fn = vi.fn(async (_url: string, _init?: RequestInit) => {
    const next = queue.shift() ?? json({})
    if (next instanceof Error) throw next
    return next
  })
  vi.stubGlobal('fetch', fn)
  return fn
}

afterEach(() => {
  clearRecoveryKey()
  resetRecoveryKeyCheck()
  vi.unstubAllGlobals()
})

describe('a new recovery key', () => {
  it('stays until it is cleared, and tells who listens', () => {
    let calls = 0
    const stop = subscribeRecoveryKey(() => calls++)
    showRecoveryKey('ABCDE-FGHIJ')
    expect(getRecoveryKey()).toBe('ABCDE-FGHIJ')
    clearRecoveryKey()
    expect(getRecoveryKey()).toBeNull()
    stop()
    showRecoveryKey('KLMNO')
    expect(calls).toBe(2)
  })

  it('leads every other address back to the backups page', () => {
    expect(hashWhileKeyPending('#/backups')).toBeNull()
    expect(hashWhileKeyPending('#/sites')).toBe('#/backups')
    expect(hashWhileKeyPending('')).toBe('#/backups')
    expect(hashWhileKeyPending('#/backups?new=1')).toBe('#/backups')
  })

  it('stays on screen when the person is signed out meanwhile', async () => {
    const anna = { id: '1', name: 'anna', email: '', role: 'admin', created_at: '2026-01-01T00:00:00Z' }
    answer(json({ setup_required: false, user: anna, via: 'session' }))
    await loadSession()
    expect(getSessionState().status).toBe('signedIn')
    showRecoveryKey('ABCDE-FGHIJ')
    // Any answer saying the sign-in ended takes the panel to the sign-in screen…
    answer(json({ error: 'Please sign in.' }, 401))
    await expect(request('/backups')).rejects.toThrow()
    expect(getSessionState().status).toBe('signedOut')
    // …but the key is still there, above it.
    expect(getRecoveryKey()).toBe('ABCDE-FGHIJ')
  })

  it('leaves only once the panel knows it is kept safe', async () => {
    showRecoveryKey('ABCDE-FGHIJ')
    const fetch = answer(json({ error: 'broken' }, 500), new TypeError('offline'), json(null, 204))

    const failed = await finishRecoveryKey()
    expect(failed).toEqual({ ok: false, signedOut: false, message: expect.stringMatching(/Choose Done again/) })
    expect(getRecoveryKey()).toBe('ABCDE-FGHIJ')

    const offline = await finishRecoveryKey()
    expect(offline).toEqual({ ok: false, signedOut: false, message: expect.stringMatching(/connection/) })
    expect(getRecoveryKey()).toBe('ABCDE-FGHIJ')

    expect(await finishRecoveryKey()).toEqual({ ok: true })
    expect(getRecoveryKey()).toBeNull()
    expect(fetch.mock.calls[2][0]).toBe('/api/backups/recovery-key/confirm')
    expect(fetch.mock.calls[2][1]?.method).toBe('POST')
  })

  it('leaves when signed out, since the panel shows it again after signing in', async () => {
    showRecoveryKey('ABCDE-FGHIJ')
    answer(json({ error: 'Please sign in.' }, 401))
    expect(await finishRecoveryKey()).toEqual({ ok: false, signedOut: true, message: '' })
    expect(getRecoveryKey()).toBeNull()
  })

  it('is fetched again while nobody confirmed it', async () => {
    const fetch = answer(json({ recovery_key: 'ABCDE-FGHIJ' }), json({ error: 'not found' }, 404))
    expect(await fetchRecoveryKey()).toBe('ABCDE-FGHIJ')
    expect(fetch.mock.calls[0][0]).toBe('/api/backups/recovery-key')
    expect(await fetchRecoveryKey()).toBeNull()
  })

  it('is shown once after an admin signs in, on any page', async () => {
    const fetch = answer(json({ recovery_key_unconfirmed: true }), json({ recovery_key: 'ABCDE-FGHIJ' }))
    await checkRecoveryKeyOnce()
    expect(fetch.mock.calls.map((call) => call[0])).toEqual(['/api/backups', '/api/backups/recovery-key'])
    expect(getRecoveryKey()).toBe('ABCDE-FGHIJ')
    // Not again in the same sign-in.
    clearRecoveryKey()
    await checkRecoveryKeyOnce()
    expect(fetch).toHaveBeenCalledTimes(2)
    expect(getRecoveryKey()).toBeNull()
  })

  it('is not fetched after signing in when it was confirmed', async () => {
    const fetch = answer(json({ recovery_key_unconfirmed: false }))
    await checkRecoveryKeyOnce()
    expect(fetch).toHaveBeenCalledTimes(1)
    expect(getRecoveryKey()).toBeNull()
  })

  it('leaves it to the backups page when the key may not be fetched', async () => {
    answer(json({ recovery_key_unconfirmed: true }), json({ error: 'only with a password' }, 403))
    await expect(checkRecoveryKeyOnce()).resolves.toBeUndefined()
    expect(getRecoveryKey()).toBeNull()
    resetRecoveryKeyCheck()
    answer(json({ error: 'only admins' }, 403))
    await expect(checkRecoveryKeyOnce()).resolves.toBeUndefined()
    expect(getRecoveryKey()).toBeNull()
  })
})
