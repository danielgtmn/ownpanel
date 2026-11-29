import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import type { ReactNode } from 'react'

// A client for one test: nothing is retried or kept between tests. Fill in answers with
// `client.setQueryData(key, data)` before rendering to show a component in its loaded state.
export function createTestQueryClient(): QueryClient {
  return new QueryClient({
    defaultOptions: {
      queries: { retry: false, gcTime: Infinity, staleTime: Infinity },
      mutations: { retry: false },
    },
  })
}

export function withQuery(children: ReactNode, client: QueryClient = createTestQueryClient()) {
  return <QueryClientProvider client={client}>{children}</QueryClientProvider>
}
