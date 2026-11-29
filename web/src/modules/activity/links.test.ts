import { describe, expect, it } from 'vitest'
import { activityLink, splitAtTarget } from './links.ts'

describe('activityLink', () => {
  it('links what still exists', () => {
    expect(activityLink({ action: 'site.publish', target: 'blog' })).toBe('#/sites/blog')
    expect(activityLink({ action: 'mail.mailbox.create', target: 'anna@shop.example.co.uk' })).toBe('#/mail/shop.example.co.uk')
    expect(activityLink({ action: 'mail.domain.enable', target: 'example.org' })).toBe('#/mail/example.org')
    expect(activityLink({ action: 'mail.records.set', target: 'example.org' })).toBe('#/mail/example.org')
    expect(activityLink({ action: 'mail.alias.create', target: '*@example.org' })).toBe('#/mail/example.org')
    expect(activityLink({ action: 'mail.delivery.not-forwarded', target: 'a@example.org' })).toBe('#/mail/example.org')
    expect(activityLink({ action: 'redirect.create', target: 'old.example.org/blog' })).toBe('#/d/example.org')
    expect(activityLink({ action: 'dns.record.set', target: 'www.example.org' })).toBe('#/d/example.org')
    expect(activityLink({ action: 'user.update', target: 'anna' })).toBe('#/people')
  })

  it('links nothing that was removed or has no page', () => {
    expect(activityLink({ action: 'site.delete', target: 'blog' })).toBeNull()
    expect(activityLink({ action: 'site.source-remove', target: 'blog' })).toBeNull()
    expect(activityLink({ action: 'mail.mailbox.delete', target: 'a@example.org' })).toBeNull()
    expect(activityLink({ action: 'dns.zone.release', target: 'example.org' })).toBeNull()
    expect(activityLink({ action: 'dns.connect', target: 'Hetzner' })).toBeNull()
    expect(activityLink({ action: 'mail.organisation.rename', target: 'Acme' })).toBeNull()
    expect(activityLink({ action: 'mail.host-spf.set', target: 'mail.example.org' })).toBeNull()
    expect(activityLink({ action: 'mail.blocklist.refused', target: 'zen.spamhaus.org' })).toBeNull()
    expect(activityLink({ action: 'mail.listener.failed', target: 'smtp' })).toBeNull()
    expect(activityLink({ action: 'mail.mailbox.blocked', target: '0c4f9a2e' })).toBeNull()
    expect(activityLink({ action: 'token.create', target: 'ci' })).toBeNull()
    expect(activityLink({ action: 'site.publish', target: '' })).toBeNull()
  })
})

describe('splitAtTarget', () => {
  it('finds the target after the actor', () => {
    expect(splitAtTarget('blog created the site blog', 'blog', 4)).toEqual(['blog created the site ', 'blog', ''])
    expect(splitAtTarget('root changed the forwarding of all other addresses @x.org', '*@x.org')).toEqual([
      'root changed the forwarding of ',
      'all other addresses @x.org',
      '',
    ])
    expect(splitAtTarget('root made a change', 'blog')).toBeNull()
  })
})
