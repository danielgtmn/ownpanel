import { Dialog } from '@ui-sdk/react/dialog'
import { renderToStaticMarkup } from 'react-dom/server'
import { describe, expect, it } from 'vitest'
import type { ClientSettings, Collection, Collections, ReceivedCollection } from './api.ts'
import { CalendarsSection } from './CalendarsSection.tsx'
import { CollectionShareForm } from './CollectionShareDialog.tsx'
import { addShareError, shareName, sharedWithText, suggestions } from './collectionShares.ts'
import { collectionsKey, receivedCollectionsKey } from './queries.ts'
import { createTestQueryClient, withQuery } from '../shared/query/testing.tsx'
import { calendarRows, entriesText, importedText, importFileError } from './rules.ts'

const noop = () => undefined

const client: ClientSettings = {
  server: 'mail.example.com',
  imap_port: 993,
  smtp_port: 465,
  smtp_starttls_port: 587,
  user_name_is_address: true,
  dav_url: 'https://mail.example.com/dav/',
}

describe('calendars and contacts', () => {
  it('shows the settings for calendar and contacts programs only when the server offers them', () => {
    const rows = calendarRows(client, 'anna@example.com', false)
    expect(rows.map((r) => r.value)).toEqual([
      'https://mail.example.com/dav/',
      'anna@example.com',
      'Your mailbox password, or better an app password',
    ])
    expect(calendarRows({ ...client, dav_url: undefined }, 'anna@example.com', false)).toEqual([])
    expect(calendarRows(client, 'anna@example.com', true)[2].value).toBe('An app password')
    const html = renderToStaticMarkup(withQuery(<CalendarsSection client={client} address="anna@example.com" appPasswordsOnly={false} freeBusyShown notifyInvitations onChange={noop} />))
    expect(html).toContain('Calendars and contacts')
    expect(html).toContain('https://mail.example.com/dav/')
    expect(html).not.toMatch(/CalDAV|CardDAV|WebDAV|vCard|iCalendar|free\/busy/i)
    expect(html).toContain('Others in my organisation can see when I’m busy')
    expect(html).toMatch(/role="switch"[^>]*aria-checked="true"/)
    const off = renderToStaticMarkup(
      withQuery(<CalendarsSection client={client} address="anna@example.com" appPasswordsOnly={false} freeBusyShown={false} notifyInvitations={false} onChange={noop} />),
    )
    expect(off).toMatch(/role="switch"[^>]*aria-checked="false"/)
    // The mail about invitations: on by default, its own switch.
    expect(html).toContain('Tell me by mail about invitations from my organisation')
    expect(html.match(/role="switch"[^>]*aria-checked="true"/g)).toHaveLength(2)
    expect(off.match(/role="switch"[^>]*aria-checked="false"/g)).toHaveLength(2)
    const mixed = renderToStaticMarkup(
      withQuery(<CalendarsSection client={client} address="anna@example.com" appPasswordsOnly={false} freeBusyShown notifyInvitations={false} onChange={noop} />),
    )
    expect(mixed.match(/aria-checked="(true|false)"/g)).toEqual(['aria-checked="true"', 'aria-checked="false"'])
    expect(renderToStaticMarkup(withQuery(<CalendarsSection client={{ ...client, dav_url: undefined }} address="a@b.c" appPasswordsOnly={false} freeBusyShown notifyInvitations onChange={noop} />))).toBe('')
  })

  it('lists the calendars and address books once they are loaded', () => {
    const queries = createTestQueryClient()
    const loaded: Collections = {
      max_file_bytes: 1000,
      collections: [
        { kind: 'calendar', name: 'home', display_name: 'Home', color: '#ff0000ff', objects: 2, bytes: 10, shares: [] },
        {
          kind: 'addressbook',
          name: 'people',
          display_name: 'People',
          color: '',
          objects: 1,
          bytes: 10,
          shares: [{ address: 'ben@example.com', display_name: 'Ben', access: 'read', active: false }],
        },
      ],
    }
    queries.setQueryData(collectionsKey, loaded)
    const html = renderToStaticMarkup(
      withQuery(<CalendarsSection client={client} address="anna@example.com" appPasswordsOnly={false} freeBusyShown notifyInvitations onChange={noop} />, queries),
    )
    expect(html).toContain('Home')
    expect(html).toContain('2 entries · Only you')
    expect(html).toContain('1 contact · Shared with Ben (ben@example.com)')
    expect(html).toContain('Some sharing not in effect')
    expect(html).toContain('Share<span class="visually-hidden"> Home</span>')
    expect(html).not.toContain('Loading your calendars')
    expect(html).not.toContain('Shared with you')
  })

  it('lists what others shared, with a way to remove it from the list', () => {
    const queries = createTestQueryClient()
    queries.setQueryData(collectionsKey, { max_file_bytes: 1000, collections: [] } satisfies Collections)
    const received: ReceivedCollection[] = [
      {
        id: 'x1',
        kind: 'calendar',
        display_name: 'Holidays (Ben)',
        name: 'Holidays',
        color: '',
        owner_address: 'ben@example.com',
        owner_display_name: 'Ben',
        access: 'read-write',
      },
    ]
    queries.setQueryData(receivedCollectionsKey, received)
    const html = renderToStaticMarkup(
      withQuery(<CalendarsSection client={client} address="anna@example.com" appPasswordsOnly={false} freeBusyShown notifyInvitations onChange={noop} />, queries),
    )
    expect(html).toContain('Shared with you')
    expect(html).toContain('Holidays (Ben)')
    expect(html).toContain('From Ben (ben@example.com) · Can view and change')
    expect(html).toContain('Remove from my list')
  })

  it('edits who a calendar is shared with in a dialog', () => {
    const collection: Collection = {
      kind: 'calendar',
      name: 'home',
      display_name: 'Home',
      color: '',
      objects: 0,
      bytes: 0,
      shares: [
        { address: 'ben@example.com', display_name: 'Ben', access: 'read-write', active: true },
        { address: 'carl@example.com', display_name: '', access: 'read', active: false },
      ],
    }
    const people = [
      { address: 'ben@example.com', display_name: 'Ben' },
      { address: 'dora@example.com', display_name: 'Dora' },
    ]
    const html = renderToStaticMarkup(
      <Dialog open>
        <CollectionShareForm own="anna@example.com" collection={collection} people={people} onSubmit={async () => undefined} />
      </Dialog>,
    )
    expect(html).toContain('Ben (ben@example.com)')
    expect(html).toContain('Can view and change')
    expect(html).toContain('Not in effect')
    expect(html).toContain('Add someone')
    // Suggestions leave out those in the list already.
    expect(html).toContain('value="dora@example.com"')
    expect(html).not.toContain('<option value="ben@example.com"')
    expect(html).not.toMatch(/CalDAV|CardDAV|WebDAV|ACL|privilege/i)
    const empty = renderToStaticMarkup(
      <Dialog open>
        <CollectionShareForm own="anna@example.com" collection={{ ...collection, shares: [] }} people={[]} onSubmit={async () => undefined} />
      </Dialog>,
    )
    expect(empty).toContain('Not shared yet')
  })

  it('describes sharing and checks an address before it is added', () => {
    expect(sharedWithText([])).toBe('Only you')
    expect(sharedWithText([{ address: 'b@x.org', display_name: '', access: 'read', active: true }])).toBe('Shared with b@x.org')
    expect(
      sharedWithText([
        { address: 'b@x.org', display_name: '', access: 'read', active: true },
        { address: 'c@x.org', display_name: '', access: 'read', active: true },
      ]),
    ).toBe('Shared with 2 people')
    expect(shareName({ address: '', display_name: '' })).toBe('A removed mailbox')
    expect(addShareError('', 'a@x.org', [])).toContain('Enter the address')
    expect(addShareError('nope', 'a@x.org', [])).toContain('whole e-mail address')
    expect(addShareError('A@x.org', 'a@x.org', [])).toContain('someone else')
    expect(addShareError('B@x.org ', 'a@x.org', [{ address: 'b@x.org' }])).toContain('in the list already')
    expect(addShareError('c@x.org', 'a@x.org', [{ address: 'b@x.org' }])).toBeNull()
    expect(suggestions([{ address: 'a@x.org' }, { address: 'b@x.org' }, { address: 'c@x.org' }], 'A@x.org', [{ address: 'b@x.org' }])).toEqual([
      { address: 'c@x.org' },
    ])
  })

  it('counts entries and describes an import', () => {
    expect(entriesText({ kind: 'calendar', objects: 1 })).toBe('1 entry')
    expect(entriesText({ kind: 'addressbook', objects: 1200 })).toBe('1,200 contacts')
    expect(importedText({ added: 2, replaced: 1, skipped: 0 }, 'calendar')).toBe('2 entries added, 1 entry updated.')
    expect(importedText({ added: 0, replaced: 0, skipped: 3 }, 'addressbook')).toBe("No contacts found in the file. 3 contacts couldn't be imported.")
  })

  it('checks the file before uploading', () => {
    expect(importFileError({ name: 'cal.ICS', size: 10 }, 'calendar', 1000)).toBeNull()
    expect(importFileError({ name: 'cal.vcf', size: 10 }, 'calendar', 1000)).toContain('.ics')
    expect(importFileError({ name: 'people.vcf', size: 2000 }, 'addressbook', 1000)).toContain('larger than')
    expect(importFileError({ name: 'people.vcf', size: 0 }, 'addressbook', 1000)).toBe('The file is empty.')
  })
})
