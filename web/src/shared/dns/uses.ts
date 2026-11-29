import { registrableDomain } from '../families/suffix.ts'
import { hrefFor, hrefWithQuery, settingsHref } from '../routing/index.ts'

export type DomainUse = {
  kind: 'site' | 'redirect' | 'mail' | 'panel' | 'other'
  label: string
  // Where the thing is opened; absent for things of other people and what isn't recognised.
  href?: string
  // The names in the domain it uses, shown next to the label.
  detail?: string
}

const capitalize = (text: string) => text.charAt(0).toUpperCase() + text.slice(1)

// The server describes each use in a fixed phrase (domainUses in internal/panel/dnszones.go): read it back into a
// link. A phrase it doesn't know stays plain text.
export function parseUse(text: string): DomainUse {
  const trimmed = text.trim()
  let match = /^the site (\S+) \((.+)\)$/.exec(trimmed)
  if (match) return { kind: 'site', label: `Site ${match[1]}`, href: hrefFor('sites', match[1]), detail: match[2] }
  match = /^the redirect of (\S+)$/.exec(trimmed)
  if (match) {
    return {
      kind: 'redirect',
      label: `Redirect of ${match[1]}`,
      href: hrefWithQuery(['redirects'], { family: registrableDomain(match[1]) }),
    }
  }
  match = /^e-mail for (\S+)$/.exec(trimmed)
  if (match) return { kind: 'mail', label: `E-mail for ${match[1]}`, href: hrefFor('mail', match[1]) }
  match = /^the panel itself \((\S+)\)$/.exec(trimmed)
  if (match) return { kind: 'panel', label: 'Panel address', href: settingsHref('server'), detail: match[1] }
  return { kind: 'other', label: capitalize(trimmed) }
}

function splitTopLevel(text: string): string[] {
  const parts: string[] = []
  let depth = 0
  let start = 0
  for (let index = 0; index < text.length; index++) {
    const char = text[index]
    if (char === '(') depth++
    else if (char === ')') depth = Math.max(0, depth - 1)
    else if (char === ',' && depth === 0) {
      parts.push(text.slice(start, index))
      start = index + 1
    }
  }
  parts.push(text.slice(start))
  return parts.map((part) => part.trim()).filter(Boolean)
}

// The uses named in the answer to deleting a domain that is still in use.
export function usesFromMessage(message: string): string[] {
  const match = /still in use by (.+?);\s*remove those first/i.exec(message)
  return match ? splitTopLevel(match[1]) : []
}
