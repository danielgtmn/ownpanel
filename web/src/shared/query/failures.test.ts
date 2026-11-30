import { toast } from '@ui-sdk/react/toast'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { ApiError } from '../api/index.ts'
import { createMutationCache, dropFailuresOfOtherPages, pageOf, showFailure, wentThrough, type ErrorToast } from './failures.ts'
import { createTestQueryClient } from './testing.tsx'

vi.mock('@ui-sdk/react/toast', () => ({ toast: { error: vi.fn(), warning: vi.fn(), success: vi.fn(), dismiss: vi.fn() } }))

afterEach(() => {
  vi.clearAllMocks()
})

async function fail(error: unknown, errorToast?: ErrorToast) {
  const client = createTestQueryClient()
  const mutation = client.getMutationCache().build(client, {
    mutationFn: () => Promise.reject(error),
    meta: errorToast ? { errorToast } : undefined,
  })
  return wentThrough(mutation.execute(undefined))
}

describe('failed changes', () => {
  it("show the server's message as an error toast when they ask for it", async () => {
    expect(await fail(new ApiError(409, 'That name is taken.'), true)).toBe(false)
    expect(toast.error).toHaveBeenCalledWith('That name is taken.', expect.anything())
  })

  it('show "saved, but not applied" as a warning', async () => {
    await fail(new ApiError(502, 'Saved, but the web server was not updated.', 'not_applied'), true)
    expect(toast.warning).toHaveBeenCalledWith('Saved, but the web server was not updated.', expect.anything())
    expect(toast.error).not.toHaveBeenCalled()
  })

  it('show any other 502 as an error (an outside service failed, nothing changed)', async () => {
    await fail(new ApiError(502, "The DNS provider couldn't be reached."), true)
    expect(toast.error).toHaveBeenCalledWith("The DNS provider couldn't be reached.", expect.anything())
    expect(toast.warning).not.toHaveBeenCalled()
  })

  it('use a message of their own, or the server\'s when it gives none', async () => {
    const own = (error: unknown) => (error instanceof ApiError && error.status === 409 ? 'Already running.' : undefined)
    await fail(new ApiError(409, 'conflict'), own)
    await fail(new ApiError(500, 'Something broke.'), own)
    expect(vi.mocked(toast.error).mock.calls.map((c) => c[0])).toEqual(['Already running.', 'Something broke.'])
  })

  it('show nothing when their own message says so', async () => {
    await fail(new ApiError(401, 'Signed out.'), () => null)
    expect(toast.error).not.toHaveBeenCalled()
  })

  it('show nothing when they leave it to a form', async () => {
    await fail(new ApiError(400, 'Invalid domain.'))
    expect(toast.error).not.toHaveBeenCalled()
  })
})

describe('failures and pages', () => {
  it('belong to the module and the item of the address', () => {
    expect(pageOf('#/sites/shop/settings?x=1')).toBe('sites/shop')
    expect(pageOf('#/databases')).toBe('databases')
    expect(pageOf('')).toBe('')
  })

  it('go away when another page opens, and stay on another tab of the same one', () => {
    vi.stubGlobal('window', { location: { hash: '#/sites/shop/settings' }, addEventListener: vi.fn() })
    vi.mocked(toast.error).mockReturnValue('t1')
    showFailure(new ApiError(409, 'The app could not start.'), true)
    dropFailuresOfOtherPages('#/sites/shop/overview')
    expect(toast.dismiss).not.toHaveBeenCalled()
    dropFailuresOfOtherPages('#/databases')
    expect(toast.dismiss).toHaveBeenCalledWith('t1')
    vi.unstubAllGlobals()
  })

  it('are forgotten once they close by themselves', () => {
    vi.stubGlobal('window', { location: { hash: '#/sites/shop' }, addEventListener: vi.fn() })
    vi.mocked(toast.error).mockReturnValue('t2')
    showFailure(new ApiError(409, 'The app could not start.'), true)
    const options = vi.mocked(toast.error).mock.calls[0][1] as { onDismiss: () => void }
    options.onDismiss()
    dropFailuresOfOtherPages('#/databases')
    expect(toast.dismiss).not.toHaveBeenCalled()
    vi.unstubAllGlobals()
  })
})

describe('the refresh after a change', () => {
  it('runs after changes that went through and failed ones, and the change waits for it', async () => {
    const order: string[] = []
    const refresh = vi.fn(async () => {
      await Promise.resolve()
      order.push('refreshed')
    })
    const client = createTestQueryClient()
    const cache = createMutationCache(refresh)
    const run = (mutationFn: () => Promise<unknown>, changesNoData?: boolean) =>
      cache.build(client, { mutationFn, meta: changesNoData ? { changesNoData } : undefined }).execute(undefined)
    await run(() => Promise.resolve('ok')).then(() => order.push('done'))
    await wentThrough(run(() => Promise.reject(new ApiError(404, 'gone'))))
    expect(refresh).toHaveBeenCalledTimes(2)
    expect(order[0]).toBe('refreshed')
    await run(() => Promise.resolve(), true)
    expect(refresh).toHaveBeenCalledTimes(2)
  })
})

describe('wentThrough', () => {
  it('tells whether a change went through', async () => {
    expect(await wentThrough(Promise.resolve('done'))).toBe(true)
    expect(await wentThrough(Promise.reject(new Error('no')))).toBe(false)
  })
})
