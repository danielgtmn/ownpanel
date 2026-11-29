// Data loading for the pages: import from here, never from '@tanstack/react-query' directly in a module,
// so the defaults (no quiet retries, refresh after every change) apply everywhere.
export {
  QueryClientProvider,
  keepPreviousData,
  useMutation,
  useQueries,
  useQuery,
  useQueryClient,
  type QueryKey,
  type UseQueryResult,
} from '@tanstack/react-query'
export { createQueryClient, queryClient } from './client.ts'
export { wentThrough } from './failures.ts'
