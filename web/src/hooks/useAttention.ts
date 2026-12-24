import { useRef } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { apiFetch } from '../lib/api'
import { useRefreshToday } from './useToday'
import type { AttentionMute } from '../types/api'

// [F1224-485] The kinds of reminder this page can word, in the server's order.
export const NOTICE_KINDS = ['setup', 'due', 'job_failed', 'proposals_waiting', 'tasks_stale'] as const
export type NoticeKind = (typeof NOTICE_KINDS)[number]

export type MuteMode = 'ack' | 'tomorrow' | 'forever'

const MUTES_KEY = ['attention', 'mutes'] as const
const PATH = '/api/attention/mutes'

interface MuteRequest {
  path: string
  init: RequestInit
}

// [F1224-488] Anything but a list is a failed read, never "nothing is muted".
export function useMutes() {
  return useQuery<AttentionMute[]>({
    queryKey: MUTES_KEY,
    queryFn: async () => {
      const body = await apiFetch<{ mutes?: unknown } | null>(PATH)
      if (!Array.isArray(body?.mutes)) throw new Error('unreadable mute list')
      return body.mutes as AttentionMute[]
    },
    refetchOnMount: 'always',
  })
}

// [F1224-486] One POST or DELETE at a time. It stays busy until what it changed
// has been read again: a second button pressed on the old line in between would
// mute more than the user meant.
export function useMuteActions() {
  const queryClient = useQueryClient()
  const refreshToday = useRefreshToday()
  // The ref blocks a second click before React has re-rendered.
  const inFlight = useRef(false)
  const mutation = useMutation<void, Error, MuteRequest>({
    mutationFn: ({ path, init }) => apiFetch<void>(path, init),
    onSuccess: () => Promise.all([refreshToday(), queryClient.invalidateQueries({ queryKey: MUTES_KEY })]),
    onSettled: () => {
      inFlight.current = false
    },
  })

  const run = (request: MuteRequest) => {
    if (inFlight.current) return
    inFlight.current = true
    mutation.mutate(request)
  }

  return {
    busy: mutation.isPending,
    failed: mutation.isError,
    put: (key: string, mode: MuteMode) => run({ path: PATH, init: { method: 'POST', body: JSON.stringify({ key, mode }) } }),
    remove: (key: string) => run({ path: `${PATH}/${encodeURIComponent(key)}`, init: { method: 'DELETE' } }),
  }
}
