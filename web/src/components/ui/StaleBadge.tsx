// [F1224-341] Interface text comes from the locale files.
import { useTranslation } from 'react-i18next'

interface StaleBadgeProps {
  stale: boolean
}

/**
 * StaleBadge renders an orange pill "Stale — reconcile needed" only when
 * stale_badge is true (backend constant: reconcile_dashboard not called
 * within the last 24h, or never called).
 */
export function StaleBadge({ stale }: StaleBadgeProps) {
  const { t } = useTranslation()
  if (!stale) return null

  return (
    <span
      className="inline-flex items-center rounded-full px-2 py-0.5 text-caption font-medium"
      style={{
        background: 'var(--color-warning-bg)', // [F0925-25]
        color: 'var(--color-warning)',
        border: '1px solid var(--color-warning)',
      }}
      aria-label={t('dashboard.stale.label')}
    >
      {t('dashboard.stale.badge')}
    </span>
  )
}
