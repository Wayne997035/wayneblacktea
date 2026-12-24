import { useRef } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { apiFetch } from '../lib/api'
import { CONTEXT_MODES, VERBOSITY_LEVELS, type Persona } from '../types/api'

export const PERSONA_KEY = ['control', 'persona'] as const
const PATH = '/api/control/persona'

// [F1224-380] An answer that is not six usable fields is a failed read: the
// controls must never fill a gap with a value of their own.
function readPersona(body: unknown): Persona {
  const p = (body ?? {}) as Record<keyof Persona, unknown>
  const numbers = [p.directness, p.humor, p.initiative, p.challenge_level]
  if (
    !numbers.every((n) => Number.isFinite(n)) ||
    !(VERBOSITY_LEVELS as readonly unknown[]).includes(p.verbosity) ||
    !(CONTEXT_MODES as readonly unknown[]).includes(p.context_mode)
  ) {
    throw new Error('unreadable persona settings')
  }
  return body as Persona
}

// [F1224-382] One PUT at a time; its answer becomes the cached value.
export function usePersona() {
  const queryClient = useQueryClient()
  const query = useQuery<Persona>({
    queryKey: PERSONA_KEY,
    queryFn: async () => readPersona(await apiFetch<unknown>(PATH)),
    refetchOnMount: 'always',
  })

  // The ref blocks a second click before React has re-rendered.
  const inFlight = useRef(false)
  const mutation = useMutation<Persona, Error, Persona>({
    mutationFn: async (next) =>
      readPersona(await apiFetch<unknown>(PATH, { method: 'PUT', body: JSON.stringify(next) })),
    onSuccess: async (saved) => {
      // A read still on its way may carry the old value.
      await queryClient.cancelQueries({ queryKey: PERSONA_KEY })
      queryClient.setQueryData(PERSONA_KEY, saved)
    },
    onSettled: () => {
      inFlight.current = false
    },
  })

  const save = (next: Persona, onSaved?: () => void) => {
    if (inFlight.current) return
    inFlight.current = true
    mutation.mutate(next, { onSuccess: onSaved })
  }

  return { query, mutation, save }
}
