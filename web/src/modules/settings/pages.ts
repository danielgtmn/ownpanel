import type { SettingsPageId } from '../../shared/routing/index.ts'

export const settingsPages: { id: SettingsPageId; label: string }[] = [
  { id: 'server', label: 'Server and addresses' },
  { id: 'services', label: 'Connected services' },
  { id: 'mail', label: 'E-mail' },
  { id: 'sites', label: 'Sites' },
  { id: 'updates', label: 'Updates' },
]

export function selectedSettingsPage(segment: string | undefined): SettingsPageId | undefined {
  if (segment === undefined) return 'server'
  return settingsPages.find((page) => page.id === segment)?.id
}

// Links made before Settings had sub-pages (and GitHub sending people back) carry only a query: it says which page.
export function pageForQuery(query: URLSearchParams): SettingsPageId | undefined {
  if (query.has('mail')) return 'mail'
  if (query.has('connect') || query.has('github')) return 'services'
  return undefined
}
