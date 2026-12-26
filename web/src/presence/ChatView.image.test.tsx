import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { act, fireEvent, render, screen } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter } from 'react-router-dom'
import i18next from 'i18next'
import type { ReactNode } from 'react'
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
/** What GET /api/presence/images answers. */
let imagesEnabled: () => Promise<unknown>
/** What POST /api/presence/images answers; `n` counts from 1. */
let upload: (n: number) => Promise<unknown>

const lastSocket = () => FakeWebSocket.instances[FakeWebSocket.instances.length - 1]
/** Lets everything that is not held back finish. */
const tick = () =>
  vi.isFakeTimers()
    ? act(() => vi.advanceTimersByTimeAsync(0))
    : act(() => new Promise<void>((resolve) => setTimeout(resolve, 0)))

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
const attachButton = (copy = en) => screen.getByRole('button', { name: copy.image.attach })
const queryAttachButton = () => screen.queryByRole('button', { name: en.image.attach })
const uploads = () =>
  vi.mocked(apiFetch).mock.calls.filter(([path, init]) => path === '/api/presence/images' && init?.method === 'POST')

const png = (name = 'a.png') => new File(['x'], name, { type: 'image/png' })

/** False: the page took the event for itself. */
async function paste(files: File[], text = '') {
  const passed = fireEvent.paste(textbox(), {
    clipboardData: { files, getData: (type: string) => (type === 'text/plain' ? text : '') },
  })
  await tick()
  return passed
}

/** Drags over the page and lets go; the two results are as `paste`'s. */
async function drop(files: File[], types = ['Files']) {
  const dataTransfer = { files, types }
  const over = fireEvent.dragOver(document.body, { dataTransfer })
  const dropped = fireEvent.drop(document.body, { dataTransfer })
  await tick()
  return [over, dropped]
}

beforeEach(() => {
  localStorage.clear()
  FakeWebSocket.reset()
  browser = installFakeImageBrowser()
  imagesEnabled = () => Promise.resolve({ enabled: true })
  upload = (n) => Promise.resolve({ image_id: `img-${n}` })
  vi.mocked(apiFetch).mockReset()
  vi.mocked(apiFetch).mockImplementation((path: string, init?: RequestInit) => {
    if (path === '/api/presence/images') return init?.method === 'POST' ? upload(uploads().length) : imagesEnabled()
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
  browser.restore()
  await i18next.changeLanguage('en')
})

describe('ChatView images', () => {
  // [F1224-540]
  it('offers images only when the server can read them', async () => {
    for (const answer of [() => Promise.resolve({ enabled: false }), () => Promise.reject(new Error('down'))]) {
      imagesEnabled = answer
      FakeWebSocket.reset()
      const view = await setup()
      expect(queryAttachButton()).toBeNull()
      await paste([png()])
      expect(await drop([png()])).toEqual([true, true])
      expect(uploads()).toHaveLength(0)
      view.unmount()
    }

    imagesEnabled = () => Promise.resolve({ enabled: true })
    FakeWebSocket.reset()
    renderChat()
    await tick()
    expect(attachButton()).toBeDisabled()
    act(() => lastSocket().open())
    expect(attachButton()).toBeEnabled()
  })
})
