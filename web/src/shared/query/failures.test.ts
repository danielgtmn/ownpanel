import { toast } from '@ui-sdk/react/toast'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { ApiError } from '../api/index.ts'
import { wentThrough, type ErrorToast } from './failures.ts'
import { createTestQueryClient } from './testing.tsx'

vi.mock('@ui-sdk/react/toast', () => ({ toast: { error: vi.fn(), warning: vi.fn(), success: vi.fn() } }))

afterEach(() => {
  vi.clearAllMocks()
})

async function fail(error: unknown, errorToast?: ErrorToast, notAppliedWarning?: boolean) {
  const client = createTestQueryClient()
  const mutation = client.getMutationCache().build(client, {
    mutationFn: () => Promise.reject(error),
    meta: errorToast ? { errorToast, notAppliedWarning } : undefined,
  })
  return wentThrough(mutation.execute(undefined))
}

describe('failed changes', () => {
  it("show the server's message as an error toast when they ask for it", async () => {
    expect(await fail(new ApiError(409, 'That name is taken.'), true)).toBe(false)
    expect(toast.error).toHaveBeenCalledWith('That name is taken.')
  })

  it('show "saved, but not applied" as a warning for changes the panel saves first', async () => {
    await fail(new ApiError(502, 'Saved, but the web server was not updated.'), true, true)
    expect(toast.warning).toHaveBeenCalledWith('Saved, but the web server was not updated.')
    expect(toast.error).not.toHaveBeenCalled()
  })

  it('show a 502 of other changes as an error (an outside service failed, nothing changed)', async () => {
    await fail(new ApiError(502, "The DNS provider couldn't be reached."), true)
    expect(toast.error).toHaveBeenCalledWith("The DNS provider couldn't be reached.")
    expect(toast.warning).not.toHaveBeenCalled()
  })

  it('use a message of their own, or the server\'s when it gives none', async () => {
    const own = (error: unknown) => (error instanceof ApiError && error.status === 409 ? 'Already running.' : undefined)
    await fail(new ApiError(409, 'conflict'), own)
    await fail(new ApiError(500, 'Something broke.'), own)
    expect(vi.mocked(toast.error).mock.calls).toEqual([['Already running.'], ['Something broke.']])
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

describe('wentThrough', () => {
  it('tells whether a change went through', async () => {
    expect(await wentThrough(Promise.resolve('done'))).toBe(true)
    expect(await wentThrough(Promise.reject(new Error('no')))).toBe(false)
  })
})
