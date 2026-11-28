import { describe, expect, it } from 'vitest'
import { groupSecret, qrPath } from './twoFactor.ts'

describe('two-factor helpers', () => {
  it('groups the key in fours', () => {
    expect(groupSecret('ABCDEFGHIJ')).toBe('ABCD EFGH IJ')
    expect(groupSecret('')).toBe('')
  })

  it('draws runs of dark squares as rectangles', () => {
    expect(qrPath(['110', '011'])).toBe('M0 0h2v1h-2zM1 1h2v1h-2z')
    expect(qrPath(['000'])).toBe('')
  })
})
