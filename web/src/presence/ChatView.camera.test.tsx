import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { act, fireEvent, render, screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import i18next from 'i18next'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter } from 'react-router-dom'
import type { ReactNode } from 'react'
import { ChatView } from './ChatView'
import type { WebSocketCtor } from './useControlChannel'
import { FakeWebSocket } from './fakeWebSocket'
import { installFakeImageBrowser, type FakeImageBrowser } from '../image/fakeImageBrowser'
import { installFakeCamera, type FakeCamera } from '../image/fakeCamera'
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

/** The parts of a locale file these tests read; either language. */
type Copy = Pick<typeof en, 'camera' | 'image'>
const cameraButton = (copy: Copy = en) => screen.getByRole('button', { name: copy.camera.open })
const queryCameraButton = () => screen.queryByRole('button', { name: en.camera.open })

async function openCamera() {
  fireEvent.click(cameraButton())
  await tick()
}

const lamp = () => screen.queryByText(en.camera.on)
const dialog = () => screen.queryByRole('dialog', { name: en.camera.open })
const video = () => screen.getByLabelText<HTMLVideoElement>(en.camera.preview)
const captureButton = () => screen.getByRole('button', { name: en.camera.capture })
const queryThumbnail = () => screen.queryByRole('img', { name: en.image.previewAlt })
const uploads = () =>
  vi.mocked(apiFetch).mock.calls.filter(([path, init]) => path === '/api/presence/images' && init?.method === 'POST')
const pngBlobs = () => browser.calls.filter((c) => c.name === 'toBlob' && c.type === 'image/png')

/** The first picture has arrived. */
const showPicture = () => fireEvent.loadedData(video())

async function capture() {
  fireEvent.click(captureButton())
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

afterEach(async () => {
  camera.restore()
  browser.restore()
  await i18next.changeLanguage('en')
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

  // [F1224-552]
  it('captures a photo and attaches it', async () => {
    let view = await setup()
    camera.answer = 'hold'
    await openCamera()
    expect(screen.getByText(en.camera.starting)).toBeInTheDocument()
    expect(captureButton()).toBeDisabled()
    await act(async () => camera.grant())
    expect(screen.queryByText(en.camera.starting)).toBeNull()
    expect(lamp()).toBeInTheDocument()
    expect(video().srcObject).toBe(camera.streams[0])
    expect(captureButton()).toBeDisabled()
    // data without a size is not a picture yet
    camera.width = 0
    showPicture()
    expect(captureButton()).toBeDisabled()
    camera.width = 1280
    showPicture()
    expect(captureButton()).toBeEnabled()

    await capture()
    // the whole frame, as PNG
    expect(pngBlobs()).toEqual([expect.objectContaining({ width: 1280, height: 720 })])
    expect(browser.calls[0]).toEqual(expect.objectContaining({ name: 'drawImage', rect: [0, 0, 1280, 720] }))
    const file = browser.decodes[0].file as File
    expect([file.name, file.type]).toEqual(['photo.png', 'image/png'])
    expect(uploads()).toHaveLength(1)
    expect(queryThumbnail()).toBeInTheDocument()
    expect(dialog()).toBeNull()
    expect(camera.tracks[0].readyState).toBe('ended')
    expect(lamp()).toBeNull()
    expect(cameraButton()).toHaveFocus()
    fireEvent.change(screen.getByRole('textbox'), { target: { value: '這是什麼?' } })
    fireEvent.keyDown(screen.getByRole('textbox'), { key: 'Enter' })
    await tick()
    expect(lastSocket().sent.map((raw) => JSON.parse(raw) as unknown)).toEqual([
      { type: 'user.text', payload: { text: '這是什麼?', image_id: 'img-1' } },
    ])
    view.unmount()

    // two presses before the screen is redrawn take one photo
    camera.answer = 'grant'
    browser.calls = []
    vi.mocked(apiFetch).mockClear()
    view = await setup()
    await openCamera()
    showPicture()
    const button = captureButton()
    await act(async () => {
      fireEvent.click(button)
      fireEvent.click(button)
    })
    await tick()
    expect(pngBlobs()).toHaveLength(1)
    expect(uploads()).toHaveLength(1)
    view.unmount()

    // no picture out of the canvas: stay, say so, and let the next press work
    vi.mocked(apiFetch).mockClear()
    view = await setup()
    await openCamera()
    showPicture()
    browser.blobSizes = [null]
    await capture()
    expect(dialog()).toBeInTheDocument()
    expect(screen.getByRole('alert')).toHaveTextContent(en.camera.failed)
    expect(lamp()).toBeInTheDocument()
    expect(uploads()).toHaveLength(0)
    browser.blobSizes = [1000]
    await capture()
    expect(uploads()).toHaveLength(1)
    expect(dialog()).toBeNull()
    view.unmount()
  })

  // [F1224-553]
  it('turns the camera off on every way out', async () => {
    const closeButton = () => screen.getByRole('button', { name: en.camera.close })
    // focus starts inside the dialog, so that its return to the camera button shows
    const pressClose = () => {
      closeButton().focus()
      fireEvent.click(closeButton())
    }
    // where Esc ends up
    const escape = () => {
      closeButton().focus()
      act(() => (dialog() as HTMLDialogElement).close())
    }
    const setVisibility = (state: DocumentVisibilityState) => {
      Object.defineProperty(document, 'visibilityState', { configurable: true, get: () => state })
      fireEvent(document, new Event('visibilitychange'))
    }
    const hide = () => {
      closeButton().focus()
      setVisibility('hidden')
      Reflect.deleteProperty(document, 'visibilityState')
    }
    const fresh = () => {
      camera.restore()
      camera = installFakeCamera()
      vi.mocked(apiFetch).mockClear()
    }
    const expectOff = (name: string) => {
      for (const track of camera.tracks) {
        expect(track.stops, name).toBeGreaterThan(0)
        expect(track.readyState, name).toBe('ended')
      }
      expect(lamp(), name).toBeNull()
      expect(uploads(), name).toHaveLength(0)
    }
    const expectClosed = (name: string) => {
      expect(dialog(), name).toBeNull()
      expect(cameraButton(), name).toHaveFocus()
    }
    const opensAgain = async (name: string) => {
      const asked = camera.requests.length
      camera.answer = 'grant'
      await openCamera()
      expect(camera.requests, name).toHaveLength(asked + 1)
      expect(lamp(), name).toBeInTheDocument()
    }

    for (const [name, leave] of [
      ['close button', pressClose],
      ['dialog close event', escape],
      ['tab hidden', hide],
    ] as const) {
      for (const waiting of [false, true]) {
        const label = waiting ? `${name} while asking` : name
        fresh()
        const view = await setup()
        camera.answer = waiting ? 'hold' : 'grant'
        await openCamera()
        leave()
        await tick()
        expectClosed(label)
        await act(async () => camera.grant())
        expect(camera.tracks, label).toHaveLength(1)
        expectOff(label)
        await opensAgain(label)
        view.unmount()
      }
    }

    for (const waiting of [false, true]) {
      const label = waiting ? 'page left while asking' : 'page left'
      fresh()
      let view = await setup()
      camera.answer = waiting ? 'hold' : 'grant'
      await openCamera()
      view.unmount()
      await act(async () => camera.grant())
      expect(camera.tracks, label).toHaveLength(1)
      expectOff(label)
      view = await setup()
      await opensAgain(label)
      view.unmount()
    }

    // left while the photo is still being made: it is thrown away
    for (const [name, leave] of [
      ['close button', pressClose],
      ['tab hidden', hide],
      ['page left', null],
    ] as const) {
      const label = `${name} while taking`
      fresh()
      const view = await setup()
      await openCamera()
      showPicture()
      camera.holdPng = true
      await capture()
      if (leave) leave()
      else view.unmount()
      await act(async () => camera.releasePng())
      await tick()
      expectOff(label)
      if (leave) {
        expectClosed(label)
        view.unmount()
      }
    }

    // the app runs in StrictMode, which mounts everything twice
    fresh()
    const view = await setup(true)
    camera.answer = 'hold'
    await openCamera()
    await act(async () => camera.grant())
    expect(lamp()).toBeInTheDocument()
    const live = camera.tracks.filter((track) => track.readyState === 'live')
    expect(live).toHaveLength(1)
    for (const track of camera.tracks) {
      if (track !== live[0]) expect(track.stops).toBeGreaterThan(0)
    }
    expect(video().srcObject).toBe(camera.streams[camera.tracks.indexOf(live[0])])
    showPicture()
    await capture()
    expect(uploads()).toHaveLength(1)
    expect(queryThumbnail()).toBeInTheDocument()
    expect(dialog()).toBeNull()
    for (const track of camera.tracks) expect(track.readyState).toBe('ended')
    view.unmount()
  })

  // [F1224-553] With Esc the browser closes the dialog first and says so a moment later.
  it('throws the photo away when Esc has already closed the dialog', async () => {
    const view = await setup()
    await openCamera()
    showPicture()
    camera.holdPng = true
    await capture()
    const closing = dialog() as HTMLDialogElement
    closing.removeAttribute('open')
    await act(async () => camera.releasePng())
    expect(uploads()).toHaveLength(0)

    fireEvent(closing, new Event('close'))
    await tick()
    expect(camera.tracks[0].stops).toBeGreaterThan(0)
    expect(uploads()).toHaveLength(0)
    expect(cameraButton()).toHaveFocus()
    view.unmount()
  })

  // [F1224-554] The photo button goes away with the camera; focus must not go with it.
  it('keeps the focus in the dialog when the camera stops by itself', async () => {
    const view = await setup()
    await openCamera()
    showPicture()
    screen.getByRole('button', { name: en.camera.capture }).focus()

    act(() => camera.tracks[0].change('ended', { readyState: 'ended' }))

    expect(screen.queryByRole('button', { name: en.camera.capture })).toBeNull()
    expect(screen.getByRole('heading', { name: en.camera.open })).toHaveFocus()
    view.unmount()
  })

  // [F1224-554]
  it('says why the camera is not available', async () => {
    const cases: [string, string][] = [
      ['NotAllowedError', en.camera.permissionDenied],
      ['SecurityError', en.camera.permissionDenied],
      ['NotFoundError', en.camera.notFound],
      ['NotReadableError', en.camera.failed],
      ['the track ends', en.camera.ended],
    ]
    for (const [name, message] of cases) {
      const ends = name === 'the track ends'
      camera.answer = ends ? 'grant' : { refuse: name }
      const view = await setup()
      await openCamera()
      if (ends) {
        const track = camera.tracks[camera.tracks.length - 1]
        act(() => track.change('ended', { readyState: 'ended' }))
      }
      expect(screen.getByRole('alert'), name).toHaveTextContent(message)
      expect(lamp(), name).toBeNull()
      expect(screen.queryByText(en.camera.starting), name).toBeNull()
      expect(screen.queryByRole('button', { name: en.camera.capture }), name).toBeNull()

      fireEvent.click(screen.getByRole('button', { name: en.camera.close }))
      camera.answer = 'grant'
      await openCamera()
      expect(lamp(), name).toBeInTheDocument()
      expect(screen.queryByRole('alert'), name).toBeNull()
      view.unmount()
    }
  })

  // [F1224-554]
  it('names every control', async () => {
    const user = userEvent.setup()
    for (const copy of [en, zhTW] as Copy[]) {
      await act(() => i18next.changeLanguage(copy === en ? 'en' : 'zh-TW'))
      const view = await setup()
      cameraButton(copy).focus()
      await user.keyboard('{Enter}')
      await tick()
      const opened = screen.getByRole('dialog', { name: copy.camera.open })
      // on the title, so that a second Enter does not close what the first opened
      expect(within(opened).getByRole('heading', { name: copy.camera.open })).toHaveFocus()
      await user.keyboard('{Enter}')
      expect(opened).toBeInTheDocument()
      const picture = within(opened).getByLabelText<HTMLVideoElement>(copy.camera.preview)
      expect(picture.tagName).toBe('VIDEO')
      expect(within(opened).getByRole('status')).toHaveTextContent(copy.camera.on)
      expect(within(opened).getByRole('button', { name: copy.camera.close })).toHaveClass('min-h-11')
      fireEvent.loadedData(picture)
      const take = within(opened).getByRole('button', { name: copy.camera.capture })
      expect(take).toHaveClass('min-h-11')
      await user.tab()
      expect(take).toHaveFocus()
      await user.keyboard('{Enter}')
      await tick()
      expect(screen.queryByRole('dialog')).toBeNull()
      expect(screen.getByRole('img', { name: copy.image.previewAlt })).toBeInTheDocument()
      view.unmount()
    }
  })
})
