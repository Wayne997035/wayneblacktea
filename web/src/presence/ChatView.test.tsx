import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter } from 'react-router-dom'
import i18next from 'i18next'
import type { ApprovalView } from '../types/api'
import { ChatView } from './ChatView'
import type { WebSocketCtor } from './useControlChannel'
import { FakeWebSocket } from './fakeWebSocket'
import en from '../i18n/en.json'
import zhTW from '../i18n/zh-TW.json'

vi.mock('../lib/api', () => ({ apiFetch: vi.fn() }))
import { apiFetch } from '../lib/api'

const ctor = FakeWebSocket as unknown as WebSocketCtor

// Same query defaults as main.tsx, except retry so a failure shows at once.
function appClient() {
  return new QueryClient({
    defaultOptions: { queries: { retry: false, refetchOnWindowFocus: false, staleTime: 30_000 } },
  })
}

function renderChat(client = appClient()) {
  return render(
    <QueryClientProvider client={client}>
      <MemoryRouter>
        <ChatView webSocketCtor={ctor} />
      </MemoryRouter>
    </QueryClientProvider>,
  )
}

const emptyBlock = { items: [], total: 0, truncated: false }
const todayBody = {
  generated_at: '2026-12-24T06:00:00Z',
  version: { version: 'v1', commit: 'c', build_date: 'd' },
  doing: emptyBlock,
  waiting: emptyBlock,
  done_today: emptyBlock,
}

// [F1224-323] What GET /api/runtime/actions answers in each test.
let actions: () => Promise<unknown>

/** Answers /api/today with `today`, the approval list, else like the session endpoint. */
function answerToday(today: () => Promise<unknown>) {
  vi.mocked(apiFetch).mockImplementation((path: string) => {
    if (path === '/api/today') return today()
    if (path === '/api/runtime/actions') return actions()
    return Promise.resolve({ id: 'sess-1' })
  })
}

const todayCalls = () => vi.mocked(apiFetch).mock.calls.filter(([path]) => path === '/api/today').length

async function setup() {
  renderChat()
  await waitFor(() => expect(FakeWebSocket.instances).toHaveLength(1))
  const ws = FakeWebSocket.instances[0]
  act(() => ws.open())
  return ws
}

let seq = 0
function frame(ws: FakeWebSocket, type: string, payload: Record<string, unknown>) {
  act(() => ws.emit({ type, seq: ++seq, payload }))
}

function type(text: string) {
  fireEvent.change(screen.getByRole('textbox'), { target: { value: text } })
}

const sendBtn = () => screen.getByRole('button', { name: en.presence.send })
const visual = () => screen.getByRole('status', { name: en.presence.core.label }).getAttribute('data-visual')

beforeEach(() => {
  FakeWebSocket.reset()
  seq = 0
  vi.mocked(apiFetch).mockReset()
  actions = () => Promise.resolve({ actions: [] })
  answerToday(() => Promise.resolve(todayBody))
})

describe('ChatView', () => {
  // [F1209-34]
  it('sends text, shows step then the completed reply, re-enables send', async () => {
    const ws = await setup()
    type('hello')
    fireEvent.click(sendBtn())
    expect(JSON.parse(ws.sent[0])).toEqual({ type: 'user.text', payload: { text: 'hello' } })
    expect(screen.getByText('hello')).toBeInTheDocument()
    expect(sendBtn()).toBeDisabled()

    frame(ws, 'presence.state', { state: 'REASONING' })
    frame(ws, 'runtime.step', { turn: 1, finish_reason: 'stop' })
    expect(screen.getByText('Working… step 1')).toBeInTheDocument()
    frame(ws, 'runtime.result', { status: 'completed', text: 'hello back', finish_reason: 'stop', run_id: 'r1' })
    frame(ws, 'presence.state', { state: 'READY' })

    expect(screen.getByText('hello back')).toBeInTheDocument()
    expect(screen.queryByText('Working… step 1')).toBeNull()
    type('again')
    expect(sendBtn()).toBeEnabled()
  })

  // [F1209-34]
  it('renders a localized error for failed result and never the raw payload', async () => {
    const ws = await setup()
    type('hi')
    fireEvent.click(sendBtn())
    frame(ws, 'runtime.result', { status: 'failed', error_code: 'model_error', text: 'sk-SECRET raw boom' })
    expect(screen.getByText(en.presence.error.model_error)).toBeInTheDocument()
    expect(document.body.textContent).not.toContain('sk-SECRET')
    expect(document.body.textContent).not.toContain('presence.error.')
  })

  // [F1209-34]
  it('renders the generic error sentence for error codes outside the table', async () => {
    const ws = await setup()
    for (const payload of [
      { status: 'failed', error_code: 'runtime_error' },
      { status: 'failed', error_code: 'totally_unknown' },
      { status: 'failed' },
    ]) {
      type('x')
      fireEvent.click(sendBtn())
      frame(ws, 'runtime.result', payload)
    }
    expect(screen.getAllByText(en.presence.error.generic)).toHaveLength(3)
    expect(document.body.textContent).not.toContain('presence.error.')
  })

  // [F1209-34]
  it('shows degraded banner and disables send after close', async () => {
    const ws = await setup()
    type('hi')
    expect(sendBtn()).toBeEnabled()
    act(() => ws.serverClose())
    expect(screen.getByRole('alert')).toHaveTextContent(en.presence.degraded)
    expect(sendBtn()).toBeDisabled()
    expect(visual()).toBe('OFFLINE')
  })

  // [F1209-34]
  it('blocks a second send while a run is in flight', async () => {
    const ws = await setup()
    type('one')
    fireEvent.click(sendBtn())
    frame(ws, 'presence.state', { state: 'REASONING' })
    type('two')
    expect(sendBtn()).toBeDisabled()
    fireEvent.click(sendBtn())
    expect(ws.sent).toHaveLength(1)
  })

  // [F1209-34]
  it('blocks a second send immediately after the first send, before any server frame arrives', async () => {
    const ws = await setup()
    type('one')
    fireEvent.click(sendBtn())
    type('two')
    expect(sendBtn()).toBeDisabled()
    fireEvent.click(sendBtn())
    fireEvent.keyDown(screen.getByRole('textbox'), { key: 'Enter' })
    expect(ws.sent).toHaveLength(1)
  })

  // [F1209-34]
  it('drives CoreState from presence.state and shows ERROR after a failed result until the next state', async () => {
    renderChat()
    expect(visual()).toBe('CONNECTING')
    await waitFor(() => expect(FakeWebSocket.instances).toHaveLength(1))
    const ws = FakeWebSocket.instances[0]
    act(() => ws.open())
    frame(ws, 'presence.state', { state: 'READY' })
    expect(visual()).toBe('READY')
    type('go')
    fireEvent.click(sendBtn())
    frame(ws, 'presence.state', { state: 'REASONING' })
    expect(visual()).toBe('REASONING')
    frame(ws, 'runtime.result', { status: 'failed', error_code: 'model_error' })
    expect(visual()).toBe('ERROR')
    frame(ws, 'presence.state', { state: 'READY' })
    expect(visual()).toBe('READY')
  })

  // [F1209-34]
  it('shows the reload hint', async () => {
    await setup()
    expect(screen.getByText(en.presence.reloadHint)).toBeInTheDocument()
  })

  // [F1209-34] disables send over 4000 characters and for blank text
  it('disables send for blank or over-long text', async () => {
    await setup()
    type('   ')
    expect(sendBtn()).toBeDisabled()
    type('a'.repeat(4001))
    expect(sendBtn()).toBeDisabled()
    type('a'.repeat(4000))
    expect(sendBtn()).toBeEnabled()
  })

  // [F1224-286]
  it('keeps the composer usable when today fails', async () => {
    answerToday(() => Promise.reject(new Error('500: boom')))
    const ws = await setup()
    expect(await screen.findAllByText(en.today.unavailable)).toHaveLength(3)
    type('still here')
    fireEvent.click(sendBtn())
    expect(JSON.parse(ws.sent[0])).toEqual({ type: 'user.text', payload: { text: 'still here' } })
  })

  // [F1224-286]
  it('sends while the three blocks are still loading', async () => {
    answerToday(() => new Promise(() => {}))
    const ws = await setup()
    type('no waiting')
    fireEvent.click(sendBtn())
    expect(JSON.parse(ws.sent[0])).toEqual({ type: 'user.text', payload: { text: 'no waiting' } })
    expect(screen.getAllByText(en.common.loading)).toHaveLength(3)
  })

  // [F1224-287]
  it('refetches today after a runtime result', async () => {
    const ws = await setup()
    await screen.findAllByText(en.today.empty)
    expect(todayCalls()).toBe(1)
    frame(ws, 'runtime.step', { turn: 1 })
    expect(todayCalls()).toBe(1)
    frame(ws, 'runtime.result', { status: 'completed', text: 'done' })
    await waitFor(() => expect(todayCalls()).toBe(2))
  })

  // [F1224-287]
  it('also refetches after a failed run', async () => {
    const ws = await setup()
    await screen.findAllByText(en.today.empty)
    frame(ws, 'runtime.result', { status: 'failed', error_code: 'model_error' })
    await waitFor(() => expect(todayCalls()).toBe(2))
  })

  // [F1224-287] an answer that was requested before the run must not count
  it('starts a new request when a result arrives during the first load', async () => {
    answerToday(() => new Promise(() => {}))
    const ws = await setup()
    frame(ws, 'runtime.result', { status: 'completed', text: 'done' })
    await waitFor(() => expect(todayCalls()).toBe(2))
  })

  // [F1224-287]
  it('fetches again when the page is reopened within the stale time', async () => {
    const client = appClient()
    const first = renderChat(client)
    await screen.findAllByText(en.today.empty)
    first.unmount()
    renderChat(client)
    await waitFor(() => expect(todayCalls()).toBe(2))
  })

  // [F1224-287]
  it('fetches again when the window gets focus', async () => {
    renderChat()
    await screen.findAllByText(en.today.empty)
    expect(todayCalls()).toBe(1)
    act(() => {
      window.dispatchEvent(new Event('focus'))
    })
    await waitFor(() => expect(todayCalls()).toBe(2))
  })

  // [F1209-36]
  it('every presence i18n key exists in both locales', () => {
    const flatten = (o: unknown, prefix: string): string[] =>
      typeof o === 'object' && o !== null
        ? Object.entries(o).flatMap(([k, v]) => flatten(v, `${prefix}.${k}`))
        : [prefix]
    const keys = (l: { presence: unknown; nav: { presence: string } }) =>
      [...flatten(l.presence, 'presence'), 'nav.presence'].sort()
    expect(keys(zhTW)).toEqual(keys(en))
    expect(keys(en).length).toBeGreaterThan(20)
  })
})

const LONG = `${'long line <script> & '.repeat(120)}\nlast line`

const card = (over: Partial<ApprovalView> = {}): ApprovalView => ({
  id: 'a1',
  capability: 'create_task',
  capability_version: '1',
  args: { title: 'File taxes', description: LONG },
  target_hash: 'sha256:abc',
  state: 'awaiting',
  created_at: '2026-12-24T00:00:00Z',
  expires_at: '2099-01-01T00:00:00Z',
  decided_at: null,
  task_id: null,
  ...over,
})

const cards = (...list: ApprovalView[]) => {
  actions = () => Promise.resolve({ actions: list })
}

const actionReads = () => vi.mocked(apiFetch).mock.calls.filter(([path]) => path === '/api/runtime/actions').length

// [F1224-323] Cards, the fixed sentence and the state order on the chat page.
describe('ChatView approvals', () => {
  afterEach(async () => {
    await i18next.changeLanguage('en')
  })

  it('shows a waiting card after a reload, with both buttons', async () => {
    cards(card())
    renderChat()
    const article = await screen.findByRole('article')
    expect(within(article).getByRole('button', { name: en.approvals.approve })).toBeEnabled()
    expect(within(article).getByRole('button', { name: en.approvals.reject })).toBeEnabled()
  })

  it('shows WAITING_APPROVAL only while no run is in flight', async () => {
    cards(card())
    const ws = await setup()
    frame(ws, 'presence.state', { state: 'READY' })
    await waitFor(() => expect(visual()).toBe('WAITING_APPROVAL'))
    type('hi')
    fireEvent.click(sendBtn())
    expect(visual()).toBe('READY')
    frame(ws, 'presence.state', { state: 'REASONING' })
    expect(visual()).toBe('REASONING')
    frame(ws, 'runtime.result', { status: 'completed', text: 'ok' })
    expect(visual()).toBe('WAITING_APPROVAL')
  })

  it('keeps connecting, error and disconnected above WAITING_APPROVAL', async () => {
    cards(card())
    renderChat()
    await screen.findByRole('article')
    expect(visual()).toBe('CONNECTING')
    await waitFor(() => expect(FakeWebSocket.instances).toHaveLength(1))
    const ws = FakeWebSocket.instances[0]
    act(() => ws.open())
    expect(visual()).toBe('WAITING_APPROVAL')
    frame(ws, 'runtime.result', { status: 'failed', error_code: 'model_error' })
    expect(visual()).toBe('ERROR')
    act(() => ws.serverClose())
    expect(visual()).toBe('OFFLINE')
  })

  it.each([
    ['past its deadline', card({ expires_at: '2000-01-01T00:00:00Z' })],
    ['already decided', card({ state: 'executed' })],
  ])('does not wait for a card %s', async (_name, one) => {
    cards(one)
    const ws = await setup()
    frame(ws, 'presence.state', { state: 'READY' })
    await screen.findByRole('article')
    expect(visual()).toBe('READY')
  })

  it('replaces the server sentence of a proposal with its own, in both languages, and shows the card', async () => {
    const ws = await setup()
    frame(ws, 'presence.state', { state: 'READY' })
    type('create a task')
    fireEvent.click(sendBtn())
    cards(card())
    frame(ws, 'runtime.result', {
      status: 'completed',
      finish_reason: 'approval_required',
      text: 'Proposed creating the task "File taxes". Nothing is created until the user approves it on screen.',
    })
    const log = screen.getByRole('log')
    expect(within(log).getByText(en.approvals.chatProposed)).toBeInTheDocument()
    expect(document.body.textContent).not.toContain('Proposed creating')
    const article = await screen.findByRole('article')
    expect(article.querySelector('[data-field="title"]')!.textContent).toBe('File taxes')
    expect(article.querySelector('[data-field="description"]')!.textContent).toBe(LONG)
    await act(async () => {
      await i18next.changeLanguage('zh-TW')
    })
    expect(within(log).getByText(zhTW.approvals.chatProposed)).toBeInTheDocument()
    expect(document.body.textContent).not.toContain('Proposed creating')
  })

  it('reads the cards again after every result', async () => {
    const ws = await setup()
    await waitFor(() => expect(actionReads()).toBe(1))
    frame(ws, 'runtime.step', { turn: 1 })
    expect(actionReads()).toBe(1)
    frame(ws, 'runtime.result', { status: 'failed', error_code: 'model_error' })
    await waitFor(() => expect(actionReads()).toBe(2))
  })

  it('shows the answer asked for after a result, not the one already on its way', async () => {
    const answers: ((v: unknown) => void)[] = []
    actions = () => new Promise((resolve) => answers.push(resolve))
    const ws = await setup()
    await waitFor(() => expect(answers).toHaveLength(1))
    frame(ws, 'runtime.result', { status: 'completed', finish_reason: 'approval_required', text: 'x' })
    await waitFor(() => expect(answers).toHaveLength(2))
    await act(async () => {
      answers[1]({ actions: [card()] })
      answers[0]({ actions: [] })
    })
    expect(await screen.findByRole('article')).toBeInTheDocument()
  })
})
