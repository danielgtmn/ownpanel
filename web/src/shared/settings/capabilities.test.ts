import { describe, expect, it } from 'vitest'
import { installCommand, INSTALLER_URL } from './capabilities.ts'

const ok = { available: true }
const off = { available: false, reason: 'off' }

describe('installCommand', () => {
  it('names what the installer turns on', () => {
    expect(installCommand(off, ok)).toBe(`curl -fsSL ${INSTALLER_URL} | sudo bash -s -- --builds`)
    expect(installCommand(ok, { available: false, reason: 'install' })).toMatch(/-- --apps$/)
    expect(installCommand(off, { available: false, reason: 'not_configured' })).toMatch(/-- --builds --apps$/)
  })

  it('offers nothing when all is there, still loading, or the installer cannot help', () => {
    expect(installCommand(ok, ok)).toBeNull()
    expect(installCommand(undefined, undefined)).toBeNull()
    expect(installCommand({ available: false, reason: 'system' }, { available: false, reason: 'preparing' })).toBeNull()
    expect(installCommand({ available: false, reason: 'disk' }, { available: false, reason: 'network' })).toBeNull()
  })
})
