import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { act, fireEvent, render, screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter } from 'react-router-dom'
import i18next from 'i18next'
import { ChatView } from './ChatView'
import type { WebSocketCtor } from './useControlChannel'
import { FakeWebSocket } from './fakeWebSocket'
import { installFakeImageBrowser, type FakeImageBrowser } from '../image/fakeImageBrowser'
import en from '../i18n/en.json'
import zhTW from '../i18n/zh-TW.json'

vi.mock('../lib/api', async () => ({
  ...(await vi.importActual<typeof import('../lib/api')>('../lib/api')),
  apiFetch: vi.fn(),
}))
import { apiFetch } from '../lib/api'

const ctor = FakeWebSocket as unknown as WebSocketCtor
const emptyBlock = { items: [], total: 0, truncated: false }

let browser: FakeImageBrowser
/** What POST /api/presence/images answers; `n` counts from 1. */
let upload: (n: number) => Promise<unknown>
/** What POST /api/presence/sessions answers. */
let session: () => Promise<unknown>
let seq = 0

const lastSocket = () => FakeWebSocket.instances[FakeWebSocket.instances.length - 1]
/** Lets everything that is not held back finish. */
const tick = (ms = 0) =>
  vi.isFakeTimers()
    ? act(() => vi.advanceTimersByTimeAsync(ms))
    : act(() => new Promise<void>((resolve) => setTimeout(resolve, ms)))

async function setup() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: 30_000 } } })
  const view = render(
    <QueryClientProvider client={client}>
      <MemoryRouter>
        <ChatView webSocketCtor={ctor} />
      </MemoryRouter>
    </QueryClientProvider>,
  )
  await tick()
  act(() => lastSocket().open())
  return view
}

function frame(type: string, payload: Record<string, unknown>) {
  act(() => lastSocket().emit({ type, seq: ++seq, payload }))
}
const completed = (text: string, over: Record<string, unknown> = {}) =>
  frame('runtime.result', { status: 'completed', text, ...over })

const textbox = () => screen.getByRole<HTMLTextAreaElement>('textbox')
const type = (text: string) => fireEvent.change(textbox(), { target: { value: text } })
const sendButton = (copy: typeof en = en) => screen.getByRole('button', { name: copy.presence.send })
const send = (text: string) => {
  type(text)
  fireEvent.click(sendButton())
}
const log = () => screen.getByRole('log')

const uploads = () =>
  vi.mocked(apiFetch).mock.calls.filter(([path, init]) => path === '/api/presence/images' && init?.method === 'POST')
const png = (name = 'a.png') => new File(['x'], name, { type: 'image/png' })
/** Chooses files through the attach button's file field. */
async function pick(...files: File[]) {
  await userEvent.setup().upload(document.querySelector<HTMLInputElement>('input[type="file"]') as HTMLInputElement, files)
  await tick()
}

/** Lets files go on the page: the only way to hand it more than one at once. */
async function drop(...files: File[]) {
  fireEvent.drop(document.body, { dataTransfer: { files, types: ['Files'] } })
  await tick()
}

beforeEach(() => {
  localStorage.clear()
  FakeWebSocket.reset()
  seq = 0
  browser = installFakeImageBrowser()
  upload = (n) => Promise.resolve({ image_id: `img-${n}` })
  session = () => Promise.resolve({ id: 'sess-1' })
  vi.mocked(apiFetch).mockReset()
  vi.mocked(apiFetch).mockImplementation((path: string, init?: RequestInit) => {
    if (path === '/api/voice') return Promise.resolve({ enabled: false })
    if (path === '/api/presence/images')
      return init?.method === 'POST' ? upload(uploads().length) : Promise.resolve({ enabled: true })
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
  browser.restore()
  await i18next.changeLanguage('en')
})

describe('ChatView polish', () => {
  // [F1224-670]
  it('keeps the newest entry in view unless the reader scrolled up', async () => {
    await setup()
    const box = log()
    let height = 1000
    Object.defineProperty(box, 'scrollHeight', { configurable: true, get: () => height })
    Object.defineProperty(box, 'clientHeight', { configurable: true, get: () => 300 })
    const scrollTo = (top: number) => {
      box.scrollTop = top
      fireEvent.scroll(box)
    }

    expect(box).toHaveAttribute('tabindex', '0')
    expect(box).toHaveClass('max-h-[60vh]', 'overflow-y-auto')

    completed('first')
    expect(box.scrollTop).toBe(1000)

    scrollTo(100)
    completed('second')
    expect(box.scrollTop).toBe(100)

    send('mine')
    expect(box.scrollTop).toBe(1000)
    completed('third')

    scrollTo(700)
    completed('fourth')
    expect(box.scrollTop).toBe(1000)

    // 39 from the bottom still counts as the bottom, 40 does not
    scrollTo(661)
    completed('fifth')
    expect(box.scrollTop).toBe(1000)
    scrollTo(660)
    completed('sixth')
    expect(box.scrollTop).toBe(660)

    // a thumbnail that loads makes the content taller
    scrollTo(700)
    await pick(png())
    send('with a picture')
    completed('seventh')
    const thumbnail = within(box).getByRole('img', { name: en.image.sentAlt })
    height = 1100
    fireEvent.load(thumbnail)
    expect(box.scrollTop).toBe(1100)

    scrollTo(100)
    height = 1200
    fireEvent.load(thumbnail)
    expect(box.scrollTop).toBe(100)
  })

  // [F1224-671]
  it('keeps the error lamp until the next action', async () => {
    await setup()
    const lamp = () => screen.getByRole('status', { name: en.presence.core.label }).getAttribute('data-visual')
    const ready = () => frame('presence.state', { state: 'READY' })
    const fail = () => {
      send('broken')
      frame('runtime.result', { status: 'failed', error_code: 'model_error' })
      ready()
    }

    ready()
    send('first')
    frame('runtime.result', { status: 'rejected', error_code: 'busy' })
    expect(lamp()).toBe('READY')

    completed('A1', { turn_id: 't1', can_reanswer: true })
    fail()
    expect(lamp()).toBe('ERROR')
    frame('presence.state', { state: 'REASONING' })
    expect(lamp()).toBe('ERROR')
    ready()
    send('next')
    expect(lamp()).toBe('READY')
    completed('A2')

    // asking again
    fail()
    fireEvent.click(screen.getByRole('button', { name: en.presence.reanswer.button }))
    expect(lamp()).toBe('READY')
    completed('A1 again', { turn_id: 't1', retry: true })

    // a new conversation
    fail()
    expect(lamp()).toBe('ERROR')
    fireEvent.click(screen.getByRole('button', { name: en.presence.newConversation }))
    expect(lamp()).toBe('CONNECTING')
    await tick()
    act(() => lastSocket().open())
    ready()

    // a dropped line, with no question waiting
    fail()
    expect(lamp()).toBe('ERROR')
    act(() => lastSocket().serverClose())
    expect(lamp()).toBe('CONNECTING')
  })

  // [F1224-672]
  it('says why an over-long message cannot be sent', async () => {
    const locales: [string, typeof en][] = [
      ['en', en],
      ['zh-TW', zhTW],
    ]
    for (const [language, copy] of locales) {
      await i18next.changeLanguage(language)
      FakeWebSocket.reset()
      const view = await setup()
      const sentence = () => screen.queryByText(copy.presence.tooLong)
      const count = () => screen.queryByText(copy.presence.tooLongCount.replace('{{count}}', '4,001'))
      const fits = () => {
        expect(sentence()).toBeNull()
        expect(count()).toBeNull()
        expect(textbox()).not.toHaveAttribute('aria-invalid')
        expect(textbox()).not.toHaveAttribute('aria-describedby')
      }

      type('a'.repeat(4000))
      fits()
      // the line is there before it has anything to say, so that it is announced
      const region = () =>
        screen.getAllByRole('status').filter((el) => el.textContent === copy.presence.tooLong)

      type('a'.repeat(4001))
      expect(region()).toHaveLength(1)
      expect(count()?.closest('[aria-hidden="true"]')).not.toBeNull()
      expect(count()?.closest('[role="status"]')).toBeNull()
      expect(textbox()).toHaveAttribute('aria-invalid', 'true')
      expect(textbox()).toHaveAccessibleDescription(copy.presence.tooLong)
      expect(sendButton(copy)).toBeDisabled()

      type('a'.repeat(4000))
      fits()
      expect(sendButton(copy)).toBeEnabled()

      // counted by characters, not by UTF-16 units
      type('\u{1F600}'.repeat(4000))
      fits()
      type('\u{1F600}'.repeat(4001))
      expect(count()).not.toBeNull()
      view.unmount()
    }
  })

  // [F1224-673]
  it('tells what happened for every code it knows', async () => {
    // [F1224-677]
    expect(zhTW.notice.job['daily-review-reminder']).toBe('早上的提醒')
    expect(en.notice.job['daily-review-reminder']).toBe('The morning reminder')

    const locales: [string, typeof en][] = [
      ['en', en],
      ['zh-TW', zhTW],
    ]
    for (const [language, copy] of locales) {
      await i18next.changeLanguage(language)
      FakeWebSocket.reset()
      const view = await setup()
      const ask = (question: string) => {
        type(question)
        fireEvent.click(sendButton(copy))
      }
      const codes: [string, string, string][] = [
        ['failed', 'runtime_error', copy.presence.error.runtime_error],
        ['failed', 'model_refused', copy.presence.error.model_refused],
        ['rejected', 'rate_limited', copy.presence.error.rate_limited],
      ]
      for (const [status, code, line] of codes) {
        ask(code)
        frame('runtime.result', { status, error_code: code, text: 'sk-SECRET raw boom' })
        expect(within(log()).getByText(line)).toBeInTheDocument()
      }
      expect(within(log()).queryByText(copy.presence.error.generic)).toBeNull()

      ask('q')
      completed('A1', { turn_id: 't1', can_reanswer: true })
      const again = () => screen.getByRole('button', { name: copy.presence.reanswer.button })
      fireEvent.click(again())
      frame('runtime.result', { status: 'rejected', error_code: 'rate_limited', turn_id: 't1', retry: true })
      expect(within(log()).getByText(copy.presence.reanswer.tooFast)).toBeInTheDocument()
      expect(within(log()).getByText('A1')).toBeInTheDocument()
      expect(again()).toBeEnabled()
      expect(document.body.textContent).not.toContain('sk-SECRET')
      view.unmount()
    }
  })

  // [F1224-675]
  it('drops the message about a newer image when the older one comes back', async () => {
    const fail = () => frame('runtime.result', { status: 'failed', error_code: 'model_error' })
    const thumbnail = () => screen.getByRole('img', { name: en.image.previewAlt })

    upload = (n) => (n === 2 ? Promise.reject(new Error('down')) : Promise.resolve({ image_id: `img-${n}` }))
    const first = await setup()
    await pick(png())
    const sentFirst = thumbnail().getAttribute('src')
    send('about A')
    await drop(png('b.png'), png('b2.png'))
    expect(screen.getByText(en.image.failed)).toBeInTheDocument()
    expect(screen.getByText(en.image.onlyOne)).toBeInTheDocument()
    fail()
    expect(thumbnail()).toHaveAttribute('src', sentFirst)
    expect(screen.queryByText(en.image.failed)).toBeNull()
    expect(screen.queryByText(en.image.onlyOne)).toBeNull()
    first.unmount()

    // a newer image that did upload stays, and so does what was said about it
    FakeWebSocket.reset()
    await setup()
    await pick(png())
    const older = thumbnail().getAttribute('src')
    send('about A again')
    await drop(png('c.png'), png('c2.png'))
    const newer = thumbnail().getAttribute('src')
    expect(newer).not.toBe(older)
    fail()
    expect(thumbnail()).toHaveAttribute('src', newer)
    expect(screen.getByText(en.image.onlyOne)).toBeInTheDocument()
  })
})
