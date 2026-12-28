import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { act, fireEvent, render, screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter } from 'react-router-dom'
import i18next from 'i18next'
import type { ReactNode } from 'react'
import { ChatView } from './ChatView'
import type { WebSocketCtor } from './useControlChannel'
import { FakeWebSocket } from './fakeWebSocket'
import { installFakeVoiceBrowser, type FakeVoiceBrowser } from '../voice/fakeVoiceBrowser'
import { toSpeechSegments } from '../voice/speechText'
import en from '../i18n/en.json'
import zhTW from '../i18n/zh-TW.json'

vi.mock('../lib/api', async () => ({
  ...(await vi.importActual<typeof import('../lib/api')>('../lib/api')),
  apiFetch: vi.fn(),
}))
import { apiFetch } from '../lib/api'

const ctor = FakeWebSocket as unknown as WebSocketCtor
const emptyBlock = { items: [], total: 0, truncated: false }

const example = {
  codes: [{ format: 'ean_13', value: '4710088412348' }],
  text: ['淨重 500 g'],
  entities: [{ name: '燕麥片', basis: 'label' }],
  uncertainty: ['有效日期反光,看不清楚'],
}
const nothing = { codes: [], text: [], entities: [], uncertainty: [] }
const only = (part: Record<string, unknown>) => ({ ...nothing, ...part })
const codes = (...values: [string, string][]) => only({ codes: values.map(([format, value]) => ({ format, value })) })

/** Speech is off unless a test turns it on. */
let voice: FakeVoiceBrowser | null
let voiceEnabled: () => Promise<unknown>
const clipboardBefore = Object.getOwnPropertyDescriptor(navigator, 'clipboard')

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

async function setup() {
  FakeWebSocket.reset()
  localStorage.clear()
  const view = render(<ChatView webSocketCtor={ctor} />, { wrapper })
  await tick()
  act(() => lastSocket().open())
  return view
}

let seq = 0
async function frame(type: string, payload: Record<string, unknown>) {
  act(() => lastSocket().emit({ type, seq: ++seq, payload }))
  await tick()
}

const reply = (over: Record<string, unknown> = {}) =>
  frame('runtime.result', {
    status: 'completed',
    finish_reason: 'stop',
    text: 'A1',
    turn_id: 't1',
    model: 'claude-haiku-5-5',
    can_reanswer: true,
    ...over,
  })

async function ask() {
  const box = screen.getByRole('textbox')
  fireEvent.change(box, { target: { value: '這是什麼?' } })
  fireEvent.keyDown(box, { key: 'Enter' })
  await tick()
}

/** A page with one answered question. */
async function answered(perception: unknown, over: Record<string, unknown> = {}) {
  const view = await setup()
  await ask()
  await reply({ perception, ...over })
  return view
}

const log = () => within(screen.getByRole('log'))
const details = () => screen.getByRole('log').querySelector('details')
/** What the code rows show, character for character. */
const shown = () => Array.from(screen.getByRole('log').querySelectorAll('code'), (el) => el.textContent)
/** The parts of a locale file these tests read; either language. */
type Copy = Pick<typeof en, 'perception' | 'presence'>
const copyName = (format: string, copy: Copy = en) => copy.perception.copy.replace('{{format}}', format)
const copyButton = (format: string, copy: Copy = en) => log().getByRole('button', { name: copyName(format, copy) })
async function click(element: HTMLElement) {
  fireEvent.click(element)
  await tick()
}

/** MUST come after userEvent.setup(), which puts its own clipboard in place. */
function installClipboard(value: unknown) {
  Object.defineProperty(navigator, 'clipboard', { configurable: true, value })
}

beforeEach(() => {
  voice = null
  voiceEnabled = () => Promise.resolve({ enabled: false })
  vi.mocked(apiFetch).mockReset()
  vi.mocked(apiFetch).mockImplementation((path: string) => {
    if (path === '/api/voice') return voiceEnabled()
    if (path === '/api/presence/images') return Promise.resolve({ enabled: true })
    if (path === '/api/presence/sessions') return Promise.resolve({ id: 'sess-1' })
    if (path === '/api/runtime/actions') return Promise.resolve({ actions: [] })
    if (path === '/api/today')
      return Promise.resolve({
        generated_at: '2026-12-26T06:00:00Z',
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
  if (clipboardBefore) Object.defineProperty(navigator, 'clipboard', clipboardBefore)
  else Reflect.deleteProperty(navigator, 'clipboard')
  await i18next.changeLanguage('en')
})

describe('ChatView image perception', () => {
  // [F1224-585]
  it('shows a code without opening anything', async () => {
    const view = await answered(example)
    expect(log().getByText(en.perception.codesTitle)).toBeVisible()
    expect(log().getByText(en.perception.format.ean_13)).toBeVisible()
    const value = log().getByText('4710088412348')
    expect(value).toBeVisible()
    expect(value.closest('details')).toBeNull()
    expect(log().getByText(en.perception.check)).toBeVisible()
    expect(details()).not.toBeNull()
    expect(details()).not.toHaveAttribute('open')
    view.unmount()

    for (const format of ['qr_code', 'upc_a', 'code_128', 'code_39'] as const) {
      const known = await answered(codes([format, 'V']))
      expect(log().getByText(en.perception.format[format]), format).toBeVisible()
      known.unmount()
    }

    // a format this page does not know, one of them a name every object has
    for (const format of ['aztec', 'constructor']) {
      const unknown = await answered(codes([format, 'V']))
      expect(log().getByText(en.perception.format.other), format).toBeVisible()
      // nothing but the code: there is nothing to fold away
      expect(details(), format).toBeNull()
      unknown.unmount()
    }
  })

  // [F1224-585]
  it('never turns a code into a link', async () => {
    const link = 'https://example.com/x'
    const markup = '<img src=x onerror=alert(1)>'
    await answered({ ...codes(['qr_code', link], ['code_128', markup]), text: [link, markup] })
    fireEvent.click(log().getByText(en.perception.details))
    const bubble = screen.getByRole('log').querySelector('[data-role="assistant"]') as HTMLElement
    expect(bubble.querySelector('a')).toBeNull()
    expect(bubble.querySelector('img')).toBeNull()
    expect(shown()).toEqual([link, markup])
  })

  // [F1224-586]
  it('copies the exact value', async () => {
    const wifi = ' WIFI:S:My  Home;P:a b;;… '
    const writeText = vi.fn<(value: string) => Promise<void>>(() => Promise.resolve())
    installClipboard({ writeText })
    let view = await answered(codes(['qr_code', wifi], ['ean_13', '4710088412348']))
    expect(shown()).toEqual([wifi, '4710088412348'])
    const status = () => log().getByRole('status')
    expect(status()).toHaveTextContent('')

    await click(copyButton(en.perception.format.qr_code))
    expect(writeText.mock.calls).toEqual([[wifi]])
    expect(status()).toHaveTextContent(en.perception.copied)

    writeText.mockImplementation(() => Promise.reject(new Error('denied')))
    await click(copyButton(en.perception.format.ean_13))
    expect(writeText.mock.calls[1]).toEqual(['4710088412348'])
    expect(status()).toHaveTextContent(en.perception.copyFailed)
    expect(status()).not.toHaveTextContent(en.perception.copied)

    // pressing again starts over
    let finish = () => {}
    writeText.mockImplementation(() => new Promise<void>((resolve) => (finish = resolve)))
    await click(copyButton(en.perception.format.ean_13))
    expect(status()).toHaveTextContent('')
    await act(async () => finish())
    expect(status()).toHaveTextContent(en.perception.copied)
    view.unmount()

    // only a value the server cut short says so: 1,000 characters and the mark
    const cut = 'x'.repeat(1000) + '…'
    view = await answered(codes(['qr_code', cut]))
    expect(log().getByText(en.perception.truncated)).toBeVisible()
    view.unmount()
    for (const whole of ['abc…', 'x'.repeat(999) + '…', '😀'.repeat(600) + '…', 'x'.repeat(1001)]) {
      view = await answered(codes(['qr_code', whole]))
      expect(log().queryByText(en.perception.truncated), `${whole.length}`).toBeNull()
      view.unmount()
    }

    // no clipboard (not a secure context): no button, the text is still there
    installClipboard(undefined)
    await answered(codes(['qr_code', wifi]))
    expect(log().queryByRole('button', { name: copyName(en.perception.format.qr_code) })).toBeNull()
    expect(shown()).toEqual([wifi])
  })

  // [F1224-587]
  it('says what is read and what is guessed', async () => {
    let view = await answered({
      codes: [],
      text: ['淨重 500 g', '產地:台灣'],
      entities: [
        { name: '燕麥片', basis: 'code' },
        { name: '某牌', basis: 'label' },
        { name: '早餐盒', basis: 'appearance' },
      ],
      uncertainty: ['有效日期反光,看不清楚'],
    })
    await click(log().getByText(en.perception.details))
    expect(details()).toHaveAttribute('open')
    const headings = [en.perception.text, en.perception.entities, en.perception.uncertainty]
    for (const heading of headings) expect(log().getByText(heading)).toBeVisible()
    const rows = Array.from(details()!.querySelectorAll('li'), (li) => Array.from(li.children, (c) => c.textContent))
    expect(rows).toEqual([
      ['淨重 500 g'],
      ['產地:台灣'],
      ['燕麥片', en.perception.basis.code],
      ['某牌', en.perception.basis.label],
      ['早餐盒', en.perception.basis.appearance],
      ['有效日期反光,看不清楚'],
    ])
    expect(Array.from(details()!.querySelectorAll('p'), (p) => p.textContent)).toEqual(headings)
    expect(log().queryByText(en.perception.codesTitle)).toBeNull()
    expect(log().queryByText(en.perception.check)).toBeNull()
    view.unmount()

    view = await answered(only({ text: ['只有字'] }))
    await click(log().getByText(en.perception.details))
    expect(log().getByText(en.perception.text)).toBeVisible()
    expect(log().queryByText(en.perception.entities)).toBeNull()
    expect(log().queryByText(en.perception.uncertainty)).toBeNull()
  })

  // [F1224-588]
  it('belongs to the version on screen', async () => {
    installClipboard({ writeText: () => Promise.resolve() })
    await answered({ ...codes(['ean_13', '1111111111116']), entities: [{ name: '第一版', basis: 'label' }] })
    await click(copyButton(en.perception.format.ean_13))
    await click(log().getByText(en.perception.details))

    await click(log().getByRole('button', { name: en.presence.reanswer.button }))
    await reply({
      retry: true,
      version: 2,
      text: 'A2',
      perception: { ...codes(['ean_13', '2222222222222']), entities: [{ name: '第二版', basis: 'label' }] },
    })
    expect(shown()).toEqual(['2222222222222'])
    expect(log().getByText('第二版')).toBeInTheDocument()
    expect(log().queryByText('第一版')).toBeNull()
    // the other version's "Copied" and open state do not come along
    expect(log().queryByText(en.perception.copied)).toBeNull()
    expect(details()).not.toHaveAttribute('open')

    await click(log().getByRole('button', { name: en.presence.reanswer.previous }))
    expect(shown()).toEqual(['1111111111116'])
    expect(log().getByText('第一版')).toBeInTheDocument()
    expect(log().queryByText('第二版')).toBeNull()
  })

  // [F1224-588]
  it('adds nothing to other replies', async () => {
    const bare = (name: string) => {
      expect(log().queryByText(en.perception.codesTitle), name).toBeNull()
      expect(details(), name).toBeNull()
      expect(shown(), name).toEqual([])
    }
    for (const [name, give] of [
      ['no perception', () => answered(undefined)],
      ['four empty lists', () => answered(nothing)],
      ['failed', () => answered(example, { status: 'failed', error_code: 'model_error' })],
      [
        'context.updated',
        async () => {
          const view = await setup()
          await frame('context.updated', {
            summary: [{ user: '問', assistant: '答', image: true, perception: example }],
            perception: example,
          })
          expect(log().getByText('答'), 'context.updated').toBeInTheDocument()
          return view
        },
      ],
    ] as const) {
      const view = await give()
      bare(name)
      view.unmount()
    }

    // reading aloud says the answer and nothing of what was read in the image
    vi.useFakeTimers()
    voice = installFakeVoiceBrowser()
    voiceEnabled = () => Promise.resolve({ enabled: true })
    await setup()
    await click(screen.getByRole('button', { name: en.voice.start }))
    await ask()
    const text = '第一句。第二句。'
    await reply({ text, perception: example })
    expect(shown()).toEqual(['4710088412348'])
    let count: number
    do {
      count = voice.uttered.length
      act(() => voice!.finishSpeech())
    } while (voice.uttered.length > count)
    expect(voice.spoken()).toEqual(toSpeechSegments(text))
  })

  // [F1224-589]
  it('works from the keyboard', async () => {
    const user = userEvent.setup()
    const writeText = vi.fn(() => Promise.resolve())
    installClipboard({ writeText })
    for (const copy of [en, zhTW]) {
      await act(() => i18next.changeLanguage(copy === en ? 'en' : 'zh-TW'))
      const view = await answered(example)
      const button = copyButton(copy.perception.format.ean_13, copy)
      const summary = details()!.querySelector('summary') as HTMLElement
      expect(summary).toHaveTextContent(copy.perception.details)
      const again = log().getByRole('button', { name: copy.presence.reanswer.button })

      for (let i = 0; i < 20 && document.activeElement !== button; i++) await user.tab()
      expect(button).toHaveFocus()
      await user.tab()
      expect(summary).toHaveFocus()
      await user.tab()
      expect(again).toHaveFocus()
      await user.tab({ shift: true })
      await user.tab({ shift: true })
      expect(button).toHaveFocus()
      await user.keyboard('{Enter}')
      await tick()
      expect(button).toHaveFocus()
      expect(log().getByRole('status')).toHaveTextContent(copy.perception.copied)
      view.unmount()
    }
    expect(writeText.mock.calls).toEqual([['4710088412348'], ['4710088412348']])
  })
})
