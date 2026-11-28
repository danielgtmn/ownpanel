import { useSyncExternalStore } from 'react'

// A recovery key that was just created and not yet confirmed as written down.
// It is shown only once, so it lives here, above the pages: going back in the
// browser, being signed out or closing a form must not lose it. It is kept in
// memory only, never in storage, the address or a log, and it is gone when
// the person confirms they saved it or the page is reloaded.
let pending: string | null = null
const listeners = new Set<() => void>()

function emit() {
  listeners.forEach((listener) => listener())
}

export function showRecoveryKey(key: string) {
  pending = key
  emit()
}

export function clearRecoveryKey() {
  pending = null
  emit()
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
