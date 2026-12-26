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
import { fakeVoice, installFakeVoiceBrowser, type FakeVoiceBrowser } from '../voice/fakeVoiceBrowser'
import { toSpeechSegments } from '../voice/speechText'
import { SPEAKING_THRESHOLD } from '../voice/useVoiceChat'
import { DEFAULT_THRESHOLD } from '../voice/endpoint'
import en from '../i18n/en.json'
import zhTW from '../i18n/zh-TW.json'

vi.mock('../lib/api', async () => ({
  ...(await vi.importActual<typeof import('../lib/api')>('../lib/api')),
  apiFetch: vi.fn(),
}))
import { apiFetch } from '../lib/api'

const ctor = FakeWebSocket as unknown as WebSocketCtor
const emptyBlock = { items: [], total: 0, truncated: false }

const THREE = '第一句。第二句。第三句。'

let browser: FakeVoiceBrowser
/** What GET /api/voice answers. */
let voiceEnabled: () => Promise<unknown>
/** What POST /api/voice/transcriptions answers. */
let transcription: () => Promise<unknown>
/** What GET /api/runtime/actions lists. */
let actions: unknown[]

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
const interrupts = () => sent().filter((f) => f.type === 'user.interrupt')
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

/** Lets every queued segment be read to its end. */
function readOut() {
  let count: number
  do {
    count = browser.uttered.length
    act(() => browser.finishSpeech())
  } while (browser.uttered.length > count)
}

/** Sends a question and lets its answer arrive. */
async function exchange(over: Record<string, unknown> = {}) {
  enter('問題')
  await reply(over)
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
  actions = []
  seq = 0
  vi.mocked(apiFetch).mockReset()
  vi.mocked(apiFetch).mockImplementation((path: string) => {
    if (path === '/api/voice') return voiceEnabled()
    if (path.startsWith('/api/voice/transcriptions')) return transcription()
    if (path === '/api/presence/sessions') return Promise.resolve({ id: 'sess-1' })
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

  // [F1224-511] [F1224-747] the bar is part of the composer, which stays in view
  it('lamp stays in view while listening', async () => {
    const view = await setup()
    const root = view.container.firstElementChild as HTMLElement
    browser.permission = 'hold'
    await press()
    expect(lamps()).toHaveLength(0)

    await act(async () => browser.allow())
    await tick()
    expect(lamps()).toHaveLength(1)
    expect(lamps()[0].closest('[data-composer]')).not.toBeNull()
    for (let node: HTMLElement | null = lamps()[0]; node; node = node.parentElement) {
      expect(node.style.position).not.toBe('fixed')
    }
    expect(root.style.paddingBottom).toBe('')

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
    lastSocket().readyState = 3 // [F1224-526] line gone, no close event yet: the run cannot be stopped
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

  // [F1224-514]
  it('speaks results', async () => {
    await setup()
    await press()

    await exchange({ text: '這是**粗體**重點。' })
    expect(browser.spoken()).toEqual(['這是粗體重點。'])
    readOut()

    // asked again: the second version is read, switching between them is silent
    fireEvent.click(screen.getByRole('button', { name: en.presence.reanswer.button }))
    await reply({ retry: true, version: 2, text: '第二版。' })
    expect(browser.spoken()).toEqual(['這是粗體重點。', '第二版。'])
    readOut()
    fireEvent.click(screen.getByRole('button', { name: en.presence.reanswer.previous }))
    fireEvent.click(screen.getByRole('button', { name: en.presence.reanswer.next }))

    await exchange({ status: 'failed', error_code: 'model_error', text: '哨兵' })
    await exchange({ status: 'rejected', error_code: 'busy', text: '哨兵' })
    expect(browser.spoken()).toEqual(['這是粗體重點。', '第二版。'])

    actions = [
      {
        id: 'a1',
        capability: 'create_task',
        args: { title: '買牛奶' },
        target_hash: 'h',
        state: 'awaiting',
        expires_at: new Date(Date.now() + 600_000).toISOString(),
      },
    ]
    await exchange({ finish_reason: 'approval_required', text: '伺服器的提案句。' })
    readOut()
    expect(browser.spoken().slice(2)).toEqual(toSpeechSegments(en.approvals.chatProposed))
    expect(screen.getByRole('button', { name: en.approvals.approve })).toBeInTheDocument()

    const before = sent().length
    await say('同意')
    expect(sent().slice(before)).toEqual([{ type: 'user.text', payload: { text: '同意' } }])
    expect(vi.mocked(apiFetch).mock.calls.filter(([path]) => path.endsWith('/approve'))).toHaveLength(0)
  })

  // [F1224-514]
  it('follows the interface language', async () => {
    for (const [ui, lang, speech] of [
      ['en', 'en', 'en-US'],
      ['zh-TW', 'zh', 'zh-TW'],
    ]) {
      await act(() => i18next.changeLanguage(ui))
      FakeWebSocket.reset()
      vi.mocked(apiFetch).mockClear()
      const view = renderChat()
      await tick()
      act(() => lastSocket().open())
      await press((ui === 'en' ? en : zhTW).voice.start)
      await say('問題')
      expect(transcriptions()[0][0]).toBe(`/api/voice/transcriptions?lang=${lang}`)
      await reply()
      const last = browser.uttered[browser.uttered.length - 1]
      expect([last.text, last.lang, last.voice?.lang]).toEqual(['A1', speech, speech])
      view.unmount()
    }
  })

  // [F1224-514]
  it('primes speech inside the press', async () => {
    await setup()
    await press()
    expect(browser.asked).toHaveLength(1)
    expect(browser.asked[0].map((u) => u.volume)).toEqual([0])
  })

  // [F1224-515]
  it('silent when off', async () => {
    await setup()
    await exchange()
    expect(browser.spoken()).toEqual([])

    await press()
    await press(en.voice.stop)
    await exchange()
    expect(browser.spoken()).toEqual([])

    await press()
    await exchange()
    expect(browser.spoken()).toEqual(['A1'])
  })

  // [F1224-515]
  it('ends speech when the user moves on', async () => {
    const click = (name: string) => fireEvent.click(screen.getByRole('button', { name }))
    const cases: [string, (unmount: () => void) => void][] = [
      ['stop listening', () => click(en.voice.stop)],
      ['next question', () => enter('下一句')],
      ['ask again', () => click(en.presence.reanswer.button)],
      ['new conversation', () => click(en.presence.newConversation)],
      ['unmount', (unmount) => unmount()],
      ['pagehide', () => act(() => void window.dispatchEvent(new Event('pagehide')))],
    ]
    for (const [name, moveOn] of cases) {
      browser.uttered = []
      FakeWebSocket.reset()
      seq = 0
      localStorage.clear()
      const view = await setup()
      await press()
      await exchange({ text: THREE })
      expect(browser.spoken(), name).toEqual(['第一句。'])

      const cancels = browser.cancels
      moveOn(view.unmount)
      await tick()
      expect(browser.cancels, name).toBeGreaterThan(cancels)
      act(() => browser.finishSpeech())
      expect(browser.spoken(), name).toEqual(['第一句。'])
      view.unmount()
    }
  })

  // [F1224-515]
  it('keeps speaking when listening ends by itself', async () => {
    await setup()
    await press()
    await exchange({ text: THREE })
    Object.defineProperty(document, 'visibilityState', { configurable: true, get: () => 'hidden' })
    act(() => void document.dispatchEvent(new Event('visibilitychange')))
    Reflect.deleteProperty(document, 'visibilityState')
    await tick()
    expect(lamps()).toHaveLength(0)

    act(() => browser.finishSpeech())
    expect(browser.spoken()).toEqual(['第一句。', '第二句。'])
  })

  // [F1224-516]
  it('says when there is no voice', async () => {
    await i18next.changeLanguage('zh-TW')
    browser.voices = [fakeVoice('en-US')]
    await setup()
    await press(zhTW.voice.start)
    await exchange()
    expect(screen.getByText(zhTW.voice.noVoice)).toHaveAttribute('role', 'status')
    expect(screen.getByText('A1')).toBeInTheDocument()

    await press(zhTW.voice.stop)
    await press(zhTW.voice.start)
    expect(screen.queryByText(zhTW.voice.noVoice)).toBeNull()
    await exchange({ text: 'A2' })
    expect(screen.queryByText(zhTW.voice.noVoice)).toBeNull()
  })

  // [F1224-516]
  it('says when reading failed', async () => {
    await setup()
    await press()
    await exchange()
    act(() => browser.failSpeech())
    await tick()
    expect(screen.getByText(en.voice.speakFailed)).toHaveAttribute('role', 'status')

    await exchange({ text: 'A2' })
    act(() => browser.finishSpeech())
    await tick()
    expect(screen.queryByText(en.voice.speakFailed)).toBeNull()
  })

  // [F1224-517]
  it('drops echo', async () => {
    for (const finished of [false, true]) {
      FakeWebSocket.reset()
      seq = 0
      localStorage.clear()
      const view = await setup()
      await press()
      await exchange({ text: THREE })
      if (finished) {
        readOut()
        await tick(1000)
      }
      type('打到一半')

      await say('第一句。')
      expect(transcriptions().length).toBeGreaterThan(0)
      expect(sent()).toHaveLength(1)
      expect(bubbles()).toEqual(['問題'])
      expect(textbox().value).toBe('打到一半')
      expect(screen.queryByRole('alert')).toBeNull()

      await say('別的句子')
      expect(sent()).toHaveLength(2)
      view.unmount()
    }
  })

  // [F1224-517]
  it('echo is judged from the start of the segment', async () => {
    let heard: (body: unknown) => void = () => {}
    await setup()
    await press()

    await exchange({ text: '這是剛唸的那句。' })
    readOut()
    await tick(1000)
    transcription = () => new Promise((resolve) => (heard = resolve))
    await utter()
    await tick(5000)
    await act(async () => heard({ text: '這是剛唸的那句。' }))
    expect(sent()).toHaveLength(1)

    await tick(10_000)
    await say('這是剛唸的那句。')
    expect(sent()).toHaveLength(2)
  })

  // [F1224-517]
  it('needs a louder voice while speaking', async () => {
    const between = (DEFAULT_THRESHOLD + SPEAKING_THRESHOLD) / 2
    await setup()
    await press()
    await exchange({ text: THREE })

    await utter(between)
    expect(transcriptions()).toHaveLength(0)

    readOut()
    await tick()
    await utter(between)
    expect(transcriptions()).toHaveLength(1)
  })

  // [F1224-518]
  it('core state order', async () => {
    const visual = () => screen.getByRole('status', { name: en.presence.core.label }).getAttribute('data-visual')
    await setup()
    frame('presence.state', { state: 'READY' })
    expect(visual()).toBe('READY')
    await press()
    expect(visual()).toBe('LISTENING')

    // during a run the server says where it is
    enter('問題')
    expect(visual()).toBe('READY')
    frame('presence.state', { state: 'REASONING' })
    expect(visual()).toBe('REASONING')

    await reply({ text: THREE })
    frame('presence.state', { state: 'READY' })
    expect(visual()).toBe('SPEAKING')
    readOut()
    expect(visual()).toBe('LISTENING')

    actions = [
      {
        id: 'a1',
        capability: 'create_task',
        args: { title: '買牛奶' },
        target_hash: 'h',
        state: 'awaiting',
        expires_at: new Date(Date.now() + 600_000).toISOString(),
      },
    ]
    await exchange({ finish_reason: 'approval_required', text: '' })
    expect(browser.spoken().length).toBeGreaterThan(3)
    expect(visual()).toBe('WAITING_APPROVAL')
    readOut()
    expect(visual()).toBe('WAITING_APPROVAL')

    actions = []
    await exchange({ status: 'failed', error_code: 'model_error' })
    expect(visual()).toBe('ERROR')

    act(() => lastSocket().serverClose())
    frame('presence.state', { state: 'READY' })
    expect(visual()).toBe('CONNECTING')
  })

  // [F1224-519]
  it('says what went wrong and starts again', async () => {
    const lines = [en.voice.permissionDenied, en.voice.micOff, en.voice.failed]
    for (const [name, line] of [
      ['NotAllowedError', en.voice.permissionDenied],
      ['NotFoundError', en.voice.micOff],
    ]) {
      FakeWebSocket.reset()
      const view = await setup()
      browser.permission = name
      await press()
      expect(screen.getByRole('alert'), name).toHaveTextContent(line)
      expect(lamps()).toHaveLength(0)
      expect(mic()).toBeEnabled()

      browser.permission = 'allow'
      await press()
      expect(lamps()).toHaveLength(1)
      expect(screen.queryByText(line)).toBeNull()
      view.unmount()
    }

    FakeWebSocket.reset()
    await setup()
    await press()
    transcription = () => Promise.reject(new Error('502'))
    await utter()
    expect(screen.getByRole('alert')).toHaveTextContent(en.voice.failed)
    await press(en.voice.stop)
    for (const line of lines) expect(screen.queryByText(line)).toBeNull()
  })

  // [F1224-519]
  it('shows that a voice was heard', async () => {
    let heard: (body: unknown) => void = () => {}
    await setup()
    await press()
    transcription = () => new Promise((resolve) => (heard = resolve))
    expect(screen.queryByText(en.voice.hearing)).toBeNull()

    await sound(0.5, 450)
    expect(screen.getByText(en.voice.hearing)).not.toHaveAttribute('role')
    await sound(0, 1600)
    await tick(5000)
    expect(screen.getByText(en.voice.hearing)).toBeInTheDocument()
    await act(async () => heard({ text: '' }))
    expect(screen.queryByText(en.voice.hearing)).toBeNull()
  })

  // [F1224-520]
  it('barge-in while speaking', async () => {
    await setup()
    await press()
    await exchange({ text: THREE })
    expect(browser.spoken()).toEqual(['第一句。'])
    const cancels = browser.cancels
    transcription = () => Promise.resolve({ text: '等一下' })

    // quiet as soon as the voice counts as speech, long before the segment ends
    await sound(0.5, 450)
    expect(browser.cancels).toBeGreaterThan(cancels)
    act(() => browser.finishSpeech())
    expect(browser.spoken()).toEqual(['第一句。'])
    expect(transcriptions()).toHaveLength(0)
    expect(screen.getByText(THREE)).toBeInTheDocument()
    expect(screen.queryByText(en.presence.stopped)).toBeNull()

    await sound(0.5, 500)
    await sound(0, 1600)
    expect(sent().slice(1)).toEqual([{ type: 'user.text', payload: { text: '等一下' } }])
    expect(interrupts()).toHaveLength(0)
  })

  // [F1224-520] the louder voice needed while reading still applies
  it('barge-in while speaking: a quieter sound lets the reading go on', async () => {
    await setup()
    await press()
    await exchange({ text: THREE })
    const cancels = browser.cancels

    await utter((DEFAULT_THRESHOLD + SPEAKING_THRESHOLD) / 2)
    expect(browser.cancels).toBe(cancels)
    act(() => browser.finishSpeech())
    expect(browser.spoken()).toEqual(['第一句。', '第二句。'])
    expect(interrupts()).toHaveLength(0)
  })

  // [F1224-520] cancelling here would also cancel the unlocking utterance
  it('barge-in while speaking: nothing is cancelled when nothing is read', async () => {
    await setup()
    browser.permission = 'hold'
    await press()
    await act(async () => browser.allow())
    await tick()
    const cancels = browser.cancels

    await sound(0.5, 450)
    expect(screen.getByText(en.voice.hearing)).toBeInTheDocument()
    expect(browser.cancels).toBe(cancels)
    expect(interrupts()).toHaveLength(0)
  })

  // [F1224-529] Silent so far, but it would start by itself while the user speaks.
  it('barge-in while speaking: an answer still waiting for its voice is not read', async () => {
    const voices = browser.voices
    browser.voices = []
    await setup()
    await press()
    await exchange({ text: THREE })
    expect(browser.spoken()).toEqual([])

    await sound(0.5, 450)
    expect(screen.getByText(en.voice.hearing)).toBeInTheDocument()
    act(() => browser.loadVoices(voices))
    expect(browser.spoken()).toEqual([])
    expect(screen.getByText(THREE)).toBeInTheDocument()
    expect(interrupts()).toHaveLength(0)
  })

  // [F1224-525]
  it('waits for the user to finish before reading', async () => {
    let heard: (body: unknown) => void = () => {}
    await setup()
    await press()
    enter('問題')
    transcription = () => new Promise((resolve) => (heard = resolve))
    await sound(0.5, 450)
    await reply({ text: '舊回答' })
    expect(screen.getByText('舊回答')).toBeInTheDocument()
    expect(browser.spoken()).toEqual([])

    // a raised threshold would cut the segment here and send it off
    await sound((DEFAULT_THRESHOLD + SPEAKING_THRESHOLD) / 2, 2000)
    expect(transcriptions()).toHaveLength(0)
    await sound(0, 1600)
    expect(transcriptions()).toHaveLength(1)

    await act(async () => heard({ text: '換一題' }))
    await tick()
    expect(sent().slice(1)).toEqual([{ type: 'user.text', payload: { text: '換一題' } }])
    expect(interrupts()).toHaveLength(0)
    expect(browser.spoken()).toEqual([])

    await reply({ text: '新回答' })
    readOut()
    await tick()
    await say('')
    expect(browser.spoken()).toEqual(['新回答'])
  })

  // [F1224-525] two segments: read only after the last one has come to nothing
  it('waits for the user to finish before reading: a held proposal after the last segment', async () => {
    const heard: ((body: unknown) => void)[] = []
    await setup()
    await press()
    enter('問題')
    transcription = () => new Promise((resolve) => heard.push(resolve))
    await sound(0.5, 450)
    await reply({ finish_reason: 'approval_required', text: '伺服器的提案句。' })
    await sound(0, 1600)
    expect(heard).toHaveLength(1)

    await sound(0.5, 1000)
    await act(async () => heard[0]({ text: '' }))
    await tick()
    expect(browser.spoken()).toEqual([])

    await sound(0, 1600)
    expect(heard).toHaveLength(2)
    expect(browser.spoken()).toEqual([])
    await act(async () => heard[1]({ text: '' }))
    await tick()
    readOut()
    expect(browser.spoken()).toEqual(toSpeechSegments(en.approvals.chatProposed))
  })

  // [F1224-525]
  it('waits for the user to finish before reading: dropped when listening stops', async () => {
    await setup()
    await press()
    enter('問題')
    await sound(0.5, 450)
    await reply({ text: '舊回答' })
    await press(en.voice.stop)
    expect(browser.spoken()).toEqual([])

    browser.level = 0
    await press()
    await say('')
    expect(transcriptions().length).toBeGreaterThan(0)
    expect(browser.spoken()).toEqual([])
  })

  // [F1224-521]
  it('barge-in while thinking', async () => {
    let heard: (body: unknown) => void = () => {}
    await setup()
    await press()
    enter('今天進度')
    transcription = () => new Promise((resolve) => (heard = resolve))
    await utter()
    expect(interrupts()).toHaveLength(0)
    expect(screen.getByRole('button', { name: en.presence.stop })).toBeInTheDocument()

    await act(async () => heard({ text: '還有明天的' }))
    await tick()
    expect(sent().map((f) => f.type)).toEqual(['user.text', 'user.interrupt', 'user.text'])
    expect(sent()[2]).toEqual({ type: 'user.text', payload: { text: '今天進度\n還有明天的' } })
    expect(bubbles()).toEqual(['今天進度', '今天進度\n還有明天的'])
    expect(screen.getByText(en.presence.stopped).previousElementSibling?.textContent).toBe(
      `${en.presence.you}: 今天進度`,
    )
    expect(textbox().value).toBe('')

    // sent before the server heard about the stop
    await reply({ text: '舊回答' })
    expect(screen.queryByText('舊回答')).toBeNull()
    frame('runtime.interrupted', { outcome: 'cancelled', proposal: false })
    await reply({ text: '新回答' })
    expect(screen.getByText('新回答')).toBeInTheDocument()
    expect(browser.spoken()).toEqual(['新回答'])
  })

  // [F1224-521]
  it('barge-in while thinking: a second time keeps all three lines', async () => {
    await setup()
    await press()
    enter('今天進度')
    await say('還有明天的')
    await say('後天也是')
    expect(sent()[sent().length - 1]).toEqual({
      type: 'user.text',
      payload: { text: '今天進度\n還有明天的\n後天也是' },
    })
    expect(interrupts()).toHaveLength(2)
  })

  // [F1224-521]
  it('barge-in while thinking: during a re-answer only the new words go', async () => {
    await setup()
    await press()
    await exchange()
    readOut()
    fireEvent.click(screen.getByRole('button', { name: en.presence.reanswer.button }))
    await say('換個問法')
    expect(sent().slice(1)).toEqual([
      { type: 'answer.retry', payload: { turn_id: 't1' } },
      { type: 'user.interrupt' },
      { type: 'user.text', payload: { text: '換個問法' } },
    ])
    expect(screen.getByText('A1')).toBeInTheDocument()
    expect(screen.queryByText(en.presence.stopped)).toBeNull()
  })

  // [F1224-521]
  it('barge-in while thinking: too long to join, only the new words go', async () => {
    await setup()
    await press()
    enter('長'.repeat(3999))
    await say('還有明天的')
    expect(sent()[sent().length - 1]).toEqual({ type: 'user.text', payload: { text: '還有明天的' } })
    expect(interrupts()).toHaveLength(1)
  })

  // [F1224-522] a cough must not cancel an answer that was long in coming
  it('noise keeps the run', async () => {
    const cases: [string, () => Promise<void>][] = [
      [
        'a short sound',
        async () => {
          await sound(0.5, 200)
          await sound(0, 1600)
          expect(transcriptions()).toHaveLength(0)
        },
      ],
      [
        'no words heard',
        async () => {
          await say('')
          expect(transcriptions()).toHaveLength(1)
        },
      ],
      [
        'transcription failed',
        async () => {
          transcription = () => Promise.reject(new Error('502'))
          await utter()
          expect(screen.getByRole('alert')).toHaveTextContent(en.voice.failed)
        },
      ],
      [
        'echo',
        async () => {
          await say('第一句。')
          expect(transcriptions()).toHaveLength(1)
        },
      ],
    ]
    for (const [name, noise] of cases) {
      FakeWebSocket.reset()
      seq = 0
      localStorage.clear()
      vi.mocked(apiFetch).mockClear()
      browser.uttered = []
      const view = await setup()
      await press()
      // the echo needs an earlier answer that is still being read
      if (name === 'echo') await exchange({ text: THREE })
      enter('下一句')
      const before = sent().length
      await noise()

      expect(interrupts(), name).toHaveLength(0)
      expect(screen.getByRole('button', { name: en.presence.stop }), name).toBeInTheDocument()
      expect(sent(), name).toHaveLength(before)
      expect(textbox().value, name).toBe('')

      await reply({ text: '等到了' })
      expect(screen.getByText('等到了'), name).toBeInTheDocument()
      expect(browser.spoken()[browser.spoken().length - 1], name).toBe('等到了')
      view.unmount()
    }
  })

  const stopButton = () => screen.queryByRole('button', { name: en.presence.stop })
  const sendButton = () => screen.queryByRole('button', { name: en.presence.send })
  const clickStop = (detail?: number) =>
    fireEvent.click(screen.getByRole('button', { name: en.presence.stop }), detail ? { detail } : {})

  async function readingAloud() {
    const view = await setup()
    await press()
    await exchange({ text: THREE })
    expect(browser.spoken()).toEqual(['第一句。'])
    return view
  }

  function expectQuiet(cancels: number) {
    expect(browser.cancels).toBeGreaterThan(cancels)
    act(() => browser.finishSpeech())
    expect(browser.spoken()).toEqual(['第一句。'])
    expect(interrupts()).toHaveLength(0)
  }

  // [F1224-523] while reading, stop only ends the sound: the server would drop the turn
  it('stop button', async () => {
    await readingAloud()
    expect(textbox().value).toBe('')
    expect(sendButton()).toBeNull()
    const cancels = browser.cancels

    clickStop(1)
    await tick()
    expectQuiet(cancels)
    expect(screen.getByText(THREE)).toBeInTheDocument()
    expect(screen.queryByText(en.presence.stopped)).toBeNull()
    expect(stopButton()).toBeNull()
    expect(sendButton()).toBeInTheDocument()
    expect(textbox()).not.toHaveFocus()
  })

  // [F1224-523]
  it('stop button: the keyboard gets the focus back in the input', async () => {
    await readingAloud()
    const cancels = browser.cancels
    clickStop()
    await tick()
    expectQuiet(cancels)
    expect(textbox()).toHaveFocus()
  })

  // [F1224-523]
  it('stop button: turns back into send when the reading ends', async () => {
    await readingAloud()
    expect(stopButton()).toBeInTheDocument()
    readOut()
    await tick()
    expect(stopButton()).toBeNull()
    expect(sendButton()).toBeInTheDocument()
  })

  // [F1224-523]
  it('stop button: stays while reading after listening ended by itself', async () => {
    await readingAloud()
    Object.defineProperty(document, 'visibilityState', { configurable: true, get: () => 'hidden' })
    act(() => void document.dispatchEvent(new Event('visibilitychange')))
    Reflect.deleteProperty(document, 'visibilityState')
    await tick()
    expect(lamps()).toHaveLength(0)

    const cancels = browser.cancels
    clickStop(1)
    await tick()
    expectQuiet(cancels)
  })

  // [F1224-523] positive control for the zero interrupts above
  it('stop button: during a run it stops the run', async () => {
    await setup()
    await press()
    enter('問題')
    clickStop(1)
    await tick()
    expect(interrupts()).toHaveLength(1)
  })

  // [F1224-524]
  it('offers send instead of stop once something is typed', async () => {
    await readingAloud()
    type('好')
    expect(stopButton()).toBeNull()
    expect(sendButton()).toBeEnabled()
    type('')
    expect(stopButton()).toBeInTheDocument()
    expect(sendButton()).toBeNull()

    type('好')
    const cancels = browser.cancels
    fireEvent.click(screen.getByRole('button', { name: en.presence.send }), { detail: 1 })
    await tick()
    expect(sent().slice(1)).toEqual([{ type: 'user.text', payload: { text: '好' } }])
    expectQuiet(cancels)
  })
})
