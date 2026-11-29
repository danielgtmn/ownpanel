import { renderToStaticMarkup } from 'react-dom/server'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { withQuery } from '../../shared/query/testing.tsx'
import { AIAccessSection } from './AIAccessSection.tsx'
import { changeAIAccess, mailboxAIText, mayUseAI } from './aiAccess.ts'
import { setMailboxMayUseAI, setMailDomainMayUseAI } from './api.ts'
import { MailboxAISwitch } from './MailboxAISwitch.tsx'
import type { MailDomain, Mailbox } from './types.ts'

const ui = vi.hoisted(() => ({
  toast: { success: vi.fn(), error: vi.fn(), warning: vi.fn() },
  request: vi.fn(),
}))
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
  may_use_ai: true,
}

const domain: MailDomain = {
  domain: 'example.com',
  owner: 'owner',
  active: true,
  activated_at: null,
  checked_at: null,
  problem: '',
  mailboxes: 1,
  aliases: 0,
  dkim_selector: '',
  dkim_record: '',
  created_at: '2026-11-20T10:00:00Z',
  organisation: null,
  may_use_ai: true,
}

describe('whether AI programs may use a mailbox', () => {
  it('is allowed unless the panel says otherwise', () => {
    expect(mayUseAI({ may_use_ai: true })).toBe(true)
    expect(mayUseAI({ may_use_ai: undefined })).toBe(true)
    expect(mayUseAI({ may_use_ai: false })).toBe(false)
  })

  it('says what the switch does, and when the whole domain is off', () => {
    expect(mailboxAIText(mailbox, true)).toContain('read and organise')
    expect(mailboxAIText(mailbox, false)).toBe('Turned off for every mailbox of example.com.')
  })

  it('shows the mailbox switch on, off, and off for the whole domain', () => {
    let html = renderToStaticMarkup(withQuery(<MailboxAISwitch mailbox={mailbox} domainAllowed onChanged={done} />))
    expect(html).toContain('<span class="visually-hidden">info@example.com </span>May be used from AI programs')
    expect(html).toContain('aria-checked="true"')
    expect(html).not.toContain('Turned off for every mailbox')
    html = renderToStaticMarkup(
      withQuery(<MailboxAISwitch mailbox={{ ...mailbox, may_use_ai: false }} domainAllowed onChanged={done} />),
    )
    expect(html).toContain('aria-checked="false"')
    html = renderToStaticMarkup(withQuery(<MailboxAISwitch mailbox={mailbox} domainAllowed={false} onChanged={done} />))
    expect(html).toContain('aria-checked="false"')
    expect(html).toContain('Turned off for every mailbox of example.com.')
    expect(html).toContain('aria-disabled="true"')
  })

  it('shows the domain switch', () => {
    let html = renderToStaticMarkup(withQuery(<AIAccessSection mail={domain} onChange={done} />))
    expect(html).toContain('Mailboxes of this domain may be used from AI programs')
    expect(html).toContain('aria-checked="true"')
    html = renderToStaticMarkup(withQuery(<AIAccessSection mail={{ ...domain, may_use_ai: false }} onChange={done} />))
    expect(html).toContain('aria-checked="false"')
  })
})

describe('switching AI programs on and off', () => {
  const reload = vi.fn(async () => undefined)
  beforeEach(() => {
    vi.clearAllMocks()
    ui.request.mockResolvedValue({ ...mailbox, may_use_ai: false })
  })

  it('sends the mailbox switch', async () => {
    await setMailboxMayUseAI('7', false)
    expect(ui.request).toHaveBeenCalledWith('/mail/mailboxes/7/may-use-ai', { method: 'PUT', body: { allowed: false } })
  })

  it('sends the domain switch', async () => {
    ui.request.mockResolvedValue({ ...domain, may_use_ai: false })
    const next = await setMailDomainMayUseAI('example.com', false)
    expect(ui.request).toHaveBeenCalledWith('/mail/domains/example.com/may-use-ai', {
      method: 'PUT',
      body: { allowed: false },
    })
    expect(next.may_use_ai).toBe(false)
  })

  it('saves, says so and reloads', async () => {
    const save = vi.fn(async () => undefined)
    await changeAIAccess('info@example.com', false, save, reload)
    expect(save).toHaveBeenCalledWith(false)
    expect(ui.toast.success).toHaveBeenCalledWith('AI programs can no longer use info@example.com.')
    expect(reload).toHaveBeenCalledOnce()
    await changeAIAccess('info@example.com', true, save, reload)
    expect(ui.toast.success).toHaveBeenLastCalledWith('AI programs may use info@example.com again.')
  })

  it('says what went wrong and still reloads', async () => {
    await changeAIAccess('info@example.com', true, () => Promise.reject(new Error('the panel did not answer')), reload)
    expect(ui.toast.error).toHaveBeenCalledOnce()
    expect(reload).toHaveBeenCalledOnce()
  })
})
