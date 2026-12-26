import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { act, fireEvent, render, screen } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter } from 'react-router-dom'
import type { ReactNode } from 'react'
import { ChatView } from './ChatView'
import type { WebSocketCtor } from './useControlChannel'
import { FakeWebSocket } from './fakeWebSocket'
import { installFakeImageBrowser, type FakeImageBrowser } from '../image/fakeImageBrowser'
import { installFakeCamera, type FakeCamera } from '../image/fakeCamera'
import en from '../i18n/en.json'

vi.mock('../lib/api', async () => ({
  ...(await vi.importActual<typeof import('../lib/api')>('../lib/api')),
  apiFetch: vi.fn(),
}))
import { apiFetch } from '../lib/api'

const ctor = FakeWebSocket as unknown as WebSocketCtor
const emptyBlock = { items: [], total: 0, truncated: false }

let browser: FakeImageBrowser
let camera: FakeCamera
/** What GET /api/presence/images answers. */
let imagesEnabled: boolean

const lastSocket = () => FakeWebSocket.instances[FakeWebSocket.instances.length - 1]
/** Lets everything that is not held back finish. */
const tick = () => act(() => new Promise<void>((resolve) => setTimeout(resolve, 0)))

function wrapper({ children }: { children: ReactNode }) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: 30_000 } } })
  return (
    <QueryClientProvider client={client}>
      <MemoryRouter>{children}</MemoryRouter>
    </QueryClientProvider>
  )
}

const renderChat = (reactStrictMode = false) =>
  render(<ChatView webSocketCtor={ctor} />, { wrapper, reactStrictMode })

async function setup(reactStrictMode = false) {
  FakeWebSocket.reset()
  localStorage.clear()
  const view = renderChat(reactStrictMode)
  await tick()
  act(() => lastSocket().open())
  return view
}

const cameraButton = (copy = en) => screen.getByRole('button', { name: copy.camera.open })
const queryCameraButton = () => screen.queryByRole('button', { name: en.camera.open })

async function openCamera() {
  fireEvent.click(cameraButton())
  await tick()
}

beforeEach(() => {
  browser = installFakeImageBrowser()
  camera = installFakeCamera()
  imagesEnabled = true
  vi.mocked(apiFetch).mockReset()
  vi.mocked(apiFetch).mockImplementation((path: string, init?: RequestInit) => {
    if (path === '/api/voice') return Promise.resolve({ enabled: false })
    if (path === '/api/presence/images')
      return Promise.resolve(init?.method === 'POST' ? { image_id: 'img-1' } : { enabled: imagesEnabled })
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

afterEach(() => {
  camera.restore()
  browser.restore()
})

describe('ChatView camera', () => {
  // [F1224-550]
  it('offers the camera only where it can work', async () => {
    imagesEnabled = false
    let view = await setup()
    expect(queryCameraButton()).toBeNull()
    view.unmount()

    imagesEnabled = true
    camera.removeApi()
    view = await setup()
    // the images themselves are there, only the camera is not
    expect(screen.getByRole('button', { name: en.image.attach })).toBeInTheDocument()
    expect(queryCameraButton()).toBeNull()
    view.unmount()

    camera.restore()
    camera = installFakeCamera()
    FakeWebSocket.reset()
    renderChat()
    await tick()
    expect(cameraButton()).toBeDisabled()
    act(() => lastSocket().open())
    expect(cameraButton()).toBeEnabled()
    await tick()
    expect(camera.requests).toHaveLength(0)

    await openCamera()
    expect(camera.requests).toHaveLength(1)
    expect(camera.requests[0].audio).toBe(false)
    expect(camera.requests[0].video).toEqual({
      facingMode: { ideal: 'environment' },
      width: { ideal: 1920 },
      height: { ideal: 1080 },
    })
  })
})
