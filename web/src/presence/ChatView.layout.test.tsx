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

const textbox = () => screen.getByRole<HTMLTextAreaElement>('textbox')
const write = (text: string) => fireEvent.change(textbox(), { target: { value: text } })
const sendButton = () => screen.getByRole('button', { name: en.presence.send })
const composer = () => document.querySelector<HTMLElement>('[data-composer]')!
const follows = (first: Node, second: Node) =>
  (first.compareDocumentPosition(second) & Node.DOCUMENT_POSITION_FOLLOWING) !== 0

beforeEach(() => {
  vi.useFakeTimers()
  localStorage.clear()
  FakeWebSocket.reset()
  actions = []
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
})

describe('ChatView layout', () => {
  // [F1224-741]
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
})
