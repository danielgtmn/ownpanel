import { describe, expect, it } from 'vitest'
import { defaultRestoreFolder, restoreActive, restoreSentence, restoreShare, validateRestoreFolder } from './restore.ts'
import type { MailRestore } from './types.ts'

const base: MailRestore = {
  id: 'r1',
  address: 'info@example.com',
  state: 'fetching',
  target: 't',
  target_name: 'Box',
  snapshot: 's',
  snapshot_time: '2026-11-27T03:00:00Z',
  folder: 'Restored 2026-11-28',
  fetched: 0,
  fetched_bytes: 0,
  size: 0,
  sent: 0,
  messages: 0,
  copied: 0,
  skipped: 0,
  failed: 0,
  left_out: 0,
  renamed: 0,
  no_index: false,
  error: '',
  started_by: 'admin',
  started_at: '2026-11-28T10:00:00Z',
  finished_at: null,
}

describe('restore folder', () => {
  it('is named after the local date', () => {
    expect(defaultRestoreFolder(new Date(2026, 10, 8, 23, 30))).toBe('Restored 2026-11-08')
  })
  it('refuses names the mail server would refuse', () => {
    expect(validateRestoreFolder('Restored 2026-11-28')).toBeNull()
    expect(validateRestoreFolder('  ')).toMatch(/Enter/)
    expect(validateRestoreFolder('a/b')).toMatch(/“\/”/)
    expect(validateRestoreFolder('inbox')).toMatch(/INBOX/)
    expect(validateRestoreFolder('a*b')).toMatch(/control/)
    expect(validateRestoreFolder('x'.repeat(101))).toMatch(/100/)
    expect(validateRestoreFolder('€'.repeat(70))).toMatch(/shorter/)
  })
})

describe('restore progress', () => {
  it('follows the steps', () => {
    expect(restoreActive(null)).toBe(false)
    expect(restoreActive(base)).toBe(true)
    expect(restoreSentence(base)).toBe('Reading the backup…')
    expect(restoreSentence({ ...base, fetched: 1200, fetched_bytes: 5 * 1024 ** 2 })).toMatch(/^1,200 messages fetched/)
    const handover = {
      ...base,
      state: 'handover' as const,
      size: 200,
      sent: 50,
    }
    expect(restoreShare(handover)).toBe(25)
    const importing = {
      ...base,
      state: 'importing' as const,
      messages: 10,
      copied: 4,
      skipped: 1,
    }
    expect(restoreShare(importing)).toBe(50)
    expect(restoreSentence(importing)).toBe('5 of 10 messages put into “Restored 2026-11-28”.')
  })
  it('sums up the end', () => {
    const done = {
      ...base,
      state: 'done' as const,
      messages: 10,
      copied: 8,
      skipped: 2,
      finished_at: '2026-11-28T10:05:00Z',
    }
    expect(restoreActive(done)).toBe(false)
    expect(restoreShare(done)).toBeNull()
    expect(restoreSentence(done)).toBe('8 messages put into “Restored 2026-11-28” · 2 already there.')
    expect(restoreSentence({ ...base, state: 'failed', finished_at: 'x' })).toBe('')
  })
})
