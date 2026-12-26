import { useTranslation } from 'react-i18next'

interface LoadFailedProps {
  onRetry: () => void;
}

// [F1224-760] A read that failed says so and can be tried again; it is never shown as "nothing there".
export function LoadFailed({ onRetry }: LoadFailedProps) {
  const { t } = useTranslation()
  return (
    <div
      role="alert"
      className="rounded-md p-3 text-body-sm flex items-center justify-between gap-3"
      style={{
        background: 'var(--color-error-bg)',
        border: '1px solid var(--color-error)',
        color: 'var(--color-error)',
      }}
    >
      <span>{t('error.loadFailed')}</span>
      {/* [F1224-764] 44 px tall at every width */}
      <button
        type="button"
        onClick={() => onRetry()}
        className="min-h-11 shrink-0 rounded-md px-4 text-body-sm transition-opacity hover:opacity-80"
        style={{
          background: 'transparent',
          border: '1px solid var(--color-error)',
          color: 'var(--color-error)',
          cursor: 'pointer',
        }}
      >
        {t('common.retry')}
      </button>
    </div>
  )
}
