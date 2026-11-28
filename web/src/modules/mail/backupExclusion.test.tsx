import { renderToStaticMarkup } from 'react-dom/server'
import { describe, expect, it } from 'vitest'
import { MailboxBackupSwitch } from './MailboxBackupSwitch.tsx'
import { showsBackupSwitch } from './rules.ts'
import type { Mailbox } from './types.ts'

const done = async () => undefined

const mailbox: Mailbox = {
  id: '7',
  address: 'info@example.com',
  domain: 'example.com',
  local_part: 'info',
  owner: 'owner',
  quota_bytes: 0,
  send_per_hour: 100,
  send_per_day: 1000,
  created_at: '2026-11-20T10:00:00Z',
  usage: null,
  display_name: '',
  app_passwords_only: false,
  kind: 'personal',
  keep_sent_copy: false,
  shared_with: [],
  access_to: [],
  backup_excluded: false,
}

describe('leaving a mailbox out of backups', () => {
  it('shows the switch while backups are set up or it is not known', () => {
    expect(showsBackupSwitch(true, mailbox)).toBe(true)
    expect(showsBackupSwitch(null, mailbox)).toBe(true)
    expect(showsBackupSwitch(false, mailbox)).toBe(false)
    expect(showsBackupSwitch(false, { backup_excluded: undefined })).toBe(false)
  })

  it('keeps the switch for a mailbox that is left out, so it can be taken in again', () => {
    expect(showsBackupSwitch(false, { ...mailbox, backup_excluded: true })).toBe(true)
  })

  it('says in plain words what leaving out means, and shows the state', () => {
    let html = renderToStaticMarkup(<MailboxBackupSwitch mailbox={mailbox} onChanged={done} />)
    expect(html).toContain('Leave out of backups')
    expect(html).toContain('mail, calendars and contacts are not in backups')
    expect(html).toContain('aria-checked="false"')
    html = renderToStaticMarkup(<MailboxBackupSwitch mailbox={{ ...mailbox, backup_excluded: true }} onChanged={done} />)
    expect(html).toContain('aria-checked="true"')
  })
})
