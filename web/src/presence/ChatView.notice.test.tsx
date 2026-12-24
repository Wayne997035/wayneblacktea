import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { act, render, screen } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter } from 'react-router-dom'
import type { ReactNode } from 'react'
import { ChatView } from './ChatView'
import type { WebSocketCtor } from './useControlChannel'
import { FakeWebSocket } from './fakeWebSocket'
import en from '../i18n/en.json'

vi.mock('../lib/api', async () => ({
  ...(await vi.importActual<typeof import('../lib/api')>('../lib/api')),
  apiFetch: vi.fn(),
}))
import { apiFetch } from '../lib/api'

const ctor = FakeWebSocket as unknown as WebSocketCtor
const emptyBlock = { items: [], total: 0, truncated: false }
let notice: unknown

const tick = (ms = 0) => act(() => vi.advanceTimersByTimeAsync(ms))
const todayReads = () => vi.mocked(apiFetch).mock.calls.filter(([path]) => path === '/api/today').length
const reminder = () => screen.queryByRole('region', { name: en.notice.region })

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
  return view
}

beforeEach(() => {
  vi.useFakeTimers()
  localStorage.clear()
  FakeWebSocket.reset()
  notice = { key: 'proposals_waiting:2026-52', kind: 'proposals_waiting', count: 6 }
  vi.mocked(apiFetch).mockReset()
  vi.mocked(apiFetch).mockImplementation((path: string) => {
    if (path === '/api/presence/sessions')
      return Promise.resolve({ id: '11111111-2222-4333-8444-555555555555', resumed: false })
    if (path === '/api/runtime/actions') return Promise.resolve({ actions: [] })
    if (path === '/api/today')
      return Promise.resolve({
        generated_at: '2026-12-24T06:00:00Z',
        version: { version: 'v1', commit: 'c', build_date: 'd' },
        doing: emptyBlock,
        waiting: emptyBlock,
        done_today: emptyBlock,
        notice,
      })
    return Promise.resolve(undefined)
  })
})

afterEach(() => {
  vi.useRealTimers()
})

describe('ChatView reminder', () => {
  // [F1224-487]
  it('sits above the today summary', async () => {
    const view = await setup()
    const line = screen.getByRole('region', { name: en.notice.region })
    const title = screen.getByRole('heading', { level: 1 })
    const firstBlock = screen.getByRole('region', { name: new RegExp(`^${en.today.doing}`) })
    expect(title.compareDocumentPosition(line) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy()
    expect(line.compareDocumentPosition(firstBlock) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy()
    view.unmount()

    notice = undefined
    await setup()
    expect(screen.getByRole('region', { name: new RegExp(`^${en.today.doing}`) })).toBeInTheDocument()
    expect(reminder()).toBeNull()
  })

  // [F1224-487]
  it('refreshes every five minutes', async () => {
    await setup()
    expect(todayReads()).toBe(1)
    await tick(299_999)
    expect(todayReads()).toBe(1)
    await tick(1)
    expect(todayReads()).toBe(2)
  })
})
