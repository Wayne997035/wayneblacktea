import { useEffect } from 'react'
import { createBrowserRouter, RouterProvider } from 'react-router-dom'
import { routes } from './routes'
import { LoginPage } from './pages/LoginPage'
import { useAuthStore } from './stores/authStore'
import { apiFetch } from './lib/api'

const router = createBrowserRouter(routes)

export function App() {
  const status = useAuthStore((s) => s.status)
  const setStatus = useAuthStore((s) => s.setStatus)

  useEffect(() => {
    apiFetch('/api/context/today')
      .then(() => setStatus('authenticated'))
      .catch(() => setStatus('unauthenticated'))
  }, [setStatus])

  if (status === 'loading') {
    return (
      <div
        className="flex items-center justify-center min-h-screen"
        style={{ background: 'var(--color-bg-base)', color: 'var(--color-text-muted)' }}
      >
        <span className="text-sm">Loading…</span>
      </div>
    )
  }

  if (status === 'unauthenticated') {
    return <LoginPage />
  }

  return <RouterProvider router={router} />
}
