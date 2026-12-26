import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { act, fireEvent, render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter } from 'react-router-dom'
import i18next from 'i18next'
import type { ReactNode } from 'react'
import { ChatView } from './ChatView'
import type { WebSocketCtor } from './useControlChannel'
import { FakeWebSocket } from './fakeWebSocket'
import { installFakeImageBrowser, type FakeImageBrowser } from '../image/fakeImageBrowser'
import { installFakeVoiceBrowser, type FakeVoiceBrowser } from '../voice/fakeVoiceBrowser'
import en from '../i18n/en.json'
import zhTW from '../i18n/zh-TW.json'

vi.mock('../lib/api', async () => ({
  ...(await vi.importActual<typeof import('../lib/api')>('../lib/api')),
  apiFetch: vi.fn(),
}))
import { ApiError, apiFetch } from '../lib/api'

const ctor = FakeWebSocket as unknown as WebSocketCtor
const emptyBlock = { items: [], total: 0, truncated: false }

let browser: FakeImageBrowser
/** What GET /api/presence/images answers. */
let imagesEnabled: () => Promise<unknown>
/** What POST /api/presence/images answers; `n` counts from 1. */
let upload: (n: number) => Promise<unknown>
/** Speech is off unless a test turns it on. */
let voice: FakeVoiceBrowser | null
let voiceEnabled: () => Promise<unknown>
let transcription: () => Promise<unknown>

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
/** The parts of a locale file these tests read; either language. */
type Copy = Pick<typeof en, 'image' | 'presence'>
const lastOf = <T,>(list: ArrayLike<T>): T => list[list.length - 1]

const attachButton = (copy: Copy = en) =>screen.getByRole('button', { name: copy.image.attach })
const queryAttachButton = () => screen.queryByRole('button', { name: en.image.attach })
const uploads = () =>
  vi.mocked(apiFetch).mock.calls.filter(([path, init]) => path === '/api/presence/images' && init?.method === 'POST')

const png = (name = 'a.png') => new File(['x'], name, { type: 'image/png' })
const thumbnail = (copy: Copy = en) =>screen.getByRole('img', { name: copy.image.previewAlt })
const queryThumbnail = () => screen.queryByRole('img', { name: en.image.previewAlt })
/** The line about the attachment; the page has other status lines. */
const imageStatus = () => fileInput().parentElement?.querySelector('[role="status"]') as HTMLElement
const fileInput =() => document.querySelector<HTMLInputElement>('input[type="file"]') as HTMLInputElement

/** Chooses a file through the button's file field. */
async function pick(file: File) {
  await userEvent.setup().upload(fileInput(), file)
  await tick()
}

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
  voice = null
  voiceEnabled = () => Promise.resolve({ enabled: false })
  vi.mocked(apiFetch).mockReset()
  vi.mocked(apiFetch).mockImplementation((path: string, init?: RequestInit) => {
    if (path === '/api/voice') return voiceEnabled()
    if (path.startsWith('/api/voice/transcriptions')) return transcription()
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
  vi.useRealTimers()
  voice?.restore()
  browser.restore()
  await i18next.changeLanguage('en')
})

const sent = () => lastSocket().sent.map((raw) => JSON.parse(raw) as Record<string, unknown>)
const sendButton = (copy: Copy = en) =>screen.getByRole('button', { name: copy.presence.send })
const type = (text: string) => fireEvent.change(textbox(), { target: { value: text } })
const enter = async () => {
  fireEvent.keyDown(textbox(), { key: 'Enter' })
  await tick()
}
const bubble = () => lastOf(document.querySelectorAll<HTMLElement>('[data-role="user"]'))

/** A promise the test settles later. */
function held<T = unknown>() {
  let resolve!: (value: T) => void
  let reject!: (error: unknown) => void
  const promise = new Promise<T>((yes, no) => {
    resolve = yes
    reject = no
  })
  return { promise, resolve, reject }
}

let seq = 0
async function reply(over: Record<string, unknown> = {}) {
  act(() =>
    lastSocket().emit({
      type: 'runtime.result',
      seq: ++seq,
      payload: { status: 'completed', text: 'A1', turn_id: 't1', model: 'claude-haiku-5-5', can_reanswer: true, ...over },
    }),
  )
  await tick()
}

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

  // [F1224-541]
  it('attaches from the button, a paste and a drop', async () => {
    const ways: [string, () => Promise<unknown>][] = [
      ['button', () => pick(png())],
      ['paste', async () => expect(await paste([png()])).toBe(false)],
      ['drop', async () => expect(await drop([png()])).toEqual([false, false])],
    ]
    for (const [name, give] of ways) {
      FakeWebSocket.reset()
      vi.mocked(apiFetch).mockClear()
      const view = await setup()
      await give()
      expect(uploads(), name).toHaveLength(1)
      const [, init] = uploads()[0]
      expect(init?.headers, name).toEqual({ 'Content-Type': 'image/jpeg' })
      expect((init?.body as Blob).type, name).toBe('image/jpeg')
      expect(thumbnail().getAttribute('src'), name).toMatch(/^data:image\//)
      view.unmount()
    }

    FakeWebSocket.reset()
    vi.mocked(apiFetch).mockClear()
    const view = await setup()
    // copied from a document: the text is pasted as usual
    expect(await paste([png()], '一段文字')).toBe(true)
    expect(await drop([], ['text/plain'])).toEqual([true, true])
    expect(uploads()).toHaveLength(0)

    browser.decodes = []
    const first = png('first.png')
    await drop([first, png('second.png')])
    expect(uploads()).toHaveLength(1)
    expect(browser.decodes.map((d) => d.file)).toEqual([first])
    expect(screen.getByText(en.image.onlyOne)).toBeInTheDocument()
    view.unmount()

    // not connected: the page stays where it is and nothing is attached
    FakeWebSocket.reset()
    vi.mocked(apiFetch).mockClear()
    renderChat()
    await tick()
    expect(await drop([png()])).toEqual([false, false])
    await paste([png()])
    expect(uploads()).toHaveLength(0)
  })

  // [F1224-543]
  it('replaces and removes', async () => {
    const view = await setup()
    const first = held()
    upload = (n) => (n === 1 ? first.promise : Promise.resolve({ image_id: `img-${n}` }))
    await drop([png('first.png')])
    const signal = uploads()[0][1]?.signal as AbortSignal
    expect(signal.aborted).toBe(false)

    await drop([png('second.png')])
    expect(signal.aborted).toBe(true)
    const preview = thumbnail().getAttribute('src')
    // the first answer comes late and is not used
    first.resolve({ image_id: 'img-late' })
    await tick()
    expect(thumbnail()).toHaveAttribute('src', preview)
    type('哪一張?')
    await enter()
    expect(sent()[0]).toEqual({ type: 'user.text', payload: { text: '哪一張?', image_id: 'img-2' } })
    await reply()

    await drop([png()])
    fireEvent.click(screen.getByRole('button', { name: en.image.remove }))
    expect(queryThumbnail()).toBeNull()
    expect(screen.queryByRole('button', { name: en.image.remove })).toBeNull()
    expect(attachButton()).toHaveFocus()
    type('沒有圖')
    await enter()
    expect(sent()[1]).toEqual({ type: 'user.text', payload: { text: '沒有圖' } })
    await reply()

    // the same file twice: the field must have been emptied in between
    vi.mocked(apiFetch).mockClear()
    const again = png('again.png')
    await pick(again)
    await pick(again)
    expect(uploads()).toHaveLength(2)

    // leaving the page stops the upload
    upload = () => held().promise
    await drop([png()])
    const last = lastOf(uploads())[1]?.signal as AbortSignal
    view.unmount()
    expect(last.aborted).toBe(true)
  })

  // [F1224-545]
  it('says why an image was not attached', async () => {
    await setup()
    const refused = (status: number) => () => Promise.reject(new ApiError(status, `${status}: server words`))
    const cases: [string, () => void, string][] = [
      ['413', () => (upload = refused(413)), en.image.tooLarge],
      ['415', () => (upload = refused(415)), en.image.unsupported],
      ['429', () => (upload = refused(429)), en.image.tooFast],
      ['503', () => (upload = refused(503)), en.image.unavailable],
      ['500', () => (upload = refused(500)), en.image.failed],
      ['no id', () => (upload = () => Promise.resolve({ image_id: '' })), en.image.failed],
      ['cannot decode', () => (browser.decodeFails = true), en.image.unsupported],
      ['too big', () => (browser.blobSizes = [900_001]), en.image.tooLarge],
    ]
    for (const [name, breakIt, message] of cases) {
      upload = () => Promise.resolve({ image_id: 'img-ok' })
      browser.decodeFails = false
      browser.blobSizes = [1000]
      breakIt()
      await drop([png()])
      expect(screen.getByText(message), name).toBeInTheDocument()
      expect(screen.queryByText(/server words/), name).toBeNull()
      expect(queryThumbnail(), name).toBeNull()
      // nothing to wait for any more: the text can be sent alone
      type('打字')
      expect(sendButton(), name).toBeEnabled()
    }

    upload = () => Promise.resolve({ image_id: 'img-ok' })
    browser.blobSizes = [1000]
    await drop([png()])
    expect(screen.queryByText(en.image.tooLarge)).toBeNull()
    expect(thumbnail()).toBeInTheDocument()
  })

  // [F1224-547]
  it('takes the image along when speaking', async () => {
    vi.useFakeTimers()
    voice = installFakeVoiceBrowser()
    let heard = ''
    voiceEnabled = () => Promise.resolve({ enabled: true })
    transcription = () => Promise.resolve({ text: heard })
    const wait = (ms: number) => act(() => vi.advanceTimersByTimeAsync(ms))
    /** One spoken segment: a second of voice, then enough silence to end it. */
    const say = async (text: string) => {
      heard = text
      voice!.level = 0.5
      await wait(1000)
      voice!.level = 0
      await wait(1600)
    }
    const listen = async () => {
      FakeWebSocket.reset()
      localStorage.clear()
      upload = (n) => Promise.resolve({ image_id: `img-${n}` })
      vi.mocked(apiFetch).mockClear()
      const view = await setup()
      fireEvent.click(screen.getByRole('button', { name: en.voice.start }))
      await tick()
      return view
    }
    const text = (value: string, image_id?: string) => ({
      type: 'user.text',
      payload: image_id ? { text: value, image_id } : { text: value },
    })

    let view = await listen()
    await drop([png()])
    await say('這是什麼')
    expect(sent()).toEqual([text('這是什麼', 'img-1')])
    expect(queryThumbnail()).toBeNull()
    // speaking during the run: the joined question keeps the image
    await say('仔細看')
    expect(sent()).toEqual([text('這是什麼', 'img-1'), { type: 'user.interrupt' }, text('這是什麼\n仔細看', 'img-1')])
    view.unmount()

    // a newly attached image wins over the one being asked about
    view = await listen()
    await drop([png()])
    await say('這是什麼')
    await drop([png()])
    await say('換這張')
    expect(lastOf(sent())).toEqual(text('這是什麼\n換這張', 'img-2'))
    view.unmount()

    // the new one is still uploading: the run is left alone, the words are kept
    view = await listen()
    await drop([png()])
    await say('這是什麼')
    upload = () => held().promise
    await drop([png()])
    await say('換這張')
    expect(sent()).toHaveLength(1)
    expect(textbox().value).toBe('換這張')
    view.unmount()

    // nothing running, still uploading: nothing goes without the image
    view = await listen()
    upload = () => held().promise
    await drop([png()])
    await say('這是什麼')
    expect(sent()).toHaveLength(0)
    expect(textbox().value).toBe('這是什麼')
    view.unmount()

    // reading aloud with an image waiting: the button sends
    view = await listen()
    await say('問題')
    await reply({ text: '第一句。第二句。' })
    // one element for both jobs; read by its text, since jsdom's style cloning
    // breaks a second role query after the button's style has changed
    const action = screen.getByRole('button', { name: en.presence.stop })
    await drop([png()])
    expect(action).toHaveTextContent(en.presence.send)
    expect(action).toBeEnabled()
    view.unmount()
  })

  // [F1224-548]
  it('shows that an earlier question had an image', async () => {
    await setup()
    act(() =>
      lastSocket().emit({
        type: 'context.updated',
        seq: ++seq,
        payload: {
          summary: [
            { user: '收據', assistant: 'A1', image: true },
            { user: '沒有圖', assistant: 'A2' },
            { user: '', assistant: 'A3', image: true },
          ],
        },
      }),
    )
    await tick()
    const questions = Array.from(document.querySelectorAll('[data-role="user"]'))
    expect(questions.map((q) => q.textContent)).toEqual([
      `${en.presence.you}: ${en.image.attachedBefore}收據`,
      `${en.presence.you}: 沒有圖`,
      `${en.presence.you}: ${en.image.attachedBefore}`,
    ])
  })

  // [F1224-548]
  it('explains a re-answer that cannot see the image', async () => {
    for (const [code, message] of [
      ['image_expired', en.presence.reanswer.imageExpired],
      ['image_daily_limit', en.presence.reanswer.imageDailyLimit],
      ['image_unavailable', en.presence.reanswer.unavailable],
    ]) {
      FakeWebSocket.reset()
      localStorage.clear()
      const view = await setup()
      type('問題')
      await enter()
      await reply()
      fireEvent.click(screen.getByRole('button', { name: en.presence.reanswer.button }))
      await reply({ status: 'rejected', error_code: code, retry: true })
      expect(screen.getByText(message), code).toBeInTheDocument()
      expect(screen.getByText('A1'), code).toBeInTheDocument()
      view.unmount()
    }
  })

  // [F1224-549]
  it('works from the keyboard', async () => {
    const user = userEvent.setup()
    for (const copy of [en, zhTW]) {
      await act(() => i18next.changeLanguage(copy === en ? 'en' : 'zh-TW'))
      FakeWebSocket.reset()
      const view = await setup()
      const slow = held()
      upload = () => slow.promise
      await drop([png()])
      expect(imageStatus()).toHaveTextContent(copy.image.preparing)
      slow.resolve({ image_id: 'img-k' })
      await tick()
      expect(imageStatus()).toHaveTextContent(copy.image.ready)

      const opened = vi.fn()
      fileInput().addEventListener('click', opened)
      const attach = attachButton(copy)
      const remove = screen.getByRole('button', { name: copy.image.remove })
      attach.focus()
      await user.keyboard('{Enter}')
      await user.keyboard(' ')
      expect(opened).toHaveBeenCalledTimes(2)
      await user.tab()
      expect(remove).toHaveFocus()
      await user.tab()
      expect(textbox()).toHaveFocus()
      await user.tab({ shift: true })
      await user.keyboard('{Enter}')
      expect(attach).toHaveFocus()
      expect(queryThumbnail()).toBeNull()

      upload = () => Promise.reject(new ApiError(500, '500'))
      await drop([png()])
      expect(screen.getByRole('alert')).toHaveTextContent(copy.image.failed)
      view.unmount()
    }
  })

  // [F1224-546]
  it('gives the question back when there is no answer', async () => {
    const fail = () => reply({ status: 'failed', error_code: 'model_error' })
    const fresh = async () => {
      FakeWebSocket.reset()
      localStorage.clear()
      vi.mocked(apiFetch).mockClear()
      upload = (n) => Promise.resolve({ image_id: `img-${n}` })
      return setup()
    }
    const ask = async (text = '這是什麼?') => {
      await drop([png()])
      type(text)
      await enter()
    }

    for (const [name, lose] of [
      ['failed', fail],
      ['daily limit', () => reply({ status: 'rejected', error_code: 'image_daily_limit' })],
      ['disconnect', async () => act(() => lastSocket().serverClose())],
    ] as const) {
      vi.useFakeTimers()
      const view = await fresh()
      await ask()
      const preview = screen.getByRole('img', { name: en.image.sentAlt }).getAttribute('src')
      expect(queryThumbnail(), name).toBeNull()
      await lose()
      expect(textbox().value, name).toBe('這是什麼?')
      expect(thumbnail(), name).toHaveAttribute('src', preview)
      if (name === 'disconnect') {
        await act(() => vi.advanceTimersByTimeAsync(1000))
        act(() => lastSocket().open())
      }
      await enter()
      expect(lastOf(sent()), name).toEqual({ type: 'user.text', payload: { text: '這是什麼?', image_id: 'img-1' } })
      vi.useRealTimers()
      view.unmount()
    }

    // the server no longer has the image: only the words come back
    let view = await fresh()
    await ask()
    await reply({ status: 'rejected', error_code: 'image_expired' })
    expect(textbox().value).toBe('這是什麼?')
    expect(queryThumbnail()).toBeNull()
    view.unmount()

    // something else has been typed meanwhile
    view = await fresh()
    await ask()
    type('別的字')
    await fail()
    expect(textbox().value).toBe('別的字')
    expect(thumbnail()).toBeInTheDocument()
    view.unmount()

    // another image has been attached meanwhile
    view = await fresh()
    await ask()
    await drop([png()])
    const newer = thumbnail().getAttribute('src')
    await fail()
    expect(thumbnail()).toHaveAttribute('src', newer)
    view.unmount()

    // another image is still on its way
    view = await fresh()
    await ask('舊題')
    const slow = held()
    upload = () => slow.promise
    await drop([png()])
    const signal = uploads()[1][1]?.signal as AbortSignal
    await fail()
    expect(textbox().value).toBe('舊題')
    expect(imageStatus()).toHaveTextContent(en.image.preparing)
    expect(queryThumbnail()).toBeNull()
    expect(sendButton()).toBeDisabled()
    await enter()
    expect(sent()).toHaveLength(1)
    expect(signal.aborted).toBe(false)
    slow.resolve({ image_id: 'img-newer' })
    await tick()
    await enter()
    expect(sent()[1]).toEqual({ type: 'user.text', payload: { text: '舊題', image_id: 'img-newer' } })
    view.unmount()

    // the user's own stop gives nothing back
    view = await fresh()
    await ask()
    fireEvent.click(screen.getByRole('button', { name: en.presence.stop }))
    expect(textbox().value).toBe('')
    expect(queryThumbnail()).toBeNull()
    view.unmount()

    // a question without an image behaves as before
    view = await fresh()
    type('沒有圖')
    await enter()
    await fail()
    expect(textbox().value).toBe('')
    view.unmount()

    for (const code of ['image_expired', 'image_unavailable', 'image_daily_limit'] as const) {
      view = await fresh()
      await ask()
      await reply({ status: 'rejected', error_code: code })
      expect(screen.getByText(en.presence.error[code]), code).toBeInTheDocument()
      expect(screen.queryByText(en.presence.error.generic), code).toBeNull()
      view.unmount()
    }
  })

  // [F1224-544]
  it('sends the image with the question', async () => {
    await setup()
    await drop([png()])
    const preview = thumbnail().getAttribute('src')
    type('這張收據多少錢?')
    await enter()
    expect(lastSocket().sent).toEqual([
      '{"type":"user.text","payload":{"text":"這張收據多少錢?","image_id":"img-1"}}',
    ])
    expect(queryThumbnail()).toBeNull()
    expect(textbox().value).toBe('')
    expect(screen.getByRole('img', { name: en.image.sentAlt })).toHaveAttribute('src', preview)
    expect(bubble()).toContainElement(screen.getByRole('img', { name: en.image.sentAlt }))
    expect(bubble()).toHaveTextContent('這張收據多少錢?')

    // the next question has no image
    await reply()
    type('再問一句')
    await enter()
    expect(sent()[1]).toEqual({ type: 'user.text', payload: { text: '再問一句' } })
    await reply()

    // still uploading: nothing can be sent
    const slow = held()
    upload = () => slow.promise
    await drop([png()])
    type('等圖傳完')
    expect(sendButton()).toBeDisabled()
    await enter()
    expect(sent()).toHaveLength(2)
    slow.resolve({ image_id: 'img-slow' })
    await tick()
    expect(sendButton()).toBeEnabled()
    await enter()
    expect(sent()[2]).toEqual({ type: 'user.text', payload: { text: '等圖傳完', image_id: 'img-slow' } })
    await reply()

    // an image alone is a question, in the interface language
    upload = (n) => Promise.resolve({ image_id: `img-${n}` })
    for (const copy of [en, zhTW]) {
      await act(() => i18next.changeLanguage(copy === en ? 'en' : 'zh-TW'))
      await drop([png()])
      type('  ')
      expect(sendButton(copy)).toBeEnabled()
      fireEvent.click(sendButton(copy))
      await tick()
      expect(lastOf(sent())).toEqual({
        type: 'user.text',
        payload: { text: copy.image.defaultQuestion, image_id: expect.any(String) },
      })
      expect(textbox().value).toBe('')
      await reply()
    }
  })
})
