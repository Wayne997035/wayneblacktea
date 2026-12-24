import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { act, fireEvent, render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter } from 'react-router-dom'
import i18next from 'i18next'
import type { ReactNode } from 'react'
import { ChatView } from './ChatView'
import type { WebSocketCtor } from './useControlChannel'
import { FakeWebSocket } from './fakeWebSocket'
import { installFakeVoiceBrowser, type FakeVoiceBrowser } from '../voice/fakeVoiceBrowser'
import en from '../i18n/en.json'
import zhTW from '../i18n/zh-TW.json'

vi.mock('../lib/api', async () => ({
  ...(await vi.importActual<typeof import('../lib/api')>('../lib/api')),
  apiFetch: vi.fn(),
}))
import { apiFetch } from '../lib/api'

const ctor = FakeWebSocket as unknown as WebSocketCtor
const emptyBlock = { items: [], total: 0, truncated: false }

let browser: FakeVoiceBrowser
/** What GET /api/voice answers. */
let voiceEnabled: () => Promise<unknown>
/** What POST /api/voice/transcriptions answers. */
let transcription: () => Promise<unknown>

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

const renderChat = () => render(<ChatView webSocketCtor={ctor} />, { wrapper })

async function setup() {
  const view = renderChat()
  await tick()
  act(() => lastSocket().open())
  return view
}

const textbox = () => screen.getByRole<HTMLTextAreaElement>('textbox')
const mic = (name: string = en.voice.start) => screen.getByRole('button', { name })
const queryMic = () => screen.queryByRole('button', { name: en.voice.start })
const lamps = () => screen.queryAllByText(en.voice.listening)

async function press(name?: string) {
  fireEvent.click(mic(name))
  await tick()
}

/** The microphone hears a voice, or nothing, for a while. */
async function sound(level: number, ms: number) {
  browser.level = level
  await tick(ms)
}

/** One spoken segment: a second of voice, then enough silence to end it. */
async function utter(level = 0.5) {
  await sound(level, 1000)
  await sound(0, 1600)
}

async function say(text: string) {
  transcription = () => Promise.resolve({ text })
  await utter()
}

const transcriptions = () =>
  vi.mocked(apiFetch).mock.calls.filter(([path]) => path.startsWith('/api/voice/transcriptions'))

const sent = () => lastSocket().sent.map((raw) => JSON.parse(raw) as Record<string, unknown>)
const bubbles = () =>
  Array.from(document.querySelectorAll('[data-role="user"]'), (el) => el.textContent?.replace(`${en.presence.you}: `, ''))

function type(text: string) {
  fireEvent.change(textbox(), { target: { value: text } })
}

/** Sends the way the keyboard does: the send button may be something else during a run. */
function enter(text: string) {
  type(text)
  fireEvent.keyDown(textbox(), { key: 'Enter' })
}

let seq = 0
function frame(type: string, payload: Record<string, unknown>) {
  act(() => lastSocket().emit({ type, seq: ++seq, payload }))
}

async function reply(over: Record<string, unknown> = {}) {
  frame('runtime.result', {
    status: 'completed',
    finish_reason: 'stop',
    text: 'A1',
    turn_id: 't1',
    model: 'claude-haiku-5-5',
    can_reanswer: true,
    ...over,
  })
  await tick()
}

beforeEach(() => {
  vi.useFakeTimers()
  localStorage.clear()
  FakeWebSocket.reset()
  browser = installFakeVoiceBrowser()
  voiceEnabled = () => Promise.resolve({ enabled: true })
  transcription = () => Promise.resolve({ text: '' })
  seq = 0
  vi.mocked(apiFetch).mockReset()
  vi.mocked(apiFetch).mockImplementation((path: string) => {
    if (path === '/api/voice') return voiceEnabled()
    if (path.startsWith('/api/voice/transcriptions')) return transcription()
    if (path === '/api/presence/sessions') return Promise.resolve({ id: 'sess-1' })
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
  browser.restore()
  await i18next.changeLanguage('en')
})

describe('ChatView voice', () => {
  // [F1224-510]
  it('button appears only when available', async () => {
    const off: (() => void)[] = [
      () => (voiceEnabled = () => Promise.resolve({ enabled: false })),
      () => (voiceEnabled = () => Promise.reject(new Error('down'))),
      () => Object.defineProperty(window, 'MediaRecorder', { configurable: true, value: undefined }),
    ]
    for (const breakIt of off) {
      voiceEnabled = () => Promise.resolve({ enabled: true })
      breakIt()
      const view = await setup()
      expect(queryMic()).toBeNull()
      expect(screen.queryByRole('alert')).toBeNull()
      expect(browser.asked).toHaveLength(0)
      view.unmount()
    }

    browser.restore()
    browser = installFakeVoiceBrowser()
    voiceEnabled = () => Promise.resolve({ enabled: true })
    for (const copy of [en, zhTW]) {
      await act(() => i18next.changeLanguage(copy === en ? 'en' : 'zh-TW'))
      FakeWebSocket.reset()
      const view = renderChat()
      await tick()
      const button = mic(copy.voice.start)
      expect(button).toBeDisabled()
      expect(textbox().compareDocumentPosition(button)).toBe(Node.DOCUMENT_POSITION_FOLLOWING)
      const send = screen.getByRole('button', { name: copy.presence.send })
      expect(button.compareDocumentPosition(send)).toBe(Node.DOCUMENT_POSITION_FOLLOWING)
      act(() => lastSocket().open())
      expect(button).toBeEnabled()
      view.unmount()
    }
  })

  // [F1224-510] real timers: user-event hangs under fake ones
  it('toggles with the keyboard and keeps the focus', async () => {
    vi.useRealTimers()
    const user = userEvent.setup()
    renderChat()
    await waitFor(() => expect(FakeWebSocket.instances).toHaveLength(1))
    act(() => lastSocket().open())
    const button = await screen.findByRole('button', { name: en.voice.start })
    const icon = () => {
      expect(button.querySelector('svg.lucide-mic')).not.toBeNull()
      expect(button.querySelector('svg.lucide-mic-off')).toBeNull()
    }
    icon()

    button.focus()
    await user.keyboard('{Enter}')
    await waitFor(() => expect(browser.tracks).toHaveLength(1))
    expect(browser.tracks[0].readyState).toBe('live')
    expect(button).toHaveAccessibleName(en.voice.stop)
    expect(button).toHaveFocus()
    expect(button).toBeEnabled()
    icon()

    await user.keyboard(' ')
    expect(browser.tracks[0].stopCalls).toBeGreaterThan(0)
    expect(button).toHaveAccessibleName(en.voice.start)
    expect(button).toHaveFocus()
    expect(button).toBeEnabled()
    icon()
  })

  // [F1224-511]
  it('lamp stays in view while listening', async () => {
    const view = await setup()
    const root = view.container.firstElementChild as HTMLElement
    browser.permission = 'hold'
    await press()
    expect(lamps()).toHaveLength(0)

    await act(async () => browser.allow())
    await tick()
    expect(lamps()).toHaveLength(1)
    let bar: HTMLElement | null = lamps()[0]
    while (bar && bar.style.position !== 'fixed') bar = bar.parentElement
    expect(bar).not.toBeNull()
    expect(root.style.paddingBottom).toBe('128px')

    act(() => browser.tracks[0].mute())
    expect(lamps()).toHaveLength(0)

    await press(en.voice.stop)
    expect(lamps()).toHaveLength(0)
    expect(root.style.paddingBottom).toBe('')
  })

  // [F1224-512]
  it('same path as typing', async () => {
    await setup()
    enter('今天進度')
    await reply()
    await press()
    type('打到一半')
    await say('今天進度')

    expect(sent()).toHaveLength(2)
    expect(sent()[1]).toEqual(sent()[0])
    expect(bubbles()).toEqual(['今天進度', '今天進度'])
    expect(textbox().value).toBe('打到一半')
  })

  // [F1224-512]
  it('nothing to send', async () => {
    await setup()
    await press()
    await say('')
    expect(transcriptions()).toHaveLength(1)
    expect(sent()).toHaveLength(0)
    expect(bubbles()).toEqual([])
    expect(screen.queryByRole('alert')).toBeNull()

    transcription = () => Promise.reject(new Error('502'))
    await utter()
    expect(screen.getByRole('alert')).toHaveTextContent(en.voice.failed)
    expect(lamps()).toHaveLength(1)
    expect(sent()).toHaveLength(0)

    await say('再一次')
    expect(sent()).toHaveLength(1)
    expect(screen.queryByText(en.voice.failed)).toBeNull()
  })

  // [F1224-513]
  it('keeps speech heard during a run', async () => {
    await setup()
    enter('今天進度')
    expect(mic()).toBeEnabled()
    await press()
    expect(lamps()).toHaveLength(1)

    await say('再加一件')
    expect(sent()).toHaveLength(1)
    expect(textbox().value).toBe('再加一件')
    await say('還有這個')
    expect(sent()).toHaveLength(1)
    expect(textbox().value).toBe('再加一件\n還有這個')

    await reply()
    expect(screen.getByText('A1')).toBeInTheDocument()
    expect(textbox().value).toBe('再加一件\n還有這個')
  })
})
