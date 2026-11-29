import { describe, expect, it } from 'vitest'
import { buildFamilies, overviewSummary, type DomainSources } from '../../shared/families/index.ts'
import { checklist, checklistDone, checklistProgress, problems } from './start.ts'

const empty: DomainSources = { sites: [], zones: [], redirects: [], mailDomains: [], domains: [] }

function listFor(sources: DomainSources, dnsAccounts: number | null = 0) {
  return checklist({ sources, families: buildFamilies(sources), dnsAccounts })
}

describe('getting started', () => {
  it('starts with nothing done on a new panel', () => {
    const items = listFor(empty)
    expect(items.map((item) => [item.id, item.done])).toEqual([
      ['dns', false],
      ['domain', false],
      ['site', false],
      ['mail', false],
    ])
    expect(checklistProgress(items)).toBe('0 of 4 done')
    expect(items.find((item) => item.id === 'dns')?.href).toBe('#/settings/services?connect=1')
    expect(items.find((item) => item.id === 'site')?.href).toBe('#/sites?new=1')
  })

  it('ticks off what exists', () => {
    const sources: DomainSources = {
      ...empty,
      zones: [{ connectionId: '1', connectionName: 'H', name: 'example.com' }],
      sites: [{ name: 'blog', domains: ['blog.example.com'], live: true }],
    }
    const items = listFor(sources)
    expect(items.filter((item) => item.done).map((item) => item.id)).toEqual(['dns', 'domain', 'site'])
    // Open steps fill in the first domain.
    expect(items.find((item) => item.id === 'mail')?.href).toBe('#/mail?new=1&domain=example.com')
    expect(checklistDone(items)).toBe(false)
    expect(checklistDone(listFor({ ...sources, mailDomains: [{ domain: 'example.com', active: false }] }))).toBe(true)
  })

  it('counts a connected account without domains, and a domain added by hand', () => {
    const items = listFor({ ...empty, domains: ['example.org'] }, 1)
    expect(items.filter((item) => item.done).map((item) => item.id)).toEqual(['dns', 'domain'])
  })

  it('leaves e-mail out for people who may not see it', () => {
    const items = listFor({ ...empty, mailDomains: undefined })
    expect(items.map((item) => item.id)).toEqual(['dns', 'domain', 'site'])
  })
})

describe('problems', () => {
  it('lists the domains that need attention, with what to do', () => {
    const sources: DomainSources = {
      ...empty,
      sites: [
        { name: 'blog', domains: ['blog.example.com'], live: false },
        { name: 'shop', domains: ['shop.de'], live: true },
      ],
      mailDomains: [{ domain: 'mail-only.org', active: false }],
    }
    const families = buildFamilies(sources)
    expect(problems(families, { 'shop.de': 'points_here' })).toEqual([
      { domain: 'example.com', text: 'The site blog has no content yet.' },
      { domain: 'mail-only.org', text: 'E-mail for mail-only.org waits for its mail records.' },
    ])
    expect(problems(families, { 'shop.de': 'no_record' }).map((problem) => problem.domain)).toContain('shop.de')
  })
})

describe('overview summary', () => {
  it('counts e-mail too, when the person may see it', () => {
    const sources: DomainSources = { ...empty, mailDomains: [{ domain: 'example.com', active: true }] }
    expect(overviewSummary(sources, buildFamilies(sources))).toBe('1 domain · 0 sites · 0 redirects · e-mail on 1 domain')
    expect(overviewSummary({ ...empty, mailDomains: undefined }, [])).toBe('0 domains · 0 sites · 0 redirects')
  })
})
