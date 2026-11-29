import { QueryClient } from '@tanstack/react-query'
import { onDataChange } from '../api/index.ts'
import { getSessionState, subscribeSession } from '../session/store.ts'
import { createMutationCache } from './failures.ts'

// Defaults for every query of the panel. The server is close by and the lists are small, so data is
// fetched again whenever a page that shows it opens (cached data is shown meanwhile) and after every
// change. Failures are shown at once with a retry action instead of being retried quietly.
export function createQueryClient(): QueryClient {
  return new QueryClient({
    // Failed changes that ask for it (meta.errorToast) show a toast.
    mutationCache: createMutationCache(),
    defaultOptions: {
      queries: {
        staleTime: 0,
        retry: false,
        refetchOnWindowFocus: false,
      },
      // A finished change isn't kept: its variables and answer can hold passwords, codes or new
      // secrets, and nothing reads old changes back.
      mutations: { retry: false, gcTime: 0 },
    },
  })
}

export const queryClient = createQueryClient()

declare module '@tanstack/react-query' {
  interface Register {
    queryMeta: {
      // false for data that is slow or costly to look at and can't change by a change in the panel
      // (the backups stored at a target): it is left out of the refresh after every change.
      refreshAfterChanges?: boolean
    }
  }
}

// Every request that changed something marks all data as outdated: what is on screen loads again,
// everything else when it is shown next. Code that needs the fresh data before going on awaits
// `refetch()` of its query (or `queryClient.invalidateQueries`) itself.
onDataChange(() => {
  void queryClient.invalidateQueries({ predicate: (query) => query.meta?.refreshAfterChanges !== false })
})

// Signing out (or a session that ended) forgets all loaded data, so whoever signs in next on this page
// never sees the previous person's lists, not even while their own load.
subscribeSession(() => {
  if (getSessionState().status !== 'signedIn') queryClient.clear()
})
