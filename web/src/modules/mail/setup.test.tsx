import { Dialog } from '@ui-sdk/react/dialog'
import { renderToStaticMarkup } from 'react-dom/server'
import { describe, expect, it } from 'vitest'
import { createTestQueryClient, withQuery } from '../../shared/query/testing.tsx'
import { ConnectSteps } from './ConnectDeviceDialog.tsx'
import { EnableMailContent } from './EnableMailDialog.tsx'
import { MailboxRow } from './MailDomainPage.tsx'
import { mailKeys } from './queries.ts'
import type { DomainSourceLists } from './rules.ts'
import type { Mailbox, MailStatus } from './types.ts'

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

const noop = () => {}
const later = async () => {}
const handlers = {
  onPassword: noop,
  onConnect: noop,
  onDisplayName: noop,
  onLimits: noop,
  onCreateAppPassword: noop,
  onImport: noop,
  onChooseFolders: noop,
  onImportsSettled: noop,
  onRestore: noop,
  onRestoreSettled: noop,
  onDownload: later,
  onUnblock: later,
  onDelete: later,
  onMakeShared: later,
  onMakePersonal: noop,
  onMakeResource: later,
  onBooking: noop,
  offerResource: false,
}

function row(box: Mailbox, isAdmin = false) {
  return renderToStaticMarkup(withQuery(<MailboxRow mailbox={box} isAdmin={isAdmin} aiAllowed {...handlers} />))
}

const buttonLabels = (html: string) =>
  [...html.matchAll(/<button[^>]*>(.*?)<\/button>/g)].map((match) => match[1].replace(/<span.*?<\/span>/g, ''))

describe('a mailbox row', () => {
  it('shows two actions and puts the rest in a More menu', () => {
    const html = row(mailbox)
    expect(buttonLabels(html).filter((label) => label && label !== 'More')).toEqual(['Set password', 'Connect a device'])
    expect(html).toContain('More<span class="visually-hidden"> for info@example.com</span>')
    expect(html).not.toContain('Delete')
  })

  it('shows who may use a shared mailbox instead of a password', () => {
    const labels = buttonLabels(row({ ...mailbox, kind: 'shared' }))
    expect(labels).toContain('People with access')
    expect(labels).not.toContain('Set password')
    expect(labels).not.toContain('Connect a device')
  })

  it('shows the booking rules and people with access of a room', () => {
    const room: Mailbox = {
      ...mailbox,
      kind: 'resource',
      booking: { type: 'room', auto: 'accept', bookers: [], window_days: 365, max_minutes: 480, max_booked_minutes: 2400, capacity: 0 },
    }
    const html = row(room)
    expect(buttonLabels(html)).toEqual(expect.arrayContaining(['Booking rules', 'People with access']))
    expect(buttonLabels(html)).not.toContain('Set password')
    expect(html).toContain('Room')
    expect(html).toContain('Free times are booked at once')
  })

  it('lets an administrator allow a blocked mailbox to send right in the row', () => {
    const blocked = { ...mailbox, usage: { blocked: true } as Mailbox['usage'] }
    expect(buttonLabels(row(blocked, true))).toContain('Allow sending')
    expect(buttonLabels(row(blocked, false))).not.toContain('Allow sending')
  })
})

const status: MailStatus = {
  mail_host: 'mail.example.net',
  service_set_up: true,
  reachable: true,
  in_sync: true,
  problem: '',
  client: { server: 'mail.example.net', imap_port: 993, smtp_port: 465, smtp_starttls_port: 587, user_name_is_address: true },
}

function connect(active: boolean, data: MailStatus = status) {
  const client = createTestQueryClient()
  client.setQueryData(mailKeys.status, data)
  return renderToStaticMarkup(withQuery(
      <Dialog open>
        <ConnectSteps mailbox={mailbox} active={active} />
      </Dialog>,
      client,
    ))
}

describe('connecting a device', () => {
  it('offers the Apple setup and the settings with the address as user name', () => {
    const html = connect(true)
    expect(html).toContain('/api/mail/mailboxes/7/apple-profile')
    expect(html).toContain('<code>info@example.com</code>')
    expect(html).toContain('Copy<span class="visually-hidden"> the user name</span>')
    expect(html).not.toContain('receives mail here')
  })

  it('says it works once the domain receives mail', () => {
    expect(connect(false)).toContain('Works once example.com receives mail here.')
  })

  it('says devices cannot connect while the server has no name', () => {
    const html = connect(true, { ...status, client: { ...status.client, server: '' } })
    expect(html).toContain('the mail server has no name')
    expect(html).not.toContain('<dl')
  })
})

function enable(sources: Sources, isAdmin: boolean, initial = '') {
  const client = createTestQueryClient()
  client.setQueryData(mailKeys.domainSources, sources)
  return renderToStaticMarkup(withQuery(
      <Dialog open>
        <EnableMailContent initial={initial} isAdmin={isAdmin} onSubmit={later} />
      </Dialog>,
      client,
    ))
}

type Sources = DomainSourceLists & { connected: boolean }
const none: Sources = { sites: [], redirects: [], zones: [], taken: [], connected: false }

describe('turning on e-mail', () => {
  it('offers the domains a member may use, without a free text field', () => {
    const html = enable({ ...none, sites: ['shop.example.com'], zones: ['example.com'] }, false)
    expect(html).toContain('example.com')
    expect(html).not.toContain('placeholder="example.com"')
    expect(html).not.toContain('Another domain')
  })

  it('tells a member without domains where to start', () => {
    const html = enable(none, false)
    expect(html).toContain('None of your domains can have e-mail yet.')
    expect(html).toContain('#/settings/services?connect=1')
  })

  it('lets a member with a DNS connection type a name in one of its domains', () => {
    const html = enable({ ...none, connected: true }, false)
    expect(html).toContain('placeholder="example.com"')
    expect(html).toContain('like lists.example.org')
  })

  it('lets an administrator type any domain', () => {
    expect(enable(none, true)).toContain('placeholder="example.com"')
    expect(enable({ ...none, zones: ['example.com'] }, true, 'other.org')).toContain('value="other.org"')
  })
})
