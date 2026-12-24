import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { act, render, renderHook, screen, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter } from 'react-router-dom'
import type { ReactNode } from 'react'
import { ChatView } from './ChatView'
import type { WebSocketCtor } from './useControlChannel'
import { FakeWebSocket } from './fakeWebSocket'
import { useSignOut } from '../hooks/useSessions'
import en from '../i18n/en.json'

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

  // [F1224-415]
  it('renders summary', async () => {
    await setup()
    frame('runtime.result', { status: 'completed', text: 'old reply', finish_reason: 'stop', model: 'claude-haiku-5-5' })
    const calls = (path: string) => vi.mocked(apiFetch).mock.calls.filter(([p]) => p === path).length
    await tick()
    const reads = [calls('/api/today'), calls('/api/runtime/actions')]
    const context = {
      summary: [
        { user: 'what is due', assistant: 'two tasks <b>bold</b>', proposal: false },
        {
          user: 'add a task',
          assistant: 'sure',
          proposal: true,
          proposal_text: 'Proposed creating the task. Nothing is created until approved.',
        },
        { user: '', assistant: 'note without a question', proposal: false },
        { user: '', assistant: '', proposal: false },
        null,
        'junk',
        { user: 5, assistant: ['x'], proposal: 'yes' },
      ],
      recent_runs: [
        { run_id: 'r1', status: 'completed', finished_at: '2026-12-24T01:02:03Z' },
        { run_id: 'r2', status: 'cancelled', finished_at: '2026-12-24T02:00:00Z' },
        { run_id: 'r3', status: 'exploded', finished_at: '2026-12-24T03:00:00Z' },
        { run_id: 'r4', status: 'failed', finished_at: 'not a date' },
        null,
      ],
    }
    frame('context.updated', context)
    frame('context.updated', context)
    await tick()

    const log = within(screen.getByRole('log'))
    expect(log.getAllByText(en.presence.summaryTitle)).toHaveLength(1)
    expect(log.getAllByText('what is due')).toHaveLength(1)
    // a server string is text, never markup
    expect(log.getByText('two tasks <b>bold</b>')).toBeInTheDocument()
    expect(log.getByText('sure')).toBeInTheDocument()
    expect(log.getAllByText(en.presence.summaryProposal)).toHaveLength(1)
    expect(document.body.textContent).not.toContain('Proposed creating')
    expect(screen.getByRole('log').querySelectorAll('[data-role]')).toHaveLength(5)
    expect(log.queryByText('old reply')).toBeNull()
    expect(log.queryByRole('button')).toBeNull()
    expect(log.queryByText('Haiku')).toBeNull()

    expect(log.getByText(en.presence.recentRuns)).toBeInTheDocument()
    expect(log.getAllByRole('listitem').map((li) => li.textContent)).toEqual([
      `${en.presence.runStatus.completed} · ${new Date('2026-12-24T01:02:03Z').toLocaleString('en')}`,
      `${en.presence.runStatus.cancelled} · ${new Date('2026-12-24T02:00:00Z').toLocaleString('en')}`,
    ])
    expect(calls('/api/today')).toBeGreaterThan(reads[0])
    expect(calls('/api/runtime/actions')).toBeGreaterThan(reads[1])

    // a payload of the wrong shape draws nothing and throws nothing
    frame('context.updated', { summary: 'x', recent_runs: {} })
    expect(log.queryByText('what is due')).toBeNull()
    expect(log.queryByText(en.presence.recentRuns)).toBeNull()
  })
})
