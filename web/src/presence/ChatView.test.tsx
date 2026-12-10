import { beforeEach, describe, expect, it, vi } from 'vitest'
import { act, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { ChatView } from './ChatView'
import type { WebSocketCtor } from './useControlChannel'
import { FakeWebSocket } from './fakeWebSocket'
import en from '../i18n/en.json'
import zhTW from '../i18n/zh-TW.json'

vi.mock('../lib/api', () => ({ apiFetch: vi.fn() }))
import { apiFetch } from '../lib/api'

const ctor = FakeWebSocket as unknown as WebSocketCtor

async function setup() {
  render(<ChatView webSocketCtor={ctor} />)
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
const visual = () => screen.getByRole('status').getAttribute('data-visual')

beforeEach(() => {
  FakeWebSocket.reset()
  seq = 0
  vi.mocked(apiFetch).mockReset()
  vi.mocked(apiFetch).mockResolvedValue({ id: 'sess-1' })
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
    render(<ChatView webSocketCtor={ctor} />)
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
