import { beforeEach, describe, expect, it, vi } from 'vitest'
import { render, screen } from '@testing-library/react'
import en from './i18n/en.json'

vi.mock('./lib/api', () => ({ apiFetch: vi.fn(() => Promise.resolve({})) }))

class IdleWebSocket {
  onopen = null
  onmessage = null
  onclose = null
  onerror = null
  readyState = 0
  send() {}
  close() {}
}

describe('App', () => {
  beforeEach(() => {
    vi.resetModules()
    vi.stubGlobal('WebSocket', IdleWebSocket)
    window.history.pushState({}, '', '/presence')
  })

  // [F1209-36]
  it('App routes /presence to ChatView when authenticated', async () => {
    // The router is built at module load from the current location, so import fresh
    // modules (App and the auth store it reads share the same fresh graph).
    const { useAuthStore } = await import('./stores/authStore')
    useAuthStore.setState({ status: 'authenticated' })
    const { App } = await import('./App')
    // Header uses react-query; main.tsx normally supplies the provider. Import it from
    // the same fresh graph so the context instance matches.
    const { QueryClient, QueryClientProvider } = await import('@tanstack/react-query')
    render(
      <QueryClientProvider client={new QueryClient()}>
        <App />
      </QueryClientProvider>,
    )
    expect(await screen.findByRole('button', { name: en.presence.send })).toBeInTheDocument()
  }, 20_000) // [F1213-23] dynamic imports exceeded the 5s default under machine load
})
