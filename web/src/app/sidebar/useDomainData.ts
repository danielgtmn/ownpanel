import { useMemo } from 'react'
import { buildFamilies, type DomainSources, type Family, type PointStates } from '../../shared/families/index.ts'
import { useQuery } from '../../shared/query/index.ts'
import { loadPointStates, loadSources } from './data.ts'

export type DomainData =
  | { status: 'loading' }
  | { status: 'error'; retry: () => void }
  | { status: 'ready'; sources: DomainSources; families: Family[]; states: PointStates }

export const domainSourcesKey = ['domain-sources'] as const

const noStates: PointStates = {}

// The sidebar's data. It loads again after every change (see shared/query) and when the tab is shown
// again, since something may have changed elsewhere in the meantime.
export function useDomainData(): DomainData {
  // Slow: the zones come from the DNS providers, and the sidebar is always there, so changes don't wait for it.
  const sourcesQuery = useQuery({
    queryKey: domainSourcesKey,
    queryFn: loadSources,
    refetchOnWindowFocus: true,
    meta: { slow: true },
  })
  const sources = sourcesQuery.data
  // The dots depend only on which domains are looked up, so the key holds just those.
  const looked = useMemo(
    () =>
      sources
        ? [
            ...sources.sites.filter((site) => site.domains.length > 0).map((site) => `${site.name}:${site.domains.join(',')}`),
            ...sources.redirects.map((redirect) => redirect.source),
          ]
        : [],
    [sources],
  )
  const statesQuery = useQuery({
    queryKey: [...domainSourcesKey, 'point-states', looked],
    queryFn: () => loadPointStates(sources!),
    enabled: sources !== undefined,
    // Keep the dots of the last check while the next one runs.
    placeholderData: (previous) => previous,
    // Looked up in DNS: a change doesn't wait for it.
    meta: { slow: true },
  })

  const families = useMemo(() => (sources ? buildFamilies(sources) : []), [sources])
  if (sources) return { status: 'ready', sources, families, states: statesQuery.data ?? noStates }
  if (sourcesQuery.isError) return { status: 'error', retry: () => void sourcesQuery.refetch() }
  return { status: 'loading' }
}
