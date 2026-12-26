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
})
