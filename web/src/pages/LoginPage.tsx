import { useState } from 'react'
import { useTranslation } from 'react-i18next'
import { ApiError, loginWithKey } from '../lib/api'
import { useAuthStore } from '../stores/authStore'

// [F1224-282] A request that got no HTTP response is the server's problem, not the key's.
function errorKey(err: unknown): string {
  const status = err instanceof ApiError ? err.status : 0
  if (status === 401) return 'auth.wrongKey'
  if (status === 429) return 'auth.tooMany'
  return 'auth.serverUnavailable'
}

export function LoginPage() {
  const [key, setKey] = useState('')
  const [error, setError] = useState<string | null>(null)
  const [loading, setLoading] = useState(false)
  const setStatus = useAuthStore((s) => s.setStatus)
  const { t } = useTranslation()

  async function handleSubmit(e: React.FormEvent) {
    e.preventDefault()
    setError(null)
    setLoading(true)
    try {
      await loginWithKey(key)
      setKey('')
      setStatus('authenticated')
    } catch (err: unknown) {
      setError(errorKey(err))
    } finally {
      setLoading(false)
    }
  }

  return (
    <div
      className="flex items-center justify-center min-h-screen"
      style={{ background: 'var(--color-bg-base)' }}
    >
      <div
        className="w-full max-w-sm p-8 rounded-xl"
        style={{
          background: 'var(--color-bg-card)',
          border: '1px solid var(--color-border)',
        }}
      >
        <h1
          className="text-xl font-semibold mb-6 text-center"
          style={{ color: 'var(--color-text-primary)' }}
        >
          wayneblacktea
        </h1>
        <form onSubmit={handleSubmit} className="flex flex-col gap-4">
          <input
            type="password"
            placeholder={t('auth.keyPlaceholder')}
            aria-label={t('auth.keyPlaceholder')}
            value={key}
            onChange={(e) => setKey(e.target.value)}
            autoComplete="current-password"
            required
            className="w-full min-h-11 sm:min-h-0 px-4 py-2 rounded-lg text-sm outline-none"
            style={{
              background: 'var(--color-bg-input)',
              border: '1px solid var(--color-border)',
              color: 'var(--color-text-primary)',
            }}
            onFocus={(e) => {
              e.currentTarget.style.borderColor = 'var(--color-border-focus)'
            }}
            onBlur={(e) => {
              e.currentTarget.style.borderColor = 'var(--color-border)'
            }}
          />
          {error && (
            <p role="alert" className="text-sm" style={{ color: 'var(--color-error)' }}>
              {t(error)}
            </p>
          )}
          <button
            type="submit"
            disabled={loading || key.length === 0}
            className="w-full min-h-11 sm:min-h-0 py-2 rounded-lg text-sm font-medium transition-opacity disabled:opacity-50"
            style={{
              background: 'var(--color-accent-blue)',
              color: 'var(--color-bg-base)', // [F0925-25]
            }}
          >
            {t(loading ? 'auth.signingIn' : 'auth.signIn')}
          </button>
        </form>
      </div>
    </div>
  )
}
