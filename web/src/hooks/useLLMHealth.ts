import { useQuery } from '@tanstack/react-query'
import { apiFetchAllowStatus } from '../lib/api'
import type { LLMHealth } from '../types/api'

export function useLLMHealth() {
  return useQuery<LLMHealth>({
    queryKey: ['health', 'llm'],
    // [F1203-59] 503 (degraded) still carries the verdict body
    queryFn: () => apiFetchAllowStatus<LLMHealth>('/api/health/llm', [503]),
    refetchInterval: 60_000,
    retry: 1,
  })
}
