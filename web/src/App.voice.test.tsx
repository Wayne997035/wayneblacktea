import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { act, fireEvent, render, screen } from '@testing-library/react'
import { FakeWebSocket } from './presence/fakeWebSocket'
import { installFakeVoiceBrowser, type FakeVoiceBrowser } from './voice/fakeVoiceBrowser'
import en from './i18n/en.json'

let browser: FakeVoiceBrowser

const emptyBlock = { items: [], total: 0, truncated: false }
const json = (body: unknown, status = 200) => Promise.resolve(new Response(JSON.stringify(body), { status }))

function fakeFetch(input: RequestInfo | URL): Promise<Response> {
  const path = String(input)
  if (path.startsWith('/api/voice/transcriptions')) return json({}, 401)
  if (path === '/api/voice') return json({ enabled: true })
  if (path === '/api/presence/sessions') return json({ id: 'sess-1' })
  if (path === '/api/runtime/actions') return json({ actions: [] })
  if (path === '/api/today')
    return json({
      generated_at: '2026-12-24T06:00:00Z',
      version: { version: 'v1', commit: 'c', build_date: 'd' },
      doing: emptyBlock,
      waiting: emptyBlock,
      done_today: emptyBlock,
    })
  return json({})
}

const transcriptions = () =>
  vi.mocked(fetch).mock.calls.filter(([input]) => String(input).startsWith('/api/voice/transcriptions'))
const tick = (ms = 0) => act(() => vi.advanceTimersByTimeAsync(ms))
async function sound(level: number, ms: number) {
  browser.level = level
  await tick(ms)
}

beforeEach(() => {
  FakeWebSocket.reset()
  localStorage.clear()
  browser = installFakeVoiceBrowser()
  vi.stubGlobal('WebSocket', FakeWebSocket)
  vi.stubGlobal('fetch', vi.fn(fakeFetch))
  window.history.pushState({}, '', '/presence')
})

afterEach(() => {
  vi.useRealTimers()
  vi.unstubAllGlobals()
  browser.restore()
})

describe('App voice', () => {
  // [F1224-519]
  it('a 401 from the transcription ends on the login page with the microphone off', async () => {
    // The router is built at module load from the current location (see App.test.tsx).
    vi.resetModules()
    const { App } = await import('./App')
    const { QueryClient, QueryClientProvider } = await import('@tanstack/react-query')
    vi.useFakeTimers()
    render(
      <QueryClientProvider client={new QueryClient()}>
        <App />
      </QueryClientProvider>,
    )
    // lazy routes load in real time
    await vi.waitFor(async () => {
      await tick(100)
      expect(FakeWebSocket.instances).toHaveLength(1)
    })
    act(() => FakeWebSocket.instances[0].open())
    fireEvent.click(screen.getByRole('button', { name: en.voice.start }))
    await tick()
    expect(screen.getByText(en.voice.listening)).toBeInTheDocument()
    expect(browser.tracks[0].readyState).toBe('live')

    await sound(0.5, 1000)
    await sound(0, 1600)
    expect(transcriptions()).toHaveLength(1)
    expect(screen.getByPlaceholderText('Enter API key')).toBeInTheDocument()
    expect(screen.queryByRole('textbox', { name: en.presence.placeholder })).toBeNull()
    expect(browser.tracks[0].stopCalls).toBeGreaterThan(0)
    expect(screen.queryByText(en.voice.listening)).toBeNull()

    await sound(0.5, 5000)
    await sound(0, 1600)
    expect(transcriptions()).toHaveLength(1)
  }, 20_000) // dynamic imports are slow on a loaded machine
})
