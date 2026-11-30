import { useSearchParams } from '../../shared/routing/index.ts'
import type { ModuleProps } from '../types.ts'
import { SiteDetail } from './SiteDetail.tsx'
import { SitesList } from './SitesList.tsx'
import { TemplatesView } from './TemplatesView.tsx'

export function SitesPage({ segments }: ModuleProps) {
  // #/sites/<name>/<tab>: the tab is part of the address, so links and Back work.
  const [name, tab] = segments
  // #/sites?templates=1 lists the app templates, ?templates=<id> sets one up.
  const template = useSearchParams().get('templates')
  if (name) return <SiteDetail key={name} name={name} tab={tab} />
  if (template !== null) return <TemplatesView key={template} id={template} />
  return <SitesList />
}
