import { afterEach, describe, expect, it, vi } from 'vitest'
import { request } from '../api/index.ts'
import { completeSetup, signOutNow } from '../session/store.ts'
import { queryClient } from './client.ts'

const json = (body: unknown, status = 200) =>
  new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } })

afterEach(() => {
  vi.unstubAllGlobals()
  queryClient.clear()
})

describe('queryClient', () => {
  it('marks all data as outdated after a change, not after a read', async () => {
    queryClient.setQueryData(['redirects'], [])
    queryClient.setQueryData(['sites', 'a'], { name: 'a' })
    const outdated = () => [['redirects'], ['sites', 'a']].map((key) => queryClient.getQueryState(key)?.isInvalidated)

    vi.stubGlobal('fetch', vi.fn(async () => json([])))
    await request('/sites')
    expect(outdated()).toEqual([false, false])

    vi.stubGlobal('fetch', vi.fn(async () => json({})))
    await request('/redirects', { method: 'POST', body: {} })
    expect(outdated()).toEqual([true, true])
  })

  it('leaves out data marked as not changed by the panel', async () => {
    queryClient.getQueryCache().build(queryClient, { queryKey: ['stored'], meta: { refreshAfterChanges: false } })
    queryClient.setQueryData(['stored'], [])
    vi.stubGlobal('fetch', vi.fn(async () => json({})))
    await request('/redirects', { method: 'POST', body: {} })
    expect(queryClient.getQueryState(['stored'])?.isInvalidated).toBe(false)
  })

  it('forgets all data when the person signs out', async () => {
    vi.stubGlobal('fetch', vi.fn(async () => json({ id: 'u1', name: 'admin', role: 'admin' })))
    await completeSetup('code', 'admin', 'password')
    queryClient.setQueryData(['users'], [{ name: 'admin' }])
    vi.stubGlobal('fetch', vi.fn(async () => new Response(null, { status: 204 })))
    await signOutNow()
    expect(queryClient.getQueryData(['users'])).toBeUndefined()
  })

  it('shows failures at once instead of retrying them', () => {
    expect(queryClient.getDefaultOptions().queries?.retry).toBe(false)
  })

  it('keeps no finished change, whose variables can hold secrets', () => {
    expect(queryClient.getDefaultOptions().mutations?.gcTime).toBe(0)
  })
})
