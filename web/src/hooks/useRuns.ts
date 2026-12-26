import { useInfiniteQuery } from '@tanstack/react-query'
import { apiFetch } from '../lib/api'
import type { RunsPageResponse } from '../types/api'

/**
 * [F1224-575] Runs, newest first, as the server filters and orders them. An
 * empty filter is everything, and an empty cursor is the first page.
 */
export function useRuns(filter: string) {
  return useInfiniteQuery({
    queryKey: ['runtime', 'runs', filter],
    queryFn: ({ pageParam }) => {
      const params = new URLSearchParams()
      if (filter) params.set('filter', filter)
      if (pageParam) params.set('cursor', pageParam)
      const query = params.toString()
      return apiFetch<RunsPageResponse>(`/api/runtime/runs${query ? `?${query}` : ''}`)
    },
    initialPageParam: '',
    getNextPageParam: (lastPage) => lastPage.next_cursor,
  })
}
