import { renderToStaticMarkup } from 'react-dom/server'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { mailBackedUp } from './api.ts'
import { changeMailboxBackup } from './backupExclusion.ts'
import { MailboxBackupSwitch } from './MailboxBackupSwitch.tsx'
import { showsBackupSwitch } from './rules.ts'
import type { Mailbox } from './types.ts'

const ui = vi.hoisted(() => ({
  confirm: vi.fn<(options: { title: string; description: string; confirmLabel: string }) => Promise<boolean>>(),
  toast: { success: vi.fn(), error: vi.fn(), warning: vi.fn() },
  request: vi.fn(),
}))
vi.mock('@ui-sdk/react/alert-dialog', () => ({ confirm: ui.confirm }))
vi.mock('@ui-sdk/react/toast', () => ({ toast: ui.toast }))
vi.mock('../../shared/api/index.ts', async (original) => ({
  ...(await original<typeof import('../../shared/api/index.ts')>()),
  request: ui.request,
}))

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
    expect(html).toContain('out of backups</label>')
    expect(html).toContain('mail, calendars and contacts are not in backups')
    expect(html).toContain('aria-checked="false"')
    html = renderToStaticMarkup(<MailboxBackupSwitch mailbox={{ ...mailbox, backup_excluded: true }} onChanged={done} />)
    expect(html).toContain('aria-checked="true"')
  })
})

describe('switching a mailbox out of backups and back', () => {
  const reload = vi.fn(async () => undefined)
  beforeEach(() => {
    vi.clearAllMocks()
    ui.confirm.mockResolvedValue(true)
    ui.request.mockResolvedValue({ ...mailbox, backup_excluded: true })
  })

  it('asks before leaving it out, then saves and reloads', async () => {
    expect(await changeMailboxBackup(mailbox, true, reload)).toBe(true)
    expect(ui.confirm).toHaveBeenCalledOnce()
    const asked = ui.confirm.mock.calls[0][0]
    expect(asked.title).toBe('Leave info@example.com out of backups?')
    expect(asked.description).toContain("won't be in backups made from now on")
    expect(asked.confirmLabel).toBe('Leave out')
    expect(ui.request).toHaveBeenCalledWith('/mail/mailboxes/7/backup', { method: 'PUT', body: { excluded: true } })
    expect(ui.toast.success).toHaveBeenCalledWith('info@example.com is left out of backups from now on.')
    expect(reload).toHaveBeenCalledOnce()
  })

  it('changes nothing when the person cancels', async () => {
    ui.confirm.mockResolvedValue(false)
    expect(await changeMailboxBackup(mailbox, true, reload)).toBe(false)
    expect(ui.request).not.toHaveBeenCalled()
    expect(reload).not.toHaveBeenCalled()
  })

  it('takes it in again at once, without asking', async () => {
    await changeMailboxBackup(mailbox, false, reload)
    expect(ui.confirm).not.toHaveBeenCalled()
    expect(ui.request).toHaveBeenCalledWith('/mail/mailboxes/7/backup', { method: 'PUT', body: { excluded: false } })
    expect(ui.toast.success).toHaveBeenCalledWith('info@example.com is backed up again from the next backup on.')
    expect(reload).toHaveBeenCalledOnce()
  })

  it('says what went wrong and still reloads', async () => {
    ui.request.mockRejectedValue(new Error('the panel did not answer'))
    await changeMailboxBackup(mailbox, false, reload)
    expect(ui.toast.error).toHaveBeenCalledOnce()
    expect(reload).toHaveBeenCalledOnce()
  })

  it('names the mailbox for screen readers', () => {
    const html = renderToStaticMarkup(<MailboxBackupSwitch mailbox={mailbox} onChanged={reload} />)
    expect(html).toContain('Leave<span class="visually-hidden"> info@example.com</span> out of backups')
  })
})

describe('whether mail is backed up', () => {
  beforeEach(() => vi.clearAllMocks())

  it('needs a target that backs up mail', async () => {
    ui.request.mockResolvedValue({ targets: [{ parts: ['panel', 'sites'] }] })
    expect(await mailBackedUp()).toBe(false)
    ui.request.mockResolvedValue({ targets: [{ parts: ['panel', 'sites'] }, { parts: ['panel', 'mail'] }] })
    expect(await mailBackedUp()).toBe(true)
    ui.request.mockResolvedValue({ targets: [] })
    expect(await mailBackedUp()).toBe(false)
  })

  it('is not known when asking fails', async () => {
    ui.request.mockRejectedValue(new Error('forbidden'))
    expect(await mailBackedUp()).toBeNull()
  })
})
