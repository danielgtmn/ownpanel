import { renderToStaticMarkup } from 'react-dom/server'
import { describe, expect, it } from 'vitest'
import { withQuery } from '../../shared/query/testing.tsx'
import { BookingDialog } from './BookingDialog.tsx'
import { CreateMailboxDialog } from './MailboxDialogs.tsx'
import { SharedAccessPanel } from './MailboxSharing.tsx'
import { accessFacts, bookingFacts, minutesText, parseBookers, validateBookingNumbers } from './rules.ts'
import type { Mailbox } from './types.ts'

const done = async () => undefined

const room: Mailbox = {
  id: '9',
  address: 'room@example.com',
  domain: 'example.com',
  local_part: 'room',
  owner: 'owner',
  quota_bytes: 0,
  send_per_hour: 100,
  send_per_day: 1000,
  created_at: '2026-11-20T10:00:00Z',
  usage: null,
  display_name: 'Meeting room',
  app_passwords_only: false,
  kind: 'resource',
  keep_sent_copy: false,
  booking: {
    type: 'room',
    auto: 'manual',
    bookers: [{ mailbox_id: '1', address: 'anna@example.com', display_name: 'Anna' }],
    window_days: 90,
    max_minutes: 90,
    max_booked_minutes: 600,
    capacity: 8,
  },
  shared_with: [
    { mailbox_id: '1', address: 'anna@example.com', display_name: 'Anna', rights: ['read', 'write'], active: true },
    { mailbox_id: '2', address: 'ben@example.com', display_name: '', rights: ['read'], active: true },
  ],
  access_to: [],
}

describe('rooms and equipment', () => {
  it('reads the bookers: none means everyone, addresses are checked', () => {
    expect(parseBookers('')).toEqual({ bookers: [], error: null })
    expect(parseBookers(' Anna@Example.com\nanna@example.com, team@example.com')).toEqual({
      bookers: ['anna@example.com', 'team@example.com'],
      error: null,
    })
    expect(parseBookers('anna').error).toContain('not an e-mail address')
  })

  it('checks the numbers of the booking rules', () => {
    expect(validateBookingNumbers({ windowDays: 365, maxMinutes: 480, maxBookedMinutes: 2400, capacity: null })).toEqual({})
    const errors = validateBookingNumbers({ windowDays: 0, maxMinutes: null, maxBookedMinutes: 1.5, capacity: -1 })
    expect(Object.keys(errors).sort()).toEqual(['capacity', 'maxBookedMinutes', 'maxMinutes', 'windowDays'])
    expect(validateBookingNumbers({ windowDays: 731, maxMinutes: 1, maxBookedMinutes: 1, capacity: 0 }).windowDays).toBeTruthy()
  })

  it('describes the rules and who looks after the bookings', () => {
    expect(minutesText(90)).toBe('1 hour 30 minutes')
    expect(minutesText(480)).toBe('8 hours')
    expect(bookingFacts(room)).toEqual([
      'Bookings wait for approval',
      'May be booked by anna@example.com',
      'Up to 90 days ahead, at most 1 hour 30 minutes at a time',
      'For 8 people',
    ])
    expect(accessFacts(room)).toEqual(['Bookings looked after by anna@example.com'])
    expect(bookingFacts({ ...room, kind: 'shared' })).toEqual([])
  })

  it('offers a room or equipment when creating a mailbox only when the mail server knows them', () => {
    const without = renderToStaticMarkup(
      <CreateMailboxDialog open onOpenChange={() => undefined} domain="example.com" onSubmit={done} />,
    )
    expect(without).not.toContain('Room or equipment')
    const html = renderToStaticMarkup(
      <CreateMailboxDialog open offerResource onOpenChange={() => undefined} domain="example.com" onSubmit={done} />,
    )
    expect(html).toContain('Room or equipment')
    expect(html).toContain('People book it by inviting it to an event')
  })

  it('shows the booking rules in their dialog, in plain words', () => {
    const html = renderToStaticMarkup(<BookingDialog mailbox={room} onClose={() => undefined} onSubmit={done} />)
    expect(html).toContain('Booking rules')
    expect(html).toContain('Wait for approval')
    expect(html).toContain('Who may book it')
    expect(html).toContain('anna@example.com')
    expect(html).toContain('Days ahead')
    expect(html).toContain('People it holds')
    expect(html).not.toMatch(/caldav|itip|imip|partstat|json|resource/i)
  })

  it('explains what access to a room means, without the copy of sent mail', () => {
    const html = renderToStaticMarkup(withQuery(<SharedAccessPanel mailbox={room} />))
    expect(html).toContain('accept, decline and cancel bookings')
    expect(html).not.toContain('Sent folder')
    expect(html).toContain('anna@example.com')
  })
})
