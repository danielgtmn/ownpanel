import { MutationObserver } from '@tanstack/react-query'
import { renderToStaticMarkup } from 'react-dom/server'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { createTestQueryClient, withQuery } from '../../shared/query/testing.tsx'
import { setMailboxBackupExcluded } from './api.ts'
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
  it('shows the switch where the panel offers it', () => {
    expect(showsBackupSwitch({ ...mailbox, backup_exclusion_offered: true })).toBe(true)
    expect(showsBackupSwitch({ ...mailbox, backup_exclusion_offered: false })).toBe(false)
  })

  it('shows no switch when an older panel does not say', () => {
    expect(showsBackupSwitch({ backup_exclusion_offered: undefined })).toBe(false)
  })

  it('says in plain words what leaving out means, and shows the state', () => {
    let html = renderToStaticMarkup(withQuery(<MailboxBackupSwitch mailbox={mailbox} onChanged={done} />))
    expect(html).toContain('out of backups</label>')
    expect(html).toContain('mail, calendars and contacts are not in backups')
    expect(html).toContain('aria-checked="false"')
    html = renderToStaticMarkup(
      withQuery(<MailboxBackupSwitch mailbox={{ ...mailbox, backup_excluded: true }} onChanged={done} />),
    )
    expect(html).toContain('aria-checked="true"')
  })
})

describe('switching a mailbox out of backups and back', () => {
  const reload = vi.fn(async () => undefined)
  // The switch's mutation, which shows a failure as a toast itself.
  const save = (excluded: boolean) =>
    new MutationObserver(createTestQueryClient(), {
      mutationFn: (next: boolean) => setMailboxBackupExcluded(mailbox.id, next),
      meta: { errorToast: true },
    }).mutate(excluded)
  beforeEach(() => {
    vi.clearAllMocks()
    ui.confirm.mockResolvedValue(true)
    ui.request.mockResolvedValue({ ...mailbox, backup_excluded: true })
  })

  it('asks before leaving it out, then saves and reloads', async () => {
    expect(await changeMailboxBackup(mailbox, true, reload, save)).toBe(true)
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
    expect(await changeMailboxBackup(mailbox, true, reload, save)).toBe(false)
    expect(ui.request).not.toHaveBeenCalled()
    expect(reload).not.toHaveBeenCalled()
  })

  it('takes it in again at once, without asking', async () => {
    await changeMailboxBackup(mailbox, false, reload, save)
    expect(ui.confirm).not.toHaveBeenCalled()
    expect(ui.request).toHaveBeenCalledWith('/mail/mailboxes/7/backup', { method: 'PUT', body: { excluded: false } })
    expect(ui.toast.success).toHaveBeenCalledWith('info@example.com is backed up again from the next backup on.')
    expect(reload).toHaveBeenCalledOnce()
  })

  it('says what went wrong and still reloads', async () => {
    ui.request.mockRejectedValue(new Error('the panel did not answer'))
    await changeMailboxBackup(mailbox, false, reload, save)
    expect(ui.toast.error).toHaveBeenCalledOnce()
    expect(ui.toast.success).not.toHaveBeenCalled()
    expect(reload).toHaveBeenCalledOnce()
  })

  it('names the mailbox for screen readers', () => {
    const html = renderToStaticMarkup(withQuery(<MailboxBackupSwitch mailbox={mailbox} onChanged={reload} />))
    expect(html).toContain('Leave<span class="visually-hidden"> info@example.com</span> out of backups')
  })
})
