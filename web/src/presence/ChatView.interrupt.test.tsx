import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { act, fireEvent, render, screen, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter } from 'react-router-dom'
import userEvent from '@testing-library/user-event'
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
import { apiFetch } from '../lib/api'

const ctor = FakeWebSocket as unknown as WebSocketCtor
const STORED = '11111111-2222-4333-8444-555555555555'
const emptyBlock = { items: [], total: 0, truncated: false }
const copy = en.presence.reanswer

/** What GET /api/runtime/actions answers. */
let actions: unknown[]
const card = {
  id: 'a1',
  capability: 'create_task',
  capability_version: '1',
  args: { title: 'Buy milk' },
  target_hash: 'sha256:abc',
  state: 'awaiting',
  created_at: '2026-12-24T00:00:00Z',
  expires_at: '2099-01-01T00:00:00Z',
  decided_at: null,
  task_id: null,
}
const calls = (path: string) => vi.mocked(apiFetch).mock.calls.filter(([p]) => p === path).length
/** The re-answer buttons under each answer bubble, oldest first. */
const retryOffered = () =>
  Array.from(screen.getByRole('log').querySelectorAll<HTMLElement>('[data-role="assistant"]'), (b) =>
    within(b).queryByRole('button', { name: copy.button }) !== null,
  )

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
  const view = render(<ChatView webSocketCtor={ctor} />, { wrapper })
  await tick()
  act(() => lastSocket().open())
  return view
}

let seq = 0
function frame(type: string, payload: Record<string, unknown>) {
  act(() => lastSocket().emit({ type, seq: ++seq, payload }))
}

const reply = (over: Record<string, unknown> = {}) =>
  frame('runtime.result', {
    status: 'completed',
    finish_reason: 'stop',
    text: 'A1',
    turn_id: 't1',
    model: 'claude-haiku-5-5',
    can_reanswer: true,
    ...over,
  })

const textbox = () => screen.getByRole('textbox')
const type = (text: string) => fireEvent.change(textbox(), { target: { value: text } })

/** Sends with Enter, which the button's double-click guard never sees. */
function enter(text: string) {
  type(text)
  fireEvent.keyDown(textbox(), { key: 'Enter' })
}

const sendBtn = () => screen.queryByRole('button', { name: en.presence.send })
const stopBtn = () => screen.queryByRole('button', { name: en.presence.stop })
const clickStop = () => fireEvent.click(screen.getByRole('button', { name: en.presence.stop }))
const sent = () => lastSocket().sent.map((s) => JSON.parse(s) as { type: string })
const sentOf = (kind: string) => sent().filter((f) => f.type === kind)
const visual = () => screen.getByRole('status', { name: en.presence.core.label }).getAttribute('data-visual')

beforeEach(() => {
  vi.useFakeTimers()
  localStorage.clear()
  FakeWebSocket.reset()
  seq = 0
  actions = []
  vi.mocked(apiFetch).mockReset()
  vi.mocked(apiFetch).mockImplementation((path: string) => {
    if (path === '/api/runtime/actions') return Promise.resolve({ actions })
    if (path === '/api/today')
      return Promise.resolve({
        generated_at: '2026-12-24T06:00:00Z',
        version: { version: 'v1', commit: 'c', build_date: 'd' },
        doing: emptyBlock,
        waiting: emptyBlock,
        done_today: emptyBlock,
      })
    return Promise.resolve({ id: STORED, resumed: false })
  })
})

afterEach(async () => {
  vi.useRealTimers()
  await i18next.changeLanguage('en')
})

describe('ChatView interrupt', () => {
  // [F1224-504]
  it.each([
    ['en', en],
    ['zh-TW', zhTW],
  ])('shows stop only while running (%s)', async (lang, words) => {
    await act(async () => {
      await i18next.changeLanguage(lang)
    })
    const names = words.presence
    const stop = () => screen.queryByRole('button', { name: names.stop })
    const send = () => screen.queryByRole('button', { name: names.send })
    const onlySend = () => {
      expect(stop()).toBeNull()
      expect(send()).not.toBeNull()
    }
    const onlyStop = () => {
      expect(stop()).toBeEnabled()
      expect(send()).toBeNull()
    }
    await setup()
    onlySend()
    enter('q1')
    onlyStop()
    reply()
    onlySend()
    fireEvent.click(screen.getByRole('button', { name: names.reanswer.button }))
    onlyStop()
    reply({ retry: true, version: 2, text: 'A2' })
    onlySend()

    enter('q2')
    act(() => lastSocket().serverClose())
    expect(screen.getByText(names.reconnecting)).toBeInTheDocument()
    onlySend()
    await tick(1000)
    act(() => lastSocket().open())
    enter('q3')
    onlyStop()
    act(() => lastSocket().serverClose(1008, 'session revoked'))
    expect(screen.getByRole('alert')).toBeInTheDocument()
    onlySend()
  })

  // [F1224-504]
  it('does nothing when the line is already gone', async () => {
    await setup()
    enter('q1')
    const socket = lastSocket()
    socket.readyState = 3
    clickStop()
    expect(socket.sent).toHaveLength(1)
    expect(stopBtn()).not.toBeNull()
    expect(sendBtn()).toBeNull()
    expect(screen.queryByText('Stopped')).toBeNull()
    act(() => socket.serverClose())
    expect(screen.getByText(en.presence.unfinished)).toBeInTheDocument()
  })

  // [F1224-505]
  it('unlocks immediately', async () => {
    await setup()
    enter('q1')
    frame('presence.state', { state: 'REASONING' })
    frame('runtime.step', { turn: 1 })
    expect(visual()).toBe('REASONING')
    clickStop()
    // the server has said nothing
    expect(stopBtn()).toBeNull()
    expect(screen.getByText(en.presence.stopped)).toBeInTheDocument()
    expect(screen.queryByText('Working… step 1')).toBeNull()
    expect(screen.queryByText(en.presence.unfinished)).toBeNull()
    expect(visual()).toBe('READY')
    enter('q2')
    expect(sent().map((f) => f.type)).toEqual(['user.text', 'user.interrupt', 'user.text'])
    expect(screen.getAllByText(en.presence.stopped)).toHaveLength(1)
  })

  // [F1224-505]
  it('one stop per run', async () => {
    await setup()
    enter('q1')
    const button = screen.getByRole('button', { name: en.presence.stop })
    // both clicks land before React can redraw the button
    act(() => {
      button.click()
      button.click()
    })
    expect(sentOf('user.interrupt')).toHaveLength(1)
    expect(screen.getAllByText(en.presence.stopped)).toHaveLength(1)
  })

  // [F1224-506]
  it('a double click never sends the draft', async () => {
    await setup()
    enter('q1')
    type('draft')
    const button = screen.getByRole('button', { name: en.presence.stop })
    fireEvent.click(button)
    // the same element, redrawn as send
    expect(button).toHaveTextContent(en.presence.send)
    expect(button).toBeEnabled()
    fireEvent.click(button)
    expect(sentOf('user.text')).toHaveLength(1)
    expect(textbox()).toHaveValue('draft')
    await tick(599)
    fireEvent.click(button)
    expect(sentOf('user.text')).toHaveLength(1)
    await tick(1)
    fireEvent.click(button)
    expect(sentOf('user.text')).toHaveLength(2)
  })

  // [F1224-506]
  it('a double click on send never stops the run', async () => {
    const first = await setup()
    type('q1')
    const button = screen.getByRole('button', { name: en.presence.send })
    fireEvent.click(button)
    fireEvent.click(button)
    expect(sentOf('user.interrupt')).toHaveLength(0)
    expect(stopBtn()).toBe(button)
    expect(button).toBeEnabled()
    await tick(599)
    fireEvent.click(button)
    expect(sentOf('user.interrupt')).toHaveLength(0)
    await tick(1)
    fireEvent.click(button)
    expect(sentOf('user.interrupt')).toHaveLength(1)
    first.unmount()

    // Enter is not a click on the button: stop answers at once
    await setup()
    enter('q2')
    clickStop()
    expect(sentOf('user.interrupt')).toHaveLength(1)
  })

  // [F1224-528] stopping by keyboard moves the focus here while Enter may still be down
  it('a held Enter never sends the draft', async () => {
    await setup()
    enter('q1')
    type('draft')
    clickStop()
    fireEvent.keyDown(textbox(), { key: 'Enter', repeat: true })
    expect(sentOf('user.text')).toHaveLength(1)
    expect(textbox()).toHaveValue('draft')
    fireEvent.keyDown(textbox(), { key: 'Enter' })
    expect(sentOf('user.text')).toHaveLength(2)
  })

  // [F1224-506]
  it('moves focus to the input only for the keyboard', async () => {
    // user-event hangs on vitest's fake clock: real timers while it acts
    const user = userEvent.setup()
    const first = await setup()
    enter('q1')
    vi.useRealTimers()
    screen.getByRole('button', { name: en.presence.stop }).focus()
    await user.keyboard('{Enter}')
    expect(sentOf('user.interrupt')).toHaveLength(1)
    expect(textbox()).toHaveFocus()
    first.unmount()

    vi.useFakeTimers()
    await setup()
    enter('q2')
    vi.useRealTimers()
    await user.click(screen.getByRole('button', { name: en.presence.stop }))
    expect(sentOf('user.interrupt')).toHaveLength(1)
    expect(textbox()).not.toHaveFocus()
  })

  const ack = (proposal = false) => frame('runtime.interrupted', { outcome: 'cancelled', proposal })

  // [F1224-507]
  it('drops frames until ack', async () => {
    await setup()
    enter('q1')
    clickStop()
    enter('q2')
    // what was already on the wire for q1
    frame('presence.state', { state: 'REASONING' })
    expect(visual()).toBe('READY')
    frame('runtime.step', { turn: 7 })
    expect(screen.queryByText('Working… step 7')).toBeNull()
    reply({ text: 'stale answer' })
    expect(screen.queryByText('stale answer')).toBeNull()
    expect(stopBtn()).not.toBeNull()
    frame('presence.state', { state: 'READY' })
    ack()
    // q2 is still running
    expect(stopBtn()).not.toBeNull()
    frame('presence.state', { state: 'REASONING' })
    expect(visual()).toBe('REASONING')
    reply({ text: 'A2', turn_id: 't2' })
    expect(screen.getByText('A2')).toBeInTheDocument()
    expect(screen.queryByText('stale answer')).toBeNull()
    expect(stopBtn()).toBeNull()
  })

  // [F1224-507]
  it('counts pending acks', async () => {
    await setup()
    enter('q1')
    clickStop()
    enter('q2')
    clickStop()
    enter('q3')
    ack()
    reply({ text: 'stale answer' })
    expect(screen.queryByText('stale answer')).toBeNull()
    expect(stopBtn()).not.toBeNull()
    ack()
    reply({ text: 'fresh answer', turn_id: 't3' })
    expect(screen.getByText('fresh answer')).toBeInTheDocument()
  })

  // [F1224-508]
  it('keeps the answer when a retry is stopped', async () => {
    await setup()
    enter('q1')
    reply()
    const retry = () => screen.getByRole('button', { name: copy.button })
    fireEvent.click(retry())
    expect(screen.getByText(copy.asking)).toBeInTheDocument()
    clickStop()
    expect(screen.queryByText(copy.asking)).toBeNull()
    expect(screen.getByText('A1')).toBeInTheDocument()
    expect(screen.queryByText(en.presence.stopped)).toBeNull()
    expect(stopBtn()).toBeNull()
    expect(retry()).toBeEnabled()
    fireEvent.click(retry())
    expect(sentOf('answer.retry')).toHaveLength(2)
  })

  // [F1224-509]
  it.each([true, false])('refreshes approvals (proposal: %s)', async (proposal) => {
    await setup()
    enter('q1')
    reply()
    enter('q2')
    await tick()
    clickStop()
    const before = [calls('/api/runtime/actions'), calls('/api/today')]
    if (proposal) actions = [card]
    ack(proposal)
    await tick()
    expect([calls('/api/runtime/actions'), calls('/api/today')]).toEqual([before[0] + 1, before[1] + 1])
    expect(screen.queryByText('Buy milk') !== null).toBe(proposal)
    // a card was made: asking again at or before it could make a second one
    expect(retryOffered()).toEqual([!proposal])
  })

  // [F1224-509]
  it('matches acks in order', async () => {
    await setup()
    enter('q1')
    reply()
    enter('q2')
    reply({ text: 'B1', turn_id: 't2' })
    fireEvent.click(screen.getAllByRole('button', { name: copy.button })[0])
    clickStop()
    enter('q3')
    clickStop()
    ack(true)
    ack(false)
    expect(retryOffered()).toEqual([false, true])
  })

  // [F1224-509]
  it.each([
    [
      'a reconnect',
      async () => {
        act(() => lastSocket().serverClose())
        await tick(1000)
      },
    ],
    [
      'a new conversation',
      async () => {
        fireEvent.click(screen.getByRole('button', { name: en.presence.newConversation }))
        await tick()
      },
    ],
  ])('forgets stop targets with the transcript: %s', async (_name, leave) => {
    await setup()
    enter('q1')
    clickStop()
    await leave()
    act(() => lastSocket().open())
    expect(FakeWebSocket.instances).toHaveLength(2)
    enter('q2')
    reply({ text: 'B1', turn_id: 't2' })
    expect(retryOffered()).toEqual([true])
    enter('q3')
    clickStop()
    ack(true)
    expect(retryOffered()).toEqual([false])
  })
})
