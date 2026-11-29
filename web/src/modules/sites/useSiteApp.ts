import { isNotFound } from '../../shared/api/index.ts'
import { useQuery } from '../../shared/query/index.ts'
import { getSiteApp } from './app.ts'

/** How often the state of an app is read again while its page is open. */
export const REFRESH_MS = 5000

/**
 * Reads the site's app again and again while the page is open. data is
 * null while the site isn't one (or no longer is).
 */
export function useSiteApp(site: string, { enabled = true, poll = true }: { enabled?: boolean; poll?: boolean } = {}) {
  return useQuery({
    queryKey: ['sites', site, 'app'],
    queryFn: async ({ signal }) => {
      try {
        return await getSiteApp(site, signal)
      } catch (error) {
        // Not an app (or no longer): nothing to show.
        if (isNotFound(error)) return null
        throw error
      }
    },
    enabled,
    // Read again while the page is visible. Other errors keep what is shown.
    refetchInterval: poll ? REFRESH_MS : false,
  })
}
