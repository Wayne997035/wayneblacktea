import { beforeEach, describe, expect, it, onTestFinished, vi } from 'vitest'
import { act, fireEvent, render, screen, waitFor } from '@testing-library/react'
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

function wrapper({ children }: { children: ReactNode }) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: 30_000 } } })
  return (
    <QueryClientProvider client={client}>
      <MemoryRouter>{children}</MemoryRouter>
    </QueryClientProvider>
  )
}

const toggle = () => screen.getByRole('button', { name: en.persona.panelToggle })
const follows = (first: Node, second: Node) =>
  (first.compareDocumentPosition(second) & Node.DOCUMENT_POSITION_FOLLOWING) !== 0

beforeEach(() => {
  localStorage.clear()
  FakeWebSocket.reset()
  vi.mocked(apiFetch).mockReset()
  vi.mocked(apiFetch).mockImplementation((path: string) => {
    if (path === '/api/presence/sessions') return Promise.resolve({ id: '11111111-2222-4333-8444-555555555555' })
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

describe('ChatView assistant style panel', () => {
  // [F1224-494] [F1224-741] nothing may follow the composer, so the panel is above the conversation
  it('sits above the conversation', () => {
    render(<ChatView webSocketCtor={ctor} />, { wrapper })
    const send = screen.getByRole('button', { name: en.presence.send })
    expect(follows(toggle(), send)).toBe(true)
    expect(follows(toggle(), screen.getByRole('log'))).toBe(true)
    expect(follows(toggle(), screen.getByText(en.presence.reloadHint))).toBe(true)
    expect(screen.getByRole('log')).not.toContainElement(toggle())
    expect(toggle()).toHaveAttribute('aria-expanded', 'false')
  })

  // [F1224-496]
  it('leaves the conversation alone', async () => {
    let putFails = false
    let server = {
      directness: 0.5,
      humor: 0.5,
      verbosity: 'adaptive',
      initiative: 0.5,
      challenge_level: 0.5,
      context_mode: 'execution',
    }
    const others = vi.mocked(apiFetch).getMockImplementation()!
    vi.mocked(apiFetch).mockImplementation((path: string, init?: RequestInit) => {
      if (path !== '/api/control/persona') return others(path, init)
      if (init?.method !== 'PUT') return Promise.resolve(server)
      if (putFails) return Promise.reject(new Error('refused'))
      server = JSON.parse(String(init.body)) as typeof server
      return Promise.resolve(server)
    })
    Element.prototype.scrollIntoView = () => {}
    onTestFinished(() => void Reflect.deleteProperty(Element.prototype, 'scrollIntoView'))

    render(<ChatView webSocketCtor={ctor} />, { wrapper })
    await waitFor(() => expect(FakeWebSocket.instances).toHaveLength(1))
    const socket = FakeWebSocket.instances[0]
    act(() => socket.open())
    let seq = 0
    const reply = (text: string) =>
      act(() => socket.emit({ type: 'runtime.result', seq: ++seq, payload: { status: 'completed', text } }))
    const write = (text: string) => fireEvent.change(screen.getByRole('textbox'), { target: { value: text } })
    const ask = (text: string) => {
      write(text)
      fireEvent.click(screen.getByRole('button', { name: en.presence.send }))
    }
    ask('first question')
    reply('first answer')
    ask('second question')
    write('half a sentence')

    const transcript = screen.getByRole('log').textContent
    const sent = [...socket.sent]
    const expectUntouched = () => {
      expect(screen.getByRole('log').textContent).toBe(transcript)
      expect(screen.getByRole('textbox')).toHaveValue('half a sentence')
      expect(socket.sent).toEqual(sent)
      expect(socket.closed).toBe(false)
      expect(FakeWebSocket.instances).toHaveLength(1)
    }
    const humor = () => screen.getByRole('slider', { name: en.persona.humor })
    const save = () => fireEvent.click(screen.getByRole('button', { name: en.persona.save }))

    fireEvent.click(toggle())
    await screen.findByRole('slider', { name: en.persona.humor })
    expectUntouched()

    fireEvent.change(humor(), { target: { value: '0.6' } })
    save()
    await screen.findByText(en.persona.saved)
    expectUntouched()

    putFails = true
    fireEvent.change(humor(), { target: { value: '0.7' } })
    save()
    await screen.findByText(en.persona.saveFailed)
    expectUntouched()

    reply('second answer')
    expect(screen.getByText('second answer')).toBeInTheDocument()

    fireEvent.click(screen.getByRole('button', { name: en.presence.newConversation }))
    await waitFor(() => expect(FakeWebSocket.instances).toHaveLength(2))
    expect(screen.queryByText('second answer')).toBeNull()
    expect(toggle()).toHaveAttribute('aria-expanded', 'true')
    expect(humor()).toHaveValue('0.7')
    expect(screen.getByText(en.persona.unsaved)).toBeVisible()
  })
})
