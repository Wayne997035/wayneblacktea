import { useEffect, useRef, useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { ApiError, apiFetch } from '../lib/api'
import type { OperatorAction } from '../components/runs/operatorText'
import type { OperatorsResponse, OperatorView } from '../types/api'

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

// [F1224-614] The server's code, or '' when there is none to read.
function errorCode(err: unknown): string {
  if (!(err instanceof ApiError)) return ''
  try {
    const { error } = JSON.parse(err.message.slice(err.message.indexOf('{'))) as { error?: unknown }
    return typeof error === 'string' ? error : ''
  } catch {
    return ''
  }
}

/** [F1224-612] One control at a time per operator; the answer replaces its row. */
export function useOperatorControls() {
  const queryClient = useQueryClient()
  // The ref blocks a second click before React has re-rendered; the state draws it.
  const inFlight = useRef(new Set<string>())
  const [sending, setSending] = useState<ReadonlySet<string>>(new Set())
  // [F1224-614] By operator key; the next control of any card clears them.
  const [errors, setErrors] = useState<Readonly<Record<string, string>>>({})

  const control = useMutation({
    mutationFn: ({ key, action }: { key: string; action: OperatorAction }) =>
      apiFetch<OperatorView>(`/api/operators/${encodeURIComponent(key)}/${action}`, { method: 'POST' }),
    onSuccess: (view) =>
      queryClient.setQueryData<OperatorsResponse>(
        OPERATORS_KEY,
        (old) => old && { ...old, operators: old.operators.map((o) => (o.key === view.key ? view : o)) },
      ),
    onSettled: () => void queryClient.invalidateQueries({ queryKey: OPERATORS_KEY }),
  })

  const send = async (key: string, action: OperatorAction) => {
    if (inFlight.current.has(key)) return
    inFlight.current.add(key)
    setSending(new Set(inFlight.current))
    setErrors({})
    try {
      await control.mutateAsync({ key, action })
    } catch (err) {
      setErrors((old) => ({ ...old, [key]: errorCode(err) }))
    }
    inFlight.current.delete(key)
    setSending(new Set(inFlight.current))
  }

  return { sending, errors, send }
}
