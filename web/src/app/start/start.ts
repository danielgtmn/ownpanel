import { attentionText, familyStatus, type DomainSources, type Family, type PointStates } from '../../shared/families/index.ts'
import { addDomainHref, connectAccountHref, newMailHref, newSiteHref } from '../../shared/routing/index.ts'

export type ChecklistItem = { id: 'dns' | 'domain' | 'site' | 'mail'; label: string; done: boolean; href: string }

export type ChecklistInput = {
  sources: DomainSources
  families: Family[]
  /** The person's connected DNS accounts; null while they load. */
  dnsAccounts: number | null
}

// The first things to do on a new panel, each ticked off by what exists. E-mail is left out for people
// who may not see it.
export function checklist({ sources, families, dnsAccounts }: ChecklistInput): ChecklistItem[] {
  const firstDomain = families[0]?.domain
  const items: ChecklistItem[] = [
    {
      id: 'dns',
      label: 'Connect a DNS account',
      done: (dnsAccounts ?? 0) > 0 || sources.zones.length > 0,
      href: connectAccountHref(),
    },
    { id: 'domain', label: 'Add a domain', done: families.length > 0, href: addDomainHref() },
    { id: 'site', label: 'Create your first site', done: sources.sites.length > 0, href: newSiteHref(firstDomain) },
  ]
  if (sources.mailDomains) {
    items.push({
      id: 'mail',
      label: 'Turn on e-mail for a domain',
      done: sources.mailDomains.length > 0,
      href: newMailHref(firstDomain),
    })
  }
  return items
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
    .map((family) => {
      const text = attentionText(family, states)
      // Shown on a line of its own; only a domain at the start keeps its small letter.
      return { domain: family.domain, text: text.startsWith('e-mail') ? `E${text.slice(1)}` : text }
    })
}
