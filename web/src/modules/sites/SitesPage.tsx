import type { ModuleProps } from '../types.ts'
import { SiteDetail } from './SiteDetail.tsx'
import { SitesList } from './SitesList.tsx'

export function SitesPage({ segments }: ModuleProps) {
  // #/sites/<name>/<tab>: the tab is part of the address, so links and Back work.
  const [name, tab] = segments
  return name ? <SiteDetail key={name} name={name} tab={tab} /> : <SitesList />
}
