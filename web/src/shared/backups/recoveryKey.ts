import { useSyncExternalStore } from 'react'
import { ApiError, holdReload, isNotFound, isUnauthorized, request } from '../api/index.ts'

// A recovery key that nobody confirmed yet as kept safe. It lives here, above
// the pages: going back in the browser, being signed out or closing a form
// must not lose it, and the page doesn't reload for a newer panel version
// while it is shown. It is kept in memory only, never in storage, the address
// or a log. The panel hands it out again until an admin confirms it is kept
// safe, so after a reload the backups page fetches it again.
let pending: string | null = null
let releaseReload: (() => void) | null = null
const listeners = new Set<() => void>()

function emit() {
  listeners.forEach((listener) => listener())
}

export function showRecoveryKey(key: string) {
  if (pending === key) return
  pending = key
  releaseReload ??= holdReload()
  emit()
}

export function clearRecoveryKey() {
  pending = null
  const release = releaseReload
  releaseReload = null
  emit()
  release?.()
}

export function getRecoveryKey(): string | null {
  return pending
}

export function subscribeRecoveryKey(listener: () => void): () => void {
  listeners.add(listener)
  return () => listeners.delete(listener)
}

export function usePendingRecoveryKey(): string | null {
  return useSyncExternalStore(subscribeRecoveryKey, getRecoveryKey)
}

// The page the key is shown on. While a key waits, any other address leads back there.
export const RECOVERY_KEY_HASH = '#/backups'

export function hashWhileKeyPending(hash: string): string | null {
  return hash === RECOVERY_KEY_HASH ? null : RECOVERY_KEY_HASH
}

export function recoveryKeyGroups(key: string): string[] {
  return key
    .toUpperCase()
    .replace(/[^A-Z0-9]/g, '')
    .match(/.{1,5}/g) ?? []
}

// The key while nobody confirmed it is kept safe, or null once that happened
// (or before there is one).
export async function fetchRecoveryKey(): Promise<string | null> {
  try {
    const answer = await request<{ recovery_key: string }>('/backups/recovery-key')
    return answer.recovery_key || null
  } catch (error) {
    if (isNotFound(error)) return null
    throw error
  }
}

// Once after an admin signs in, on whatever page is open: if nobody
// confirmed yet that the recovery key is kept safe, it is fetched and shown,
// so admins who never open the backups page see it too. Any problem (an
// access token may not see the key, there is none, the panel can't be
// reached) leaves it to the backups page, which says so.
let checking: Promise<void> | null = null

export function checkRecoveryKeyOnce(): Promise<void> {
  checking ??= (async () => {
    try {
      if (pending !== null) return
      const status = await request<{ recovery_key_unconfirmed?: boolean }>('/backups')
      if (!status.recovery_key_unconfirmed || pending !== null) return
      const key = await fetchRecoveryKey()
      if (key && pending === null) showRecoveryKey(key)
    } catch {
      // See above: the backups page shows what went wrong.
    }
  })()
  return checking
}

// The next sign-in checks again.
export function resetRecoveryKeyCheck() {
  checking = null
}

export type DoneResult = { ok: true } | { ok: false; signedOut: boolean; message: string }

// "Done" in the dialog: the panel learns the key is kept safe, and only then
// does it leave the screen. Signed out, it leaves too: nothing is lost, the
// panel shows it again after the next sign-in until it is confirmed.
export async function finishRecoveryKey(): Promise<DoneResult> {
  try {
    await request<void>('/backups/recovery-key/confirm', { method: 'POST' })
  } catch (error) {
    if (isUnauthorized(error)) {
      clearRecoveryKey()
      return { ok: false, signedOut: true, message: '' }
    }
    // There is no key to confirm (anymore): another admin confirmed it, or it was reset.
    if (isNotFound(error)) {
      clearRecoveryKey()
      return { ok: true }
    }
    const offline = error instanceof ApiError && error.status === 0
    return {
      ok: false,
      signedOut: false,
      message: offline
        ? "The panel couldn't be reached, so it doesn't know yet that you saved the key. Check your connection and choose Done again."
        : "The panel couldn't note that you saved the key. Choose Done again in a moment.",
    }
  }
  clearRecoveryKey()
  return { ok: true }
}
