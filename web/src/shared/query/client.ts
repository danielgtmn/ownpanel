import { QueryClient, type Query } from '@tanstack/react-query'
import { onDataChange } from '../api/index.ts'
import { getSessionState, subscribeSession } from '../session/store.ts'
import { createMutationCache } from './failures.ts'

declare module '@tanstack/react-query' {
  interface Register {
    queryMeta: {
      // false for data that is slow or costly to look at and can't change by a change in the panel
      // (the backups stored at a target): it is left out of the refresh after every change.
      refreshAfterChanges?: boolean
      // true for data looked up outside the panel (DNS answers, a provider's records): it loads again
      // after a change, but the change doesn't wait for it, so buttons and dialogs don't hang on it.
      slow?: boolean
    }
  }
}

const refreshable = (query: Query) => query.meta?.refreshAfterChanges !== false

// Marks all data as outdated after a change: what is on screen loads again, everything else when it is
// shown next. Resolves once what is on screen has loaded, except slow lookups, so code that runs after
// a change sees the fresh data. A load that is already running is joined, not started again.
async function refreshAfterChange(client: QueryClient): Promise<void> {
  void client.invalidateQueries({ predicate: refreshable }, { cancelRefetch: false })
  await client.refetchQueries(
    { type: 'active', predicate: (query) => refreshable(query) && query.meta?.slow !== true },
    { cancelRefetch: false },
  )
}

// Defaults for every query of the panel. The server is close by and the lists are small, so data is
// fetched again whenever a page that shows it opens (cached data is shown meanwhile) and after every
// change. Failures are shown at once with a retry action instead of being retried quietly.
export function createQueryClient(): QueryClient {
  const client: QueryClient = new QueryClient({
    // Every change (useMutation) counts as done once the data on screen is fresh again, also after a
    // failure; failed changes that ask for it (meta.errorToast) show a toast.
    mutationCache: createMutationCache(() => refreshAfterChange(client)),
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
  return client
}

export const queryClient = createQueryClient()

// Every request that changed something marks all data as outdated at once, also outside a mutation
// (the session's own requests). A load still running from before the change starts again, so the
// refresh after a mutation joins one that sees the change.
onDataChange(() => {
  void queryClient.invalidateQueries({ predicate: refreshable })
})

// Signing out (or a session that ended) forgets all loaded data, so whoever signs in next on this page
// never sees the previous person's lists, not even while their own load.
subscribeSession(() => {
  if (getSessionState().status !== 'signedIn') queryClient.clear()
})
