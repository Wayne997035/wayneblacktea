import { useEffect } from 'react'
import { useTranslation } from 'react-i18next'
import { Link, useRouteError } from 'react-router-dom'

// [F1224-334] Shown in place of a page that threw. The error itself only goes to the console.
export function RouteErrorPage() {
  const { t } = useTranslation()
  const error = useRouteError()

  useEffect(() => {
    console.error('route error', error)
  }, [error])

  return (
    <div role="alert" className="p-6 max-w-[900px] mx-auto">
      <p className="text-body mb-4" style={{ color: 'var(--color-text-primary)' }}>
        {t('error.pageCrashed')}
      </p>
      <div className="flex items-center gap-4">
        <button
          type="button"
          onClick={() => window.location.reload()}
          className="rounded-md px-4 py-2 min-h-11 text-body-sm"
          style={{
            background: 'var(--color-accent-blue)',
            color: 'var(--color-bg-base)',
            border: 'none',
            cursor: 'pointer',
          }}
        >
          {t('error.reload')}
        </button>
        <Link
          to="/"
          className="inline-flex items-center min-h-11 text-body-sm"
          style={{ color: 'var(--color-accent-blue)' }}
        >
          {t('error.backHome')}
        </Link>
      </div>
    </div>
  )
}
