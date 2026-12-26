import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { act, fireEvent, render, screen } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter } from 'react-router-dom'
import type { ReactNode } from 'react'
import { ChatView } from './ChatView'
import type { WebSocketCtor } from './useControlChannel'
import { FakeWebSocket } from './fakeWebSocket'
import type { ApprovalView } from '../types/api'
import en from '../i18n/en.json'

vi.mock('../lib/api', async () => ({
  ...(await vi.importActual<typeof import('../lib/api')>('../lib/api')),
  apiFetch: vi.fn(),
}))
import { apiFetch } from '../lib/api'

const ctor = FakeWebSocket as unknown as WebSocketCtor
const emptyBlock = { items: [], total: 0, truncated: false }

/** What GET /api/runtime/actions lists. */
let actions: ApprovalView[]

const card = (id: string, over: Partial<ApprovalView> = {}): ApprovalView => ({
  id,
  capability: 'create_task',
  capability_version: '1',
  args: { title: `task ${id}` },
  target_hash: 'sha256:abc',
  state: 'awaiting',
  created_at: '2026-12-24T00:00:00Z',
  expires_at: '2999-01-01T00:00:00Z',
  decided_at: null,
  task_id: null,
  ...over,
})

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

async function setup({ open = true } = {}) {
  const view = render(<ChatView webSocketCtor={ctor} />, { wrapper })
  await tick()
  if (open) act(() => lastSocket().open())
  return view
}

let seq = 0
async function frame(type: string, payload: Record<string, unknown>) {
  act(() => lastSocket().emit({ type, seq: ++seq, payload }))
  await tick()
}

const textbox = () => screen.getByRole<HTMLTextAreaElement>('textbox')
const write = (text: string) => fireEvent.change(textbox(), { target: { value: text } })
const sendButton = () => screen.getByRole('button', { name: en.presence.send })
const send = (text: string) => {
  write(text)
  fireEvent.click(sendButton())
}
const result = (over: Record<string, unknown> = {}) =>
  frame('runtime.result', { status: 'completed', text: 'A1', turn_id: 't1', can_reanswer: true, ...over })

/** Where jsdom is told the three things reveal() measures are, as [top, bottom]. */
let boxes: { log: [number, number]; composer: [number, number]; card: [number, number] }

function fakeLayout() {
  vi.spyOn(Element.prototype, 'getBoundingClientRect').mockImplementation(function (this: Element) {
    const [top, bottom] = this.matches('[role="log"]')
      ? boxes.log
      : this.matches('[data-composer]')
        ? boxes.composer
        : this.matches('article')
          ? boxes.card
          : [0, 0]
    return { top, bottom, height: bottom - top, left: 0, right: 0, width: 0, x: 0, y: top } as DOMRect
  })
  return vi.spyOn(window, 'scrollBy')
}

const FIXED = 'h-[max(16rem,calc(100dvh-var(--spacing-header)-14rem))]'

const composer = () => document.querySelector<HTMLElement>('[data-composer]')!
const follows = (first: Node, second: Node) =>
  (first.compareDocumentPosition(second) & Node.DOCUMENT_POSITION_FOLLOWING) !== 0

beforeEach(() => {
  vi.useFakeTimers()
  localStorage.clear()
  FakeWebSocket.reset()
  seq = 0
  actions = []
  boxes = { log: [300, 700], composer: [600, 768], card: [450, 650] }
  vi.mocked(apiFetch).mockReset()
  vi.mocked(apiFetch).mockImplementation((path: string) => {
    if (path === '/api/presence/sessions') return Promise.resolve({ id: '11111111-2222-4333-8444-555555555555' })
    if (path === '/api/runtime/actions') return Promise.resolve({ actions })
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
  vi.restoreAllMocks()
  document.documentElement.style.removeProperty('--spacing-header')
})

describe('ChatView layout', () => {
  // [F1224-741]
  // [F1224-768] jsdom has no widths: the effect itself was measured in a browser.
  it('the title stays on one line next to the buttons', async () => {
    await setup()
    expect(screen.getByRole('heading', { level: 1 })).toHaveClass('shrink-0', 'whitespace-nowrap')
  })

  it('the message box is the last thing on the page and sticks to the bottom', async () => {
    actions = [card('a')]
    const view = await setup()
    const root = view.container.firstElementChild as HTMLElement
    expect(root.lastElementChild).toBe(composer())
    expect(composer().style.position).toBe('sticky')
    expect(composer().style.bottom).toBe('0px')

    write('x'.repeat(4001))
    for (const inside of [textbox(), sendButton(), screen.getByText(en.presence.tooLong)]) {
      expect(composer()).toContainElement(inside)
    }

    const order = [
      screen.getByRole('button', { name: en.persona.panelToggle }),
      screen.getByText(en.presence.reloadHint),
      screen.getByRole('log'),
      screen.getByRole('region', { name: en.approvals.region }),
      composer(),
    ]
    for (let i = 1; i < order.length; i++) expect(follows(order[i - 1], order[i])).toBe(true)
  })

  // [F1224-742]
  it('sending brings the newest line above the message box', async () => {
    const scrollBy = fakeLayout()
    await setup()
    expect(scrollBy).not.toHaveBeenCalled()

    send('question')
    // the log's lower edge (700) goes to 16 above the composer (600)
    expect(scrollBy.mock.calls).toEqual([[{ top: 116 }]])

    await result()
    fireEvent.click(screen.getByRole('button', { name: en.presence.reanswer.button }))
    await result({ text: 'A2', retry: true })
    fireEvent.click(screen.getByRole('button', { name: en.presence.reanswer.previous }))
    await tick()
    expect(scrollBy).toHaveBeenCalledTimes(1)
  })

  // [F1224-742]
  it('a new card comes into view only while the conversation is on screen', async () => {
    document.documentElement.style.setProperty('--spacing-header', '96px')
    actions = [card('a')]
    const scrollBy = fakeLayout()
    await setup()
    expect(screen.getAllByRole('article')).toHaveLength(1)
    expect(scrollBy).not.toHaveBeenCalled()

    send('create a task')
    scrollBy.mockClear()
    const arrive = async (...more: ApprovalView[]) => {
      actions = [...actions, ...more]
      await result({ finish_reason: 'approval_required' })
    }

    await arrive(card('b'))
    expect(scrollBy.mock.calls).toEqual([[{ top: 66 }]])

    // the reader is somewhere else: below the window, then above it
    scrollBy.mockClear()
    boxes.log = [500, window.innerHeight + 1]
    await arrive(card('c'))
    boxes.log = [-400, 0]
    await arrive(card('d'))
    expect(scrollBy).not.toHaveBeenCalled()

    // nothing to decide on a card that is already over
    boxes.log = [300, 700]
    await arrive(card('e', { state: 'executed' }))
    expect(scrollBy).not.toHaveBeenCalled()

    // taller than the room between header and composer: its top goes under the header
    boxes.card = [300, 900]
    await arrive(card('f'))
    expect(scrollBy.mock.calls).toEqual([[{ top: 188 }]])
  })

  // [F1224-742]
  it('the conversation keeps one height once it has content', async () => {
    await setup()
    const log = () => screen.getByRole('log')
    expect(log()).toHaveClass('min-h-64')
    expect(log()).not.toHaveClass(FIXED)

    send('question')
    expect(log()).toHaveClass(FIXED, 'overflow-y-auto')
    expect(log()).not.toHaveClass('min-h-64', 'max-h-[60vh]')
  })

  // [F1224-742]
  it('the conversation keeps one height once it has content, a summary alone included', async () => {
    await setup()
    await frame('context.updated', { summary: [{ user: 'earlier', assistant: 'then', proposal: false }], recent_runs: [] })
    expect(screen.getByRole('log')).toHaveClass(FIXED)
  })

  // [F1224-744] the button disables itself, which drops the focus
  it('a new conversation from the keyboard leaves the focus in the message box', async () => {
    await setup()
    const button = () => screen.getByRole('button', { name: en.presence.newConversation })

    button().focus()
    fireEvent.click(button(), { detail: 1 })
    await tick()
    expect(document.activeElement).not.toBe(textbox())

    act(() => lastSocket().open())
    button().focus()
    fireEvent.click(button(), { detail: 0 })
    expect(document.activeElement).toBe(textbox())
  })

  // [F1224-746]
  it('a lost line says so next to the message box and keeps the draft', async () => {
    await setup()
    const lose = async () => {
      for (const delay of [1000, 2000, 4000, 8000, 16000]) {
        act(() => lastSocket().serverClose())
        await tick(delay)
      }
      act(() => lastSocket().serverClose())
    }
    const posts = () => vi.mocked(apiFetch).mock.calls.filter(([path]) => path === '/api/presence/sessions').length
    const lamp = () => screen.getByRole('status', { name: en.presence.core.label }).getAttribute('data-visual')
    const reconnect = () => screen.getByRole('button', { name: en.presence.reconnect })
    write('half a sentence')
    await lose()

    expect(composer()).toContainElement(screen.getByText(en.presence.lost))
    expect(screen.getByRole('alert')).toHaveTextContent(en.presence.lost)
    expect(composer()).toContainElement(reconnect())
    expect(reconnect()).toHaveClass('min-h-11')
    expect(textbox()).toHaveValue('half a sentence')
    expect(lamp()).toBe('OFFLINE')

    // by pointer: connects at once, and the focus is left alone
    const before = posts()
    fireEvent.click(reconnect(), { detail: 1 })
    expect(posts()).toBe(before + 1)
    expect(document.activeElement).not.toBe(textbox())
    await tick()
    act(() => lastSocket().open())
    expect(screen.queryByText(en.presence.lost)).toBeNull()
    expect(textbox()).toHaveValue('half a sentence')

    await lose()
    reconnect().focus()
    fireEvent.click(reconnect(), { detail: 0 })
    expect(document.activeElement).toBe(textbox())
  })
})
