import { useCallback, useEffect } from 'react'
import { useQuery, useQueryClient } from '@tanstack/react-query'
import { apiFetch } from '../lib/api'
import type { TodayResponse } from '../types/api'

const TODAY_KEY = ['presence', 'today'] as const
// [F1224-487] A page left open catches up by itself; a hidden tab does not poll.
const TODAY_POLL_MS = 5 * 60_000

// [F1224-287] The summary must be current when the page is opened, whatever the
// app-wide stale time says.
export function useToday() {
  return useQuery<TodayResponse>({
    queryKey: TODAY_KEY,
    queryFn: () => apiFetch<TodayResponse>('/api/today'),
    refetchOnMount: 'always',
    refetchInterval: TODAY_POLL_MS,
  })
}

// [F1224-287] react-query only watches visibilitychange; switching back from
// another window fires `focus` alone. Use once per page.
export function useRefetchTodayOnFocus() {
  const queryClient = useQueryClient()
  useEffect(() => {
    const onFocus = () => {
      void queryClient.refetchQueries({ queryKey: TODAY_KEY }, { cancelRefetch: false })
    }
    window.addEventListener('focus', onFocus)
    return () => window.removeEventListener('focus', onFocus)
  }, [queryClient])
}

// [F1224-287] A run may have changed the data, so a request already on its way
// is too old: cancel it before asking again.
// [F1224-486] The promise settles once the new data has been read.
export function useRefreshToday() {
  const queryClient = useQueryClient()
  return useCallback(
    () =>
      queryClient
        .cancelQueries({ queryKey: TODAY_KEY })
        .then(() => queryClient.invalidateQueries({ queryKey: TODAY_KEY })),
    [queryClient],
  )
}
