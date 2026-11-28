import { afterEach, beforeEach, expect, it, vi } from 'vitest'

afterEach(() => {
  vi.unstubAllGlobals()
  vi.useRealTimers()
})

// Every test gets a fresh client, so the build it saw first starts over.
let client: typeof import('./client.ts')
let reload: ReturnType<typeof vi.fn>
beforeEach(async () => {
  vi.resetModules()
  client = await import('./client.ts')
  reload = vi.fn()
  const items = new Map<string, string>()
  vi.stubGlobal('window', {
    location: { reload },
    sessionStorage: { getItem: (k: string) => items.get(k) ?? null, setItem: (k: string, v: string) => items.set(k, v) },
  })
})

const answer = (status: number, build: string, body: unknown = status < 300 ? { ok: true } : { error: 'Please sign in.' }) =>
  new Response(JSON.stringify(body), {
    status,
    headers: { 'Content-Type': 'application/json', 'X-Ownpanel-Build': build },
  })

const settles = (promise: Promise<unknown>) =>
  Promise.race([promise.then(() => 'settled', () => 'settled'), new Promise((r) => setTimeout(() => r('pending'), 20))])

it('reloads instead of signing out when the panel was updated meanwhile', async () => {
  const signedOut = vi.fn()
  client.setUnauthorizedHandler(signedOut)

  vi.stubGlobal('fetch', vi.fn(async () => answer(200, 'old')))
  await expect(client.request('/sites')).resolves.toEqual({ ok: true })

  // The update changed the login cookie's name, so the next answer is a 401 from the new build.
  vi.stubGlobal('fetch', vi.fn(async () => answer(401, 'new')))
  expect(await settles(client.request('/sites'))).toBe('pending')
  expect(reload).toHaveBeenCalledTimes(1)
  expect(signedOut).not.toHaveBeenCalled()
})

it('hands over an answer that worked before it reloads for a newer version', async () => {
  vi.stubGlobal('fetch', vi.fn(async () => answer(200, 'old')))
  await client.request('/backups')

  vi.stubGlobal('fetch', vi.fn(async () => answer(201, 'new', { recovery_key: 'ABCDE' })))
  const added = await client.request<{ recovery_key: string }>('/backups/targets', { method: 'POST', body: {} })
  expect(added.recovery_key).toBe('ABCDE')
  // What the caller does right after the answer comes first.
  expect(reload).not.toHaveBeenCalled()
  await new Promise((r) => setTimeout(r, 5))
  expect(reload).toHaveBeenCalledTimes(1)
})

it('waits with the reload while something on screen holds it back', async () => {
  vi.stubGlobal('fetch', vi.fn(async () => answer(200, 'old')))
  await client.request('/backups')

  vi.stubGlobal('fetch', vi.fn(async () => answer(201, 'new', { recovery_key: 'ABCDE' })))
  const added = await client.request<{ recovery_key: string }>('/backups/targets', { method: 'POST', body: {} })
  // The caller keeps the key on screen right away.
  const release = client.holdReload()
  expect(added.recovery_key).toBe('ABCDE')

  // Looking again meanwhile neither reloads nor drops a failed answer.
  vi.stubGlobal('fetch', vi.fn(async () => answer(200, 'new', { targets: [] })))
  await expect(client.request('/backups')).resolves.toEqual({ targets: [] })
  vi.stubGlobal('fetch', vi.fn(async () => answer(500, 'new', { error: 'broken' })))
  await expect(client.request('/backups')).rejects.toThrow('broken')
  await new Promise((r) => setTimeout(r, 5))
  expect(reload).not.toHaveBeenCalled()

  release()
  await new Promise((r) => setTimeout(r, 5))
  expect(reload).toHaveBeenCalledTimes(1)
})
