import { attentionText, familyStatus, type DomainSources, type Family, type PointStates } from '../../shared/families/index.ts'
import { addDomainHref, connectAccountHref, newSiteHref } from '../../shared/routing/index.ts'

export type ChecklistItem = { id: 'dns' | 'domain' | 'site'; label: string; done: boolean; href: string }

export type ChecklistInput = {
  sources: DomainSources
  families: Family[]
  /** The person's connected DNS accounts; null while they load. */
  dnsAccounts: number | null
}

// The first things to do on a new panel, each ticked off by what exists.
export function checklist({ sources, families, dnsAccounts }: ChecklistInput): ChecklistItem[] {
  const firstDomain = families[0]?.domain
  return [
    {
      id: 'dns',
      label: 'Connect a DNS account',
      done: (dnsAccounts ?? 0) > 0 || sources.zones.length > 0,
      href: connectAccountHref(),
    },
    { id: 'domain', label: 'Add a domain', done: families.length > 0, href: addDomainHref() },
    { id: 'site', label: 'Add your first site', done: sources.sites.length > 0, href: newSiteHref(firstDomain) },
  ]
}

export function checklistDone(items: ChecklistItem[]): boolean {
  return items.every((item) => item.done)
}

export function checklistProgress(items: ChecklistItem[]): string {
  return `${items.filter((item) => item.done).length} of ${items.length} done`
}

export type Problem = { domain: string; text: string }

/** The domains that need attention, with what to do, in the order of the sidebar. */
export function problems(families: Family[], states: PointStates): Problem[] {
  return families
    .filter((family) => familyStatus(family, states) === 'attention')
    .map((family) => ({ domain: family.domain, text: attentionText(family, states) }))
}
