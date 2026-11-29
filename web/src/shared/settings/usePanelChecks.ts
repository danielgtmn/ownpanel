import { useQuery } from '../query/index.ts'
import { getPanelChecks } from './api.ts'
import { checksSettled } from './rules.ts'
import { settingsKey } from './queries.ts'

export const CHECK_INTERVAL = 5000

/** `getPanelChecks()`: whether the panel's domain (and the one for previews) points here and has a certificate. */
export const panelChecksKey = [...settingsKey, 'checks'] as const

// `about` names what the checks are looked at for; when it changes they start over (shown as "checking").
export function panelChecksQuery(...about: string[]) {
  return {
    queryKey: [...panelChecksKey, ...about],
    queryFn: ({ signal }: { signal: AbortSignal }) => getPanelChecks(signal),
    // Looks up DNS answers and certificates outside the panel: changes don't wait for it.
    meta: { slow: true },
  }
}

// Checks again every few seconds while `domain` is set, until the domain points here and the certificate is
// there; failed checks are tried again too. New addresses or a new domain start over.
export function usePanelChecks(domain: string, ips: string[]) {
  return useQuery({
    ...panelChecksQuery(domain, ips.join(',')),
    enabled: domain !== '',
    refetchInterval: (query) =>
      query.state.status === 'success' && query.state.data && checksSettled(query.state.data) ? false : CHECK_INTERVAL,
  })
}
