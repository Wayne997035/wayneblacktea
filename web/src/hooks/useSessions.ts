import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { ApiError, apiFetch } from '../lib/api'
import { useAuthStore } from '../stores/authStore'
import type { WebSession } from '../types/api'
import { removeSessionPointer } from '../presence/sessionPointer'

const SESSIONS_KEY = ['auth', 'sessions'] as const

// [F1224-283] Signed-in devices.
export function useSessions() {
  return useQuery<WebSession[]>({
    queryKey: SESSIONS_KEY,
    queryFn: () => apiFetch<WebSession[]>('/api/sessions'),
    staleTime: 0,
    // Defence: a null list must never reach .map.
    select: (data) => data ?? [],
  })
}

export function useRevokeSession() {
  const queryClient = useQueryClient()
  return useMutation<void, Error, string>({
    mutationFn: async (id) => {
      try {
        await apiFetch<void>(`/api/sessions/${encodeURIComponent(id)}`, { method: 'DELETE' })
      } catch (err: unknown) {
        // Already removed elsewhere: the wanted outcome, so only refresh the list.
        if (err instanceof ApiError && err.status === 404) return
        throw err
      }
    },
    onSuccess: () => queryClient.invalidateQueries({ queryKey: SESSIONS_KEY }),
  })
}

export function useSignOut() {
  const setStatus = useAuthStore((s) => s.setStatus)
  const queryClient = useQueryClient()
  return useMutation<void, Error, void>({
    mutationFn: () => apiFetch<void>('/api/session', { method: 'DELETE' }),
    onSuccess: () => {
      setStatus('unauthenticated')
      // [F1224-414] signing out clears what this browser kept locally
      removeSessionPointer()
      // [F1224-288] The next sign-in in this tab must not start from the old data.
      queryClient.clear()
    },
  })
}
