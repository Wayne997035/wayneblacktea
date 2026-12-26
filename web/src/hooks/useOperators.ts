import { useEffect, useRef } from 'react'
import { useQuery, useQueryClient } from '@tanstack/react-query'
import { apiFetch } from '../lib/api'
import type { OperatorsResponse } from '../types/api'

const OPERATORS_KEY = ['operators'] as const

// What a finished run may have changed.
const AFTER_RUN_KEYS = [
  ['runtime', 'runs'],
  ['proposals', 'pending'],
  ['proposals', 'all'],
]

/** [F1224-610] The operators, read every 3 seconds while one of them runs. */
export function useOperators() {
  const queryClient = useQueryClient()
  const query = useQuery({
    queryKey: OPERATORS_KEY,
    queryFn: async () => {
      const body = await apiFetch<OperatorsResponse>('/api/operators')
      if (!Array.isArray(body?.operators)) throw new Error('operators is not a list')
      return body
    },
    staleTime: 0,
    refetchOnWindowFocus: true,
    refetchInterval: (q) => (q.state.data?.operators.some((o) => o.status === 'running') ? 3000 : false),
  })

  // [F1224-610] A run that ended since the last read leaves other pages out of date.
  const running = useRef<string[]>([])
  const operators = query.data?.operators
  useEffect(() => {
    if (!operators) return
    const now = operators.filter((o) => o.status === 'running').map((o) => o.key)
    if (running.current.some((key) => !now.includes(key))) {
      for (const queryKey of AFTER_RUN_KEYS) void queryClient.invalidateQueries({ queryKey })
    }
    running.current = now
  }, [operators, queryClient])

  return query
}
