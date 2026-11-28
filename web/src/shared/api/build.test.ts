import { describe, expect, it, vi } from 'vitest'
import { createBuildWatch } from './build.ts'

function memoryStorage() {
  const items = new Map<string, string>()
  return {
    getItem: (key: string) => items.get(key) ?? null,
    setItem: (key: string, value: string) => void items.set(key, value),
  }
}

describe('createBuildWatch', () => {
  it('remembers the first build and reloads once it changes', () => {
    const reload = vi.fn()
    const watch = createBuildWatch({ reload, storage: memoryStorage })
    expect(watch.notice('a')).toBe(false)
    expect(watch.notice('a')).toBe(false)
    expect(watch.reloadIfDue()).toBe(false)
    expect(watch.notice('b')).toBe(true)
    // Noticing alone doesn't reload: the answer is handed over first.
    expect(reload).not.toHaveBeenCalled()
    expect(watch.reloadIfDue()).toBe(true)
    expect(reload).toHaveBeenCalledTimes(1)
    // Answers still coming in while the page reloads don't reload again.
    expect(watch.notice('b')).toBe(true)
    expect(watch.notice(null)).toBe(true)
    expect(watch.reloadIfDue()).toBe(true)
    expect(reload).toHaveBeenCalledTimes(1)
  })

  it('ignores answers without a build', () => {
    const reload = vi.fn()
    const watch = createBuildWatch({ reload, storage: memoryStorage })
    expect(watch.notice(null)).toBe(false)
    expect(watch.notice('a')).toBe(false)
    expect(watch.notice(null)).toBe(false)
    expect(watch.reloadIfDue()).toBe(false)
    expect(reload).not.toHaveBeenCalled()
  })

  it('waits while something holds the reload back', () => {
    const reload = vi.fn()
    const watch = createBuildWatch({ reload, storage: memoryStorage })
    watch.notice('a')
    const releaseOne = watch.hold()
    const releaseTwo = watch.hold()
    expect(watch.notice('b')).toBe(true)
    expect(watch.reloadIfDue()).toBe(false)
    releaseOne()
    releaseOne()
    expect(watch.reloadIfDue()).toBe(false)
    releaseTwo()
    expect(watch.reloadIfDue()).toBe(true)
    expect(reload).toHaveBeenCalledTimes(1)
  })

  it('reloads for the same change only once, so it cannot loop', () => {
    const storage = memoryStorage()
    const reload = vi.fn()
    // The page after the reload is a new page with a new watch, but the same storage.
    const first = createBuildWatch({ reload, storage: () => storage })
    first.notice('a')
    expect(first.notice('b')).toBe(true)
    expect(first.reloadIfDue()).toBe(true)
    const second = createBuildWatch({ reload, storage: () => storage })
    second.notice('a')
    expect(second.notice('b')).toBe(false)
    expect(second.reloadIfDue()).toBe(false)
    expect(reload).toHaveBeenCalledTimes(1)
    // A later, different change reloads again.
    const third = createBuildWatch({ reload, storage: () => storage })
    third.notice('b')
    expect(third.notice('c')).toBe(true)
    expect(third.reloadIfDue()).toBe(true)
    expect(reload).toHaveBeenCalledTimes(2)
  })

  it('does not reload when it cannot remember having done so', () => {
    const reload = vi.fn()
    const none = createBuildWatch({ reload, storage: () => null })
    none.notice('a')
    expect(none.notice('b')).toBe(false)
    expect(none.reloadIfDue()).toBe(false)
    const refused = createBuildWatch({
      reload,
      storage: () => ({
        getItem: () => null,
        setItem: () => {
          throw new Error('quota')
        },
      }),
    })
    refused.notice('a')
    refused.notice('b')
    expect(refused.reloadIfDue()).toBe(false)
    // It gives up on that change for good.
    expect(refused.notice('b')).toBe(false)
    expect(reload).not.toHaveBeenCalled()
  })
})
