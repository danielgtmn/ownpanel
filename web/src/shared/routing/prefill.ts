import { hrefWithQuery } from './routing.ts'

const HOST = /^(?=.{1,253}$)([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$/

// Opens the new-site dialog, with the domain filled in when given.
export function newSiteHref(domain?: string): string {
  return hrefWithQuery(['sites'], domain ? { new: '1', domain } : { new: '1' })
}

// Opens the new-redirect dialog, with the domain to redirect filled in when given.
export function newRedirectHref(domain?: string): string {
  return hrefWithQuery(['redirects'], domain ? { new: '1', domain } : { new: '1' })
}

// Opens the dialog that turns on e-mail, with the domain filled in when given.
export function newMailHref(domain?: string): string {
  return hrefWithQuery(['mail'], domain ? { new: '1', domain } : { new: '1' })
}

// The domain an address asks to fill in; anything that isn't a plain domain name is ignored.
export function prefilledDomain(query: URLSearchParams): string | undefined {
  const value = (query.get('domain') ?? '').trim().toLowerCase().replace(/\.$/, '')
  return HOST.test(value) ? value : undefined
}

// Opens the dialog that adds a domain to the panel, with the domain filled in when given.
export function addDomainHref(domain?: string): string {
  return hrefWithQuery(['dns'], domain ? { add: '1', domain } : { add: '1' })
}

// The sub-pages of Settings for administrators; members have one page with their accounts.
export type SettingsPageId = 'server' | 'services' | 'mail' | 'sites' | 'updates'

// The address of a Settings sub-page: the first one is Settings' own address.
export function settingsHref(page: SettingsPageId = 'server', query: Record<string, string> = {}): string {
  return hrefWithQuery(page === 'server' ? ['settings'] : ['settings', page], query)
}

// Opens Settings at E-mail; with name, also the dialog that names the mail server.
export function mailSettingsHref(options: { name?: boolean } = {}): string {
  return settingsHref('mail', { mail: options.name ? 'name' : '1' })
}

// Opens the dialog that connects an account at a DNS provider.
export function connectAccountHref(): string {
  return settingsHref('services', { connect: '1' })
}
