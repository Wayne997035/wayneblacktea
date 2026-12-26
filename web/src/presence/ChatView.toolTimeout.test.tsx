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

vi.mock('../lib/api', async () => ({
  ...(await vi.importActual<typeof import('../lib/api')>('../lib/api')),
  apiFetch: vi.fn(),
}))
import { apiFetch } from '../lib/api'

// [F1224-491] The line above a reply whose run had a tool time out.

const ctor = FakeWebSocket as unknown as WebSocketCtor
const EN = 'A tool timed out, so this reply may be incomplete.'
const ZH = '有一個工具逾時，回覆可能不完整。'
const emptyBlock = { items: [], total: 0, truncated: false }

const tick = (ms = 0) => act(() => vi.advanceTimersByTimeAsync(ms))
const lastSocket = () => FakeWebSocket.instances[FakeWebSocket.instances.length - 1]

function wrapper({ children }: { children: ReactNode }) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: 30_000 } } })
  return (
    <QueryClientProvider client={client}>
      <MemoryRouter>{children}</MemoryRouter>
    </QueryClientProvider>
  )
}

async function setup() {
  localStorage.clear()
  const view = render(<ChatView webSocketCtor={ctor} />, { wrapper })
  await tick()
  act(() => lastSocket().open())
  return view
}

let seq = 0
function frame(type: string, payload: Record<string, unknown>) {
  act(() => lastSocket().emit({ type, seq: ++seq, payload }))
}

function ask(text: string) {
  fireEvent.change(screen.getByRole('textbox'), { target: { value: text } })
  fireEvent.click(screen.getByRole('button', { name: en.presence.send }))
}

const step = (turn: number, extra: Record<string, unknown> = {}) =>
  frame('runtime.step', { turn, finish_reason: 'tool_use', ...extra })

function reply(over: Record<string, unknown> = {}) {
  frame('runtime.result', {
    status: 'completed',
    finish_reason: 'stop',
    text: 'A1',
    turn_id: 't1',
    model: 'claude-haiku-5-5',
    can_reanswer: true,
    ...over,
  })
  frame('presence.state', { state: 'READY' })
}

const lines = (copy = EN) => screen.queryAllByText(copy)
const bubbles = () => Array.from(document.querySelectorAll('[data-role="assistant"]'))
const isBefore = (a: Element, b: Element) => (a.compareDocumentPosition(b) & Node.DOCUMENT_POSITION_FOLLOWING) !== 0

beforeEach(() => {
  vi.useFakeTimers()
  FakeWebSocket.reset()
  seq = 0
  vi.mocked(apiFetch).mockReset()
  vi.mocked(apiFetch).mockImplementation((path: string) => {
    if (path === '/api/presence/sessions') {
      return Promise.resolve({ id: '11111111-2222-4333-8444-555555555555', resumed: false })
    }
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

describe('ChatView tool timeout notice', () => {
  // [F1224-491]
  it('keeps the tool timeout notice', async () => {
    await setup()
    ask('q1')
    step(1, { alert: true })
    step(2)
    reply()
    expect(lines()).toHaveLength(1)
    expect(isBefore(lines()[0], bubbles()[0])).toBe(true)
  })

  // [F1224-491]
  it('renders the timeout notice in both locales', async () => {
    const first = await setup()
    ask('q1')
    step(1, { alert: true })
    reply()
    expect(lines(EN)).toHaveLength(1)
    await act(async () => {
      await i18next.changeLanguage('zh-TW')
    })
    expect(lines(ZH)).toHaveLength(1)
    first.unmount()
    await act(async () => {
      await i18next.changeLanguage('en')
    })

    for (const extra of [{}, { alert: 1 }]) {
      const view = await setup()
      ask('q1')
      step(1, extra)
      reply()
      expect(bubbles()).toHaveLength(1)
      expect(lines()).toHaveLength(0)
      view.unmount()
    }
  })

  // [F1224-491]
  it('belongs to the version that timed out', async () => {
    const copy = en.presence.reanswer
    for (const timedOut of [1, 2]) {
      const view = await setup()
      ask('q1')
      step(1, timedOut === 1 ? { alert: true } : {})
      reply()
      fireEvent.click(screen.getByRole('button', { name: copy.button }))
      step(1, timedOut === 2 ? { alert: true } : {})
      reply({ retry: true, version: 2, text: 'A2' })
      expect(lines()).toHaveLength(timedOut === 2 ? 1 : 0)
      fireEvent.click(screen.getByRole('button', { name: copy.previous }))
      expect(lines()).toHaveLength(timedOut === 1 ? 1 : 0)
      view.unmount()
    }
  })

  // [F1224-491]
  it('says nothing when there is no reply', async () => {
    await setup()
    ask('q1')
    step(1, { alert: true })
    reply({ status: 'failed', text: '', error_code: 'model_error' })
    expect(screen.getByText(en.presence.error.model_error)).toBeInTheDocument()
    expect(lines()).toHaveLength(0)
  })

  // [F1224-491]
  it('does not leak into the next answer', async () => {
    const first = await setup()
    ask('q1')
    step(1, { alert: true })
    reply()
    ask('q2')
    step(1)
    reply({ turn_id: 't2', text: 'A2' })
    expect(bubbles()).toHaveLength(2)
    expect(lines()).toHaveLength(1)
    expect(isBefore(lines()[0], bubbles()[0])).toBe(true)
    first.unmount()

    // the line dropped between the step and the result
    await setup()
    ask('q1')
    step(1, { alert: true })
    act(() => lastSocket().serverClose())
    await tick(1000)
    act(() => lastSocket().open())
    ask('q2')
    step(1)
    reply()
    expect(bubbles()).toHaveLength(1)
    expect(lines()).toHaveLength(0)
  })
})
