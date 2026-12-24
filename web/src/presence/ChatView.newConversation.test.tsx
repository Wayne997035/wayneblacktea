import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { act, fireEvent, render, screen } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter } from 'react-router-dom'
import i18next from 'i18next'
import type { ReactNode } from 'react'
import { ChatView } from './ChatView'
import type { WebSocketCtor } from './useControlChannel'
import { FakeWebSocket } from './fakeWebSocket'
import en from '../i18n/en.json'
import zhTW from '../i18n/zh-TW.json'

vi.mock('../lib/api', async () => ({
  ...(await vi.importActual<typeof import('../lib/api')>('../lib/api')),
  apiFetch: vi.fn(),
}))
import { ApiError, apiFetch } from '../lib/api'

const ctor = FakeWebSocket as unknown as WebSocketCtor
const KEY = 'wbt.presence.session'
const FIRST = '11111111-2222-4333-8444-555555555555'
const SECOND = '22222222-2222-4333-8444-555555555555'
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
    .map(([, init]) => JSON.parse(String(init?.body)) as Record<string, unknown>)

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

let seq = 0
function emit(ws: FakeWebSocket, type: string, payload: Record<string, unknown>) {
  act(() => ws.emit({ type, seq: ++seq, payload }))
}

function write(text: string) {
  fireEvent.change(screen.getByRole('textbox'), { target: { value: text } })
}

function ask(text: string) {
  write(text)
  fireEvent.click(screen.getByRole('button', { name: en.presence.send }))
}

const newButton = (name: string = en.presence.newConversation) => screen.getByRole('button', { name })

beforeEach(() => {
  vi.useFakeTimers()
  localStorage.clear()
  FakeWebSocket.reset()
  seq = 0
  session = () => Promise.resolve({ id: FIRST })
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

afterEach(async () => {
  vi.useRealTimers()
  await i18next.changeLanguage('en')
})

describe('ChatView new conversation', () => {
  // [F1224-417]
  it('enablement', async () => {
    for (const [language, copy] of [
      ['en', en],
      ['zh-TW', zhTW],
    ] as const) {
      await i18next.changeLanguage(language)
      FakeWebSocket.reset()
      const view = await setup()
      const button = () => newButton(copy.presence.newConversation)
      expect(button()).toHaveClass('min-h-11')
      expect(button()).toBeDisabled()
      act(() => lastSocket().open())
      expect(button()).toBeEnabled()
      act(() => lastSocket().serverClose())
      expect(screen.getByText(copy.presence.reconnecting)).toBeInTheDocument()
      expect(button()).toBeDisabled()
      view.unmount()
    }
    expect(Object.keys(zhTW.presence).sort()).toEqual(Object.keys(en.presence).sort())
    expect(Object.keys(zhTW.presence.runStatus).sort()).toEqual(Object.keys(en.presence.runStatus).sort())
  })

  // [F1224-417]
  it('clears and starts fresh', async () => {
    await setup()
    const old = lastSocket()
    act(() => old.open())
    emit(old, 'context.updated', { summary: [{ user: 'earlier', assistant: 'then', proposal: false }], recent_runs: [] })
    ask('q1')
    emit(old, 'runtime.result', { status: 'completed', text: 'A1' })
    expect(localStorage.getItem(KEY)).toBe(FIRST)
    ask('q2')
    emit(old, 'runtime.step', { turn: 2 })
    write('not sent yet')

    let answer!: (value: unknown) => void
    session = () => new Promise((resolve) => (answer = resolve))
    fireEvent.click(newButton())

    // everything is gone before the new session has answered
    for (const text of ['earlier', 'then', 'q1', 'A1', 'q2', 'Working… step 2', en.presence.summaryTitle]) {
      expect(screen.queryByText(text)).toBeNull()
    }
    expect(screen.queryByText(en.presence.resumeFailed)).toBeNull()
    expect(localStorage.getItem(KEY)).toBeNull()
    expect(JSON.parse(old.sent[old.sent.length - 1])).toEqual({ type: 'user.new_conversation' })
    expect(old.closed).toBe(true)
    expect(screen.getByRole('textbox')).toHaveValue('not sent yet')
    expect(posts()).toHaveLength(2)
    expect(posts()[1]).not.toHaveProperty('resume_id')
    expect(posts()[1]).not.toHaveProperty('last_seq')

    // the old socket has no say any more
    emit(old, 'runtime.result', { status: 'completed', text: 'late reply' })
    act(() => old.serverClose())
    expect(screen.queryByText('late reply')).toBeNull()
    expect(screen.queryByRole('alert')).toBeNull()
    expect(screen.queryByText(en.presence.reconnecting)).toBeNull()

    await act(async () => answer({ id: SECOND }))
    const next = lastSocket()
    act(() => next.open())
    seq = 0
    ask('fresh')
    emit(next, 'runtime.result', { status: 'completed', text: 'hello again' })
    expect(screen.getByText('hello again')).toBeInTheDocument()
    // the new conversation is stored by its own first accepted run
    expect(localStorage.getItem(KEY)).toBe(SECOND)
  })

  // [F1224-417]
  it('retries a failed new conversation without bringing the old one back', async () => {
    await setup()
    act(() => lastSocket().open())
    ask('q1')
    emit(lastSocket(), 'runtime.result', { status: 'completed', text: 'A1' })
    session = () => Promise.reject(new ApiError(503, '503'))
    fireEvent.click(newButton())
    await tick()
    expect(screen.getByText(en.presence.reconnecting)).toBeInTheDocument()
    await tick(60_000)
    expect(screen.getByRole('alert')).toHaveTextContent(en.presence.degraded)
    expect(screen.queryByText('q1')).toBeNull()
    expect(screen.queryByText('A1')).toBeNull()
    expect(posts()).toHaveLength(7)
    expect(posts().slice(1).some((body) => 'resume_id' in body)).toBe(false)
  })

  // [F1224-417]
  it('keeps another tabs id', async () => {
    await setup()
    act(() => lastSocket().open())
    ask('q1')
    emit(lastSocket(), 'runtime.result', { status: 'completed', text: 'A1' })
    localStorage.setItem(KEY, OTHER)
    fireEvent.click(newButton())
    expect(localStorage.getItem(KEY)).toBe(OTHER)
  })
})
