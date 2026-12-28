/**
 * TASTE-DEFERRED: wording and styling are conservative defaults pending
 * the owner's review after launch.
 */
import { useTranslation } from 'react-i18next'
import type { TFunction } from 'i18next'
import { useLLMHealth } from '../../hooks/useLLMHealth'
import type { LLMProviderHealth } from '../../types/api'

// [F1207-41]
function describeProvider(p: LLMProviderHealth, t: TFunction): string {
  return p.last_reason
    ? t('llmHealth.providerFailing', { provider: p.provider, model: p.model, reason: p.last_reason })
    : t('llmHealth.provider', { provider: p.provider, model: p.model })
}

export function LLMHealthBanner() {
  const { data, isError } = useLLMHealth()
  const { t } = useTranslation()

  // Error first: react-query keeps stale data after a failed refetch.
  if (isError) return null
  if (!data) return null
  // [F1203-59]
  if (data.status !== 'degraded' && data.status !== 'impaired') return null

  const failing = (data.providers ?? [])
    .filter((p) => p.sustained)
    .map((p) => describeProvider(p, t))
    .join(t('llmHealth.separator'))
  const degraded = data.status === 'degraded'
  // [F1207-41] [F1207-43] empty list shows the headline only, no dangling dash
  const text = degraded
    ? failing
      ? t('llmHealth.unavailableWith', { failing })
      : t('llmHealth.unavailable')
    : failing
      ? t('llmHealth.degradedWith', { failing })
      : t('llmHealth.degraded')
  // [F1207-42] all providers down -> assertive alert; impaired stays polite
  const roleProps = degraded
    ? ({ role: 'alert' } as const)
    : ({ role: 'status', 'aria-live': 'polite' } as const)

  return (
    <div
      {...roleProps}
      className="px-4 py-2 text-sm"
      style={{
        // [F1207-44] on-hold tokens exist in both themes
        color: degraded ? 'var(--color-error)' : 'var(--color-status-on-hold-text)',
        background: degraded ? 'var(--color-error-bg)' : 'var(--color-status-on-hold-bg)',
      }}
    >
      {text}
    </div>
  )
}
