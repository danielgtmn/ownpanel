import { ApiError } from '../api/index.ts'
import { registrableDomain } from '../families/suffix.ts'
import { hrefFor, hrefWithQuery, settingsHref } from '../routing/index.ts'

// One thing that uses names in a domain, as the server lists it (`uses`). name is empty for things of other
// people the person may not see.
export type DomainUse = {
  kind: 'site' | 'redirect' | 'mail' | 'panel'
  name: string
  domains: string[]
}

export type UsedByLink = {
  label: string
  // Where it is opened; absent for things of other people.
  href?: string
  // The names in the domain it uses, shown next to the label.
  detail?: string
}

const OTHERS: Record<DomainUse['kind'], string> = {
  site: 'A site of another person',
  redirect: 'A redirect of another person',
  mail: 'E-mail of another person',
  panel: 'Panel address',
}

export function linkFor(use: DomainUse): UsedByLink {
  const domains = use.domains.join(', ')
  if (!use.name) return { label: OTHERS[use.kind], detail: domains || undefined }
  switch (use.kind) {
    case 'site':
      return { label: `Site ${use.name}`, href: hrefFor('sites', use.name), detail: domains }
    case 'redirect':
      return { label: `Redirect of ${use.name}`, href: hrefWithQuery(['redirects'], { family: registrableDomain(use.name) }) }
    case 'mail':
      return { label: `E-mail for ${use.name}`, href: hrefFor('mail', use.name) }
    case 'panel':
      return { label: 'Panel address', href: settingsHref('server'), detail: use.name }
  }
}

const KINDS = new Set<string>(['site', 'redirect', 'mail', 'panel'])

// The uses in an answer of the server, keeping only well-formed entries of known kinds.
export function usesOf(value: unknown): DomainUse[] {
  if (!Array.isArray(value)) return []
  return value.flatMap((item): DomainUse[] => {
    if (!item || typeof item !== 'object') return []
    const { kind, name, domains } = item as Record<string, unknown>
    if (typeof kind !== 'string' || !KINDS.has(kind) || typeof name !== 'string') return []
    const names = Array.isArray(domains) ? domains.filter((d): d is string => typeof d === 'string') : []
    return [{ kind: kind as DomainUse['kind'], name, domains: names }]
  })
}

// What still uses a domain, from the answer to deleting it or taking it out of the panel.
export function usesFromError(error: unknown): DomainUse[] {
  if (!(error instanceof ApiError) || error.code !== 'in_use') return []
  const body = error.body
  return body && typeof body === 'object' && 'uses' in body ? usesOf(body.uses) : []
}

export const keyOf = (use: DomainUse) => `${use.kind}:${use.name}:${use.domains.join(',')}`
