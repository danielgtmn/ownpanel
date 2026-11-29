import { describe, expect, it } from 'vitest'
import type { User } from '../../shared/session/index.ts'
import { isSelf, otherRole, personMoreActions, roleChangeQuestion, validateNewUser } from './rules.ts'

const anna: User = { id: '1', name: 'anna', email: '', role: 'admin', created_at: '2026-01-01T00:00:00Z' }
const max: User = { id: '2', name: 'max', email: '', role: 'member', created_at: '2026-01-02T00:00:00Z' }

describe('users rules', () => {
  it('flips the role', () => {
    expect(otherRole('admin')).toBe('member')
    expect(otherRole('member')).toBe('admin')
  })

  it('recognises the signed-in person', () => {
    expect(isSelf(anna, anna)).toBe(true)
    expect(isSelf(anna, max)).toBe(false)
  })

  it('validates a new person', () => {
    expect(validateNewUser('max', 'a-long-enough-password')).toEqual({})
    expect(validateNewUser('Max', 'short')).toEqual({
      name: expect.stringMatching(/lowercase/i),
      password: expect.stringMatching(/at least 10/i),
    })
  })

  it('words the role change question for each direction', () => {
    expect(roleChangeQuestion(max).confirmLabel).toBe('Make administrator')
    expect(roleChangeQuestion(anna).confirmLabel).toBe('Make member')
  })

  it('puts the rare actions of a person into More, removing last', () => {
    const noop = () => undefined
    const on = { onChangeRole: noop, onEmail: noop, onResetTwoFactor: noop, onRemove: noop }
    expect(personMoreActions({ ...max, two_factor: true }, false, on).map((a) => a.label)).toEqual([
      'Add e-mail address',
      'Make administrator',
      'Turn off two-factor sign-in',
      'Remove',
    ])
    expect(personMoreActions({ ...anna, email: 'a@example.com', two_factor: true }, true, on).map((a) => a.label)).toEqual([
      'Change e-mail address',
    ])
  })
})
