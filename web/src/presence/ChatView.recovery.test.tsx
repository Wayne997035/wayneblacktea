import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { act, render, renderHook } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter } from 'react-router-dom'
import type { ReactNode } from 'react'
import { ChatView } from './ChatView'
import type { WebSocketCtor } from './useControlChannel'
import { FakeWebSocket } from './fakeWebSocket'
import { useSignOut } from '../hooks/useSessions'

vi.mock('../lib/api', async () => ({
  ...(await vi.importActual<typeof import('../lib/api')>('../lib/api')),
  apiFetch: vi.fn(),
}))
import { ApiError, apiFetch } from '../lib/api'

const ctor = FakeWebSocket as unknown as WebSocketCtor
const KEY = 'wbt.presence.session'
const STORED = '11111111-2222-4333-8444-555555555555'
const OTHER = '99999999-2222-4333-8444-555555555555'

/** What POST /api/presence/sessions answers. */
let session: () => Promise<unknown>
const emptyBlock = { items: [], total: 0, truncated: false }

const tick = (ms = 0) => act(() => vi.advanceTimersByTimeAsync(ms))
const lastSocket = () => FakeWebSocket.instances[FakeWebSocket.instances.length - 1]
const posts = () =>
  vi
    .mocked(apiFetch)
    .mock.calls.filter(([path]) => path === '/api/presence/sessions')
    .map(([, init]) => JSON.parse(String(init?.body)) as { resume_id?: string })

function wrapper({ children }: { children: ReactNode }) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: 30_000 } } })
  return (
    <QueryClientProvider client={client}>
      <MemoryRouter>{children}</MemoryRouter>
    </QueryClientProvider>
  )
}

async function setup() {
  const view = render(<ChatView webSocketCtor={ctor} />, { wrapper })
  await tick()
  if (FakeWebSocket.instances.length > 0) act(() => lastSocket().open())
  return view
}

let seq = 0
function frame(type: string, payload: Record<string, unknown>) {
  act(() => lastSocket().emit({ type, seq: ++seq, payload }))
}

beforeEach(() => {
  vi.useFakeTimers()
  localStorage.clear()
  FakeWebSocket.reset()
  seq = 0
  session = () => Promise.resolve({ id: STORED, resumed: false })
  vi.mocked(apiFetch).mockReset()
  vi.mocked(apiFetch).mockImplementation((path: string) => {
    if (path === '/api/presence/sessions') return session()
    if (path === '/api/runtime/actions') return Promise.resolve({ actions: [] })
    if (path === '/api/today')
      return Promise.resolve({
        generated_at: '2026-12-24T06:00:00Z',
        version: { version: 'v1', commit: 'c', build_date: 'd' },
        doing: emptyBlock,
        waiting: emptyBlock,
        done_today: emptyBlock,
      })
    return Promise.resolve(undefined)
  })
})

afterEach(() => {
  vi.useRealTimers()
})

describe('ChatView recovery', () => {
  // [F1224-414]
  it('pointer lifetime', async () => {
    const first = await setup()
    frame('runtime.result', { status: 'completed', text: 'a', finish_reason: 'stop' })
    expect(localStorage.getItem(KEY)).toBe(STORED)
    first.unmount()

    // a reload asks for the same conversation
    session = () => Promise.resolve({ id: STORED, resumed: true })
    const second = await setup()
    expect(posts()[1].resume_id).toBe(STORED)
    second.unmount()

    // a 401 keeps the pointer for after the next sign-in
    session = () => Promise.reject(new ApiError(401, '401'))
    const third = await setup()
    await tick(60_000)
    expect(localStorage.getItem(KEY)).toBe(STORED)
    third.unmount()

    // an id that cannot be resumed is dropped, but only while it is still the stored one
    session = () => Promise.resolve({ id: OTHER, resumed: false })
    const fourth = await setup()
    expect(localStorage.getItem(KEY)).toBeNull()
    fourth.unmount()

    // signing out removes whatever is stored
    localStorage.setItem(KEY, OTHER)
    const signOut = renderHook(() => useSignOut(), { wrapper })
    await act(async () => {
      signOut.result.current.mutate()
      await vi.advanceTimersByTimeAsync(0)
    })
    expect(localStorage.getItem(KEY)).toBeNull()
  })
})
