import { describe, expect, it } from 'vitest'
import { clearRecoveryKey, getRecoveryKey, hashWhileKeyPending, showRecoveryKey, subscribeRecoveryKey } from './recoveryKey.ts'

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
    clearRecoveryKey()
  })

  it('leads every other address back to the backups page', () => {
    expect(hashWhileKeyPending('#/backups')).toBeNull()
    expect(hashWhileKeyPending('#/sites')).toBe('#/backups')
    expect(hashWhileKeyPending('')).toBe('#/backups')
    expect(hashWhileKeyPending('#/backups?new=1')).toBe('#/backups')
  })
})
