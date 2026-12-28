import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { act, fireEvent, render, renderHook, screen, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter } from 'react-router-dom'
import i18next from 'i18next'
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

function ask(text: string) {
  fireEvent.change(screen.getByRole('textbox'), { target: { value: text } })
  fireEvent.click(screen.getByRole('button', { name: en.presence.send }))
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

/** Drops the line and runs to the retry, opening the new socket. */
async function reconnect() {
  await tick(10_000)
  act(() => lastSocket().serverClose())
  await tick(1000)
  act(() => lastSocket().open())
}

const notice = () => screen.queryByText(en.presence.resumeFailed)
const visual = () => screen.getByRole('status', { name: en.presence.core.label }).getAttribute('data-visual')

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

afterEach(async () => {
  vi.useRealTimers()
  await i18next.changeLanguage('en')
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

    // the time follows the interface language, not the browser's
    await act(async () => {
      await i18next.changeLanguage('zh-TW')
    })
    expect(log.getAllByRole('listitem')[0].textContent).toContain(
      new Date('2026-12-24T01:02:03Z').toLocaleString('zh-TW'),
    )

    // a payload of the wrong shape draws nothing and throws nothing
    frame('context.updated', { summary: 'x', recent_runs: {} })
    expect(log.queryByText('what is due')).toBeNull()
    expect(log.queryByText(en.presence.recentRuns)).toBeNull()
  })

  // [F1224-416]
  it('tells when restore failed', async () => {
    // a first visit has nothing to restore
    const first = await setup()
    expect(notice()).toBeNull()
    first.unmount()

    localStorage.setItem(KEY, OTHER)
    const second = await setup()
    expect(notice()).toHaveAttribute('role', 'status')
    expect(localStorage.getItem(KEY)).toBeNull()
    ask('hello')
    expect(notice()).toBeNull()
    second.unmount()

    // another tab stored its own id while this one was asking: it stays
    localStorage.setItem(KEY, STORED)
    session = () => {
      localStorage.setItem(KEY, OTHER)
      return Promise.resolve({ id: STORED, resumed: false })
    }
    const third = await setup()
    expect(notice()).not.toBeNull()
    expect(localStorage.getItem(KEY)).toBe(OTHER)
    third.unmount()

    // mid-conversation: the screen empties and says why
    localStorage.clear()
    session = () => Promise.resolve({ id: STORED })
    const fourth = await setup()
    ask('q1')
    reply()
    await reconnect()
    expect(notice()).not.toBeNull()
    expect(screen.queryByText('q1')).toBeNull()
    expect(screen.queryByText('A1')).toBeNull()
    fourth.unmount()

    // the conversation is held elsewhere: after eight 409s a new one starts
    localStorage.clear()
    session = () => Promise.resolve({ id: STORED })
    const fifth = await setup()
    ask('q1')
    reply()
    session = () => Promise.reject(new ApiError(409, '409'))
    await tick(10_000)
    act(() => lastSocket().serverClose())
    await tick(8000)
    expect(screen.getByText('q1')).toBeInTheDocument()
    expect(notice()).toBeNull()
    session = () => Promise.resolve({ id: OTHER })
    await tick(1000)
    expect(screen.queryByText('q1')).toBeNull()
    expect(notice()).not.toBeNull()
    fifth.unmount()

    // the same fallback on an empty screen has nothing to announce
    localStorage.setItem(KEY, STORED)
    session = () => Promise.reject(new ApiError(409, '409'))
    await setup()
    await tick(7000)
    session = () => Promise.resolve({ id: OTHER })
    await tick(1000)
    expect(notice()).toBeNull()
  })

  // [F1224-416]
  it('marks the unfinished question', async () => {
    // no accepted run yet: the question and its mark outlive the reconnect
    session = () => Promise.resolve({ id: STORED })
    const first = await setup()
    ask('pending question')
    frame('runtime.step', { turn: 1 })
    act(() => lastSocket().serverClose())
    expect(screen.getByText(en.presence.unfinished)).toBeInTheDocument()
    expect(screen.getByText(en.presence.reconnecting)).toHaveAttribute('role', 'status')
    expect(screen.queryByText('Working… step 1')).toBeNull()
    expect(screen.queryByRole('alert')).toBeNull()
    expect(visual()).toBe('CONNECTING')
    fireEvent.change(screen.getByRole('textbox'), { target: { value: 'next' } })
    expect(screen.getByRole('button', { name: en.presence.send })).toBeDisabled()
    session = () => Promise.resolve({ id: OTHER })
    await tick(1000)
    act(() => lastSocket().open())
    expect(screen.getByText('pending question')).toBeInTheDocument()
    expect(screen.getByText(en.presence.unfinished)).toBeInTheDocument()
    expect(screen.queryByText(en.presence.reconnecting)).toBeNull()
    expect(notice()).toBeNull()
    // the run is over: the next question can be sent
    expect(screen.getByRole('button', { name: en.presence.send })).toBeEnabled()
    first.unmount()

    // two versions of an answer, then a question in flight
    localStorage.clear()
    seq = 0
    const copy = en.presence.reanswer
    const second = await setup()
    ask('q1')
    reply()
    fireEvent.click(screen.getByRole('button', { name: copy.button }))
    reply({ retry: true, version: 2, text: 'A2' })
    ask('q2')
    act(() => lastSocket().serverClose())
    expect(screen.getAllByText(en.presence.unfinished)).toHaveLength(1)
    expect(screen.getByRole('button', { name: copy.previous })).toBeDisabled()
    expect(screen.getByRole('button', { name: copy.next })).toBeDisabled()
    second.unmount()

    // dropped while asking again: version 1 stays and nothing is called unfinished
    localStorage.clear()
    await setup()
    ask('q1')
    reply()
    fireEvent.click(screen.getByRole('button', { name: copy.button }))
    act(() => lastSocket().serverClose())
    expect(screen.queryByText(copy.asking)).toBeNull()
    expect(screen.queryByText(en.presence.unfinished)).toBeNull()
    expect(screen.getByText('A1')).toBeInTheDocument()
    expect(screen.getByRole('button', { name: copy.button })).toBeDisabled()
    // revoked sign-in: the disconnected banner, not the reconnecting one
    await tick(1000)
    act(() => lastSocket().serverClose(1008, 'session revoked'))
    expect(screen.getByRole('alert')).toHaveTextContent(en.presence.degraded)
    expect(screen.queryByText(en.presence.reconnecting)).toBeNull()
  })

  // [F1224-791]
  it('brings back the question a reload cut off', async () => {
    session = () => Promise.resolve({ id: STORED, resumed: true })
    const context = (unfinished: unknown) => ({ summary: [], recent_runs: [], unfinished })
    const again = () => screen.queryByRole('button', { name: en.presence.tryAgain })
    const first = await setup()
    frame('context.updated', context({ text: 'cut off <b>here</b>', image: false }))
    frame('presence.state', { state: 'READY' })
    expect(screen.getByText('cut off <b>here</b>')).toBeInTheDocument()
    expect(screen.getByText(en.presence.unfinished)).toBeInTheDocument()
    expect(screen.queryByText(en.image.attachedBefore)).toBeNull()

    // the line drops: the page already has the question and shows it once
    act(() => lastSocket().serverClose())
    await tick(1000)
    act(() => lastSocket().open())
    frame('context.updated', context({ text: 'cut off <b>here</b>', image: false }))
    expect(screen.getAllByText('cut off <b>here</b>')).toHaveLength(1)

    fireEvent.click(again()!)
    const sent = lastSocket().sent.map((m) => JSON.parse(m) as unknown)
    expect(sent).toEqual([{ type: 'user.text', payload: { text: 'cut off <b>here</b>' } }])
    first.unmount()

    // an image is not kept, so sending the words alone is not offered
    const second = await setup()
    frame('context.updated', context({ text: 'what is this', image: true }))
    expect(screen.getByText('what is this')).toBeInTheDocument()
    expect(screen.getByText(en.image.attachedBefore)).toBeInTheDocument()
    expect(screen.getByText(en.presence.unfinished)).toBeInTheDocument()
    expect(again()).toBeNull()
    second.unmount()

    // the server lost the conversation, not the page: it still has its question
    localStorage.clear()
    session = () => Promise.resolve({ id: STORED, resumed: false })
    const third = await setup()
    ask('first question')
    frame('presence.state', { state: 'REASONING' })
    act(() => lastSocket().serverClose())
    await tick(1000)
    act(() => lastSocket().open())
    expect(notice()).not.toBeNull()
    expect(screen.getAllByText('first question')).toHaveLength(1)
    expect(screen.getByText(en.presence.unfinished)).toBeInTheDocument()
    expect(again()).not.toBeNull()
    // asking for a new conversation leaves nothing of the old one
    fireEvent.click(screen.getByRole('button', { name: en.presence.newConversation }))
    expect(screen.queryByText('first question')).toBeNull()
    third.unmount()

    // the old conversation stays busy until the page gives it up: the same
    localStorage.clear()
    const fourth = await setup()
    ask('second question')
    frame('presence.state', { state: 'REASONING' })
    act(() => lastSocket().serverClose())
    session = () => Promise.reject(new ApiError(409, '409'))
    await tick(8000)
    session = () => Promise.resolve({ id: OTHER, resumed: false })
    await tick(1000)
    act(() => lastSocket().open())
    expect(notice()).not.toBeNull()
    expect(screen.getAllByText('second question')).toHaveLength(1)
    expect(again()).not.toBeNull()
    fourth.unmount()

    // a payload of the wrong shape draws nothing
    await setup()
    for (const bad of [undefined, null, 'x', {}, { text: '' }, { text: 5, image: true }]) {
      frame('context.updated', context(bad))
      expect(screen.queryByText(en.presence.unfinished)).toBeNull()
    }
  })
})
