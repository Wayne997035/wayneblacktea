/**
 * TASTE-DEFERRED: wording and styling are conservative defaults pending
 * the owner's review after launch.
 */
import { useLLMHealth } from '../../hooks/useLLMHealth'
import type { LLMProviderHealth } from '../../types/api'

function describeProvider(p: LLMProviderHealth): string {
  const base = `${p.provider}(${p.model})`
  return p.last_reason ? `${base} failing: ${p.last_reason}` : base
}

export function LLMHealthBanner() {
  const { data, isError } = useLLMHealth()

  // Error first: react-query keeps stale data after a failed refetch.
  if (isError) return null
  if (!data) return null
  // [F1203-59]
  if (data.status !== 'degraded' && data.status !== 'impaired') return null

  const failing = (data.providers ?? []).filter((p) => p.sustained).map(describeProvider).join('; ')
  const degraded = data.status === 'degraded'
  const text = degraded
    ? `LLM unavailable — ${failing}`
    : `LLM degraded — ${failing} (fallback in use)`

  return (
    <div
      role="status"
      aria-live="polite"
      className="px-4 py-2 text-sm"
      style={{
        color: degraded ? 'var(--color-error)' : 'var(--color-warning)',
        background: degraded ? 'var(--color-error-bg)' : 'var(--color-warning-bg)',
      }}
    >
      {text}
    </div>
  )
}
