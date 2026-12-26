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
    queryFn: async ({ pageParam }) => {
      const params = new URLSearchParams()
      if (filter) params.set('filter', filter)
      if (pageParam) params.set('cursor', pageParam)
      const query = params.toString()
      const page = await apiFetch<RunsPageResponse>(`/api/runtime/runs${query ? `?${query}` : ''}`)
      // [F1224-576] An unreadable answer must not look like "nothing yet".
      if (!Array.isArray(page.runs)) throw new Error('runs is not a list')
      return page
    },
    initialPageParam: '',
    getNextPageParam: (lastPage) => lastPage.next_cursor,
    // [F1224-576] Every visit reads again; the app's defaults would not.
    staleTime: 0,
    refetchOnWindowFocus: true,
  })
}
