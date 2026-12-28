import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { fireEvent, render, screen } from '@testing-library/react'
import i18next from 'i18next'
import en from './i18n/en.json'
import zhTW from './i18n/zh-TW.json'

class IdleWebSocket {
  onopen = null
  onmessage = null
  onclose = null
  onerror = null
  readyState = 0
  send() {}
  close() {}
}

// Every request answers with the current status; 'reject' is a network failure.
let answer: number | 'reject' = 200

function fakeFetch(): Promise<Response> {
  if (answer === 'reject') return Promise.reject(new TypeError('Failed to fetch'))
  return Promise.resolve(new Response(answer === 200 ? '{}' : 'boom', { status: answer }))
}

async function renderApp() {
  // The router is built at module load from the current location, so import fresh
  // modules (App and the auth store it reads share the same fresh graph).
  vi.resetModules()
  const { App } = await import('./App')
  // Header uses react-query; main.tsx normally supplies the provider. Import it from
  // the same fresh graph so the context instance matches.
  const { QueryClient, QueryClientProvider } = await import('@tanstack/react-query')
  return render(
    <QueryClientProvider client={new QueryClient()}>
      <App />
    </QueryClientProvider>,
  )
}

const retryButton = (name = en.common.retry) => screen.findByRole('button', { name })
const loginField = () => screen.queryByPlaceholderText('Enter API key')
const sendButton = () => screen.findByRole('button', { name: en.presence.send })

describe('App', () => {
  beforeEach(() => {
    answer = 200
    vi.stubGlobal('WebSocket', IdleWebSocket)
    vi.stubGlobal('fetch', vi.fn(fakeFetch))
    window.history.pushState({}, '', '/presence')
  })

  afterEach(async () => {
    vi.unstubAllGlobals()
    await i18next.changeLanguage('en')
  })

  // [F1209-36]
  it('App routes /presence to ChatView when authenticated', async () => {
    await renderApp()
    expect(await sendButton()).toBeInTheDocument()
  }, 20_000) // [F1213-23] dynamic imports exceeded the 5s default under machine load

  // [F1224-281]
  it('shows retry when the server is unreachable', async () => {
    answer = 503
    const first = await renderApp()
    const retry = await retryButton()
    expect(screen.getByText(en.auth.unreachable)).toBeInTheDocument()
    expect(loginField()).toBeNull()

    answer = 200
    fireEvent.click(retry)
    expect(await sendButton()).toBeInTheDocument()
    first.unmount()

    answer = 401
    await renderApp()
    expect(await screen.findByPlaceholderText('Enter API key')).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: en.common.retry })).toBeNull()
  }, 20_000)

  // [F1224-281]
  it('treats a request with no HTTP response as a server it cannot reach', async () => {
    answer = 'reject'
    await renderApp()
    expect(await retryButton()).toBeInTheDocument()
    expect(loginField()).toBeNull()
  }, 20_000)

  // [F1224-281]
  it('translates the connection failure screen', async () => {
    await i18next.changeLanguage('zh-TW')
    answer = 503
    await renderApp()
    expect(await retryButton(zhTW.common.retry)).toBeInTheDocument()
    expect(screen.getByText(zhTW.auth.unreachable)).toBeInTheDocument()
  }, 20_000)
})
