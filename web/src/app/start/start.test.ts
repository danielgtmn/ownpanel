import { describe, expect, it } from 'vitest'
import { buildFamilies, overviewSummary, type DomainSources } from '../../shared/families/index.ts'
import { checklist, checklistDone, checklistProgress, problems } from './start.ts'

const empty: DomainSources = { sites: [], zones: [], redirects: [], domains: [] }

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
    ])
    expect(checklistProgress(items)).toBe('0 of 3 done')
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
    expect(checklistDone(items)).toBe(true)
    expect(checklistDone(listFor({ ...sources, sites: [] }))).toBe(false)
  })

  it('fills the first domain into open steps', () => {
    const items = listFor({ ...empty, domains: ['example.com'] })
    expect(items.find((item) => item.id === 'site')?.href).toBe('#/sites?new=1&domain=example.com')
  })

  it('counts a connected account without domains, and a domain added by hand', () => {
    const items = listFor({ ...empty, domains: ['example.org'] }, 1)
    expect(items.filter((item) => item.done).map((item) => item.id)).toEqual(['dns', 'domain'])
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
    }
    const families = buildFamilies(sources)
    expect(problems(families, { 'shop.de': 'points_here' })).toEqual([
      { domain: 'example.com', text: 'The site blog has no content yet.' },
    ])
    expect(problems(families, { 'shop.de': 'no_record' }).map((problem) => problem.domain)).toContain('shop.de')
  })
})

describe('overview summary', () => {
  it('counts domains, sites and redirects', () => {
    const sources: DomainSources = { ...empty, domains: ['example.com'] }
    expect(overviewSummary(sources, buildFamilies(sources))).toBe('1 domain · 0 sites · 0 redirects')
    expect(overviewSummary(empty, [])).toBe('0 domains · 0 sites · 0 redirects')
  })
})
