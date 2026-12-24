import { useCallback, useEffect } from 'react'
import { useTranslation } from 'react-i18next'
import { createBrowserRouter, RouterProvider } from 'react-router-dom'
import { routes } from './routes'
import { LoginPage } from './pages/LoginPage'
import { useAuthStore } from './stores/authStore'
import { ApiError, apiFetch } from './lib/api'

const router = createBrowserRouter(routes)

export function App() {
  const status = useAuthStore((s) => s.status)
  const setStatus = useAuthStore((s) => s.setStatus)

  const { t } = useTranslation()

  // [F1224-281] Only a 401 means "signed out". Any other failure, including no
  // HTTP response at all, means we could not ask.
  const probe = useCallback(() => {
    apiFetch('/api/context/today')
      .then(() => setStatus('authenticated'))
      .catch((err: unknown) =>
        setStatus(err instanceof ApiError && err.status === 401 ? 'unauthenticated' : 'unreachable'),
      )
  }, [setStatus])

  useEffect(() => {
    probe()
  }, [probe])

  const retry = () => {
    setStatus('loading')
    probe()
  }

  if (status === 'loading') {
    return (
      <div
        className="flex items-center justify-center min-h-screen"
        style={{ background: 'var(--color-bg-base)', color: 'var(--color-text-muted)' }}
      >
        <span className="text-sm">{t('common.loading')}</span>
      </div>
    )
  }

  if (status === 'unauthenticated') {
    return <LoginPage />
  }

  if (status === 'unreachable') {
    return (
      <div
        className="flex flex-col items-center justify-center gap-4 min-h-screen px-4 text-center"
        style={{ background: 'var(--color-bg-base)', color: 'var(--color-text-primary)' }}
      >
        <p role="alert" className="text-sm">
          {t('auth.unreachable')}
        </p>
        <button
          type="button"
          onClick={retry}
          className="rounded-lg px-6 min-h-11 text-sm font-medium"
          style={{ background: 'var(--color-accent-blue)', color: 'var(--color-bg-base)' }}
        >
          {t('common.retry')}
        </button>
      </div>
    )
  }

  return <RouterProvider router={router} />
}
