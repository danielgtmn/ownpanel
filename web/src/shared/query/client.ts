import { QueryClient } from '@tanstack/react-query'
import { onDataChange } from '../api/index.ts'

// Defaults for every query of the panel. The server is close by and the lists are small, so data is
// fetched again whenever a page that shows it opens (cached data is shown meanwhile) and after every
// change. Failures are shown at once with a retry action instead of being retried quietly.
export function createQueryClient(): QueryClient {
  return new QueryClient({
    defaultOptions: {
      queries: {
        staleTime: 0,
        retry: false,
        refetchOnWindowFocus: false,
      },
      mutations: { retry: false },
    },
  })
}

export const queryClient = createQueryClient()

// Every request that changed something marks all data as outdated: what is on screen loads again,
// everything else when it is shown next. Code that needs the fresh data before going on awaits
// `refetch()` of its query (or `queryClient.invalidateQueries`) itself.
onDataChange(() => {
  void queryClient.invalidateQueries()
})
