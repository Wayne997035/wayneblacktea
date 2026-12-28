import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { act, fireEvent, render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import i18next from 'i18next'
import { PersonaPanel } from './PersonaPanel'
import en from '../../i18n/en.json'
import zhTW from '../../i18n/zh-TW.json'
import type { Persona } from '../../types/api'

const stored: Persona = {
  directness: 0.333,
  humor: 0.111,
  verbosity: 'detailed',
  initiative: 0.222,
  challenge_level: 0.444,
  context_mode: 'exploration',
}

let server: Persona
let getStatus: number
let putStatus: number
let holdGet: Promise<void> | null
let holdPut: Promise<void> | null
let reads: number
let bodies: unknown[]
/** One entry per scrollIntoView call, taken at the moment of the call. */
let scrolls: { arg: unknown; id: string; hidden: boolean; sliders: number }[]

async function fakeFetch(input: RequestInfo | URL, init?: RequestInit): Promise<Response> {
  if (String(input) !== '/api/control/persona') throw new Error(`unexpected ${String(input)}`)
  if (init?.method === 'PUT') {
    const body = JSON.parse(String(init.body)) as Persona
    bodies.push(body)
    if (holdPut) await holdPut
    if (putStatus !== 200) return new Response('{}', { status: putStatus })
    server = body
    return new Response(JSON.stringify(server), { status: 200 })
  }
  reads += 1
  if (holdGet) await holdGet
  if (getStatus !== 200) return new Response('{}', { status: getStatus })
  return new Response(JSON.stringify(server), { status: 200 })
}

function renderPanel() {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, refetchOnWindowFocus: false, staleTime: 30_000 } },
  })
  return render(
    <QueryClientProvider client={client}>
      <PersonaPanel />
    </QueryClientProvider>,
  )
}

/** Lets pending requests and query notifications finish. */
const settle = () => act(() => new Promise<void>((resolve) => setTimeout(resolve, 20)))

function holdReads() {
  let release!: () => void
  holdGet = new Promise((resolve) => (release = resolve))
  return async () => {
    holdGet = null
    release()
    await settle()
  }
}

const toggle = (name: string = en.persona.panelToggle) => screen.getByRole('button', { name })
const content = () => document.getElementById(toggle().getAttribute('aria-controls') ?? '')

beforeEach(() => {
  server = { ...stored }
  getStatus = 200
  putStatus = 200
  holdGet = null
  holdPut = null
  reads = 0
  bodies = []
  scrolls = []
  vi.stubGlobal('fetch', vi.fn(fakeFetch))
  // jsdom has no scrollIntoView.
  Element.prototype.scrollIntoView = function (this: HTMLElement, arg?: boolean | ScrollIntoViewOptions) {
    scrolls.push({ arg, id: this.id, hidden: this.hidden, sliders: this.querySelectorAll('input[type="range"]').length })
  }
})

afterEach(async () => {
  vi.unstubAllGlobals()
  Reflect.deleteProperty(Element.prototype, 'scrollIntoView')
  await i18next.changeLanguage('en')
})

// [F1224-494] closed until asked for, and what it opens is brought into view.
describe('PersonaPanel opening', () => {
  it('starts closed and reads nothing', async () => {
    renderPanel()
    await settle()
    expect(toggle()).toHaveAttribute('aria-expanded', 'false')
    expect(content()).not.toBeNull()
    expect(content()).not.toBeVisible()
    expect(reads).toBe(0)
    expect(screen.queryAllByRole('slider', { hidden: true })).toHaveLength(0)
    expect(scrolls).toHaveLength(0)
  })

  it('toggles with the keyboard', async () => {
    const user = userEvent.setup()
    renderPanel()
    const release = holdReads()
    const expectToggle = (expanded: boolean) => {
      expect(toggle()).toHaveFocus()
      expect(toggle()).toHaveAttribute('aria-expanded', String(expanded))
      expect(content()).not.toBeNull()
    }

    await user.tab()
    await user.keyboard('{Enter}')
    await settle()
    expectToggle(true)
    expect(scrolls).toHaveLength(1)
    expect(scrolls[0].sliders).toBe(0)

    await release()
    expect(screen.getAllByRole('slider')).toHaveLength(4)
    expect(scrolls).toHaveLength(2)
    expect(scrolls[1].sliders).toBe(4)

    await user.keyboard(' ')
    await settle()
    expectToggle(false)
    expect(screen.queryAllByRole('slider')).toHaveLength(0)
    expect(scrolls).toHaveLength(2)

    for (const total of [3, 4]) {
      await user.keyboard('{Enter}')
      await settle()
      expectToggle(true)
      expect(scrolls).toHaveLength(total)
      await user.keyboard(' ')
      await settle()
      expectToggle(false)
      expect(scrolls).toHaveLength(total)
    }

    for (const call of scrolls) {
      expect(call.arg).toEqual({ block: 'nearest' })
      expect(call.id).toBe(toggle().getAttribute('aria-controls'))
      expect(call.hidden).toBe(false)
    }
  })
})

const slider = (name: string) => screen.getByRole('slider', { name })
const change = (name: string, value: string) => fireEvent.change(slider(name), { target: { value } })
const save = () => fireEvent.click(screen.getByRole('button', { name: en.persona.save }))

async function press(name?: string) {
  fireEvent.click(toggle(name))
  await settle()
}

// [F1224-495] closing keeps the changes, opening shows what the server holds now.
describe('PersonaPanel reopening', () => {
  it('keeps unsaved changes when closed', async () => {
    renderPanel()
    await press()
    change(en.persona.humor, '0.6')
    await press()
    await press()
    expect(slider(en.persona.humor)).toHaveValue('0.6')
  })

  it('reads again on every opening', async () => {
    renderPanel()
    await press()
    expect(reads).toBe(1)
    change(en.persona.humor, '0.6')
    await press()
    expect(reads).toBe(1)

    server = { ...server, directness: 0.9 }
    await press()
    expect(reads).toBe(2)
    expect(slider(en.persona.directness)).toHaveValue('0.9')
    expect(slider(en.persona.humor)).toHaveValue('0.6')

    save()
    await settle()
    expect(bodies).toStrictEqual([{ ...stored, directness: 0.9, humor: 0.6 }])
  })

  it('reads again on every opening: a value set back follows the server', async () => {
    renderPanel()
    await press()
    change(en.persona.humor, '0.6')
    change(en.persona.humor, String(stored.humor))
    await press()
    server = { ...server, humor: 0.8 }
    await press()
    expect(slider(en.persona.humor)).toHaveValue('0.8')
    expect(screen.queryByText(en.persona.unsaved)).toBeNull()

    save()
    await settle()
    expect(bodies).toStrictEqual([{ ...stored, humor: 0.8 }])
  })

  it('recovers after a failed read', async () => {
    getStatus = 500
    renderPanel()
    await press()
    expect(content()).toContainElement(screen.getByRole('alert'))
    expect(screen.getByRole('alert')).toHaveTextContent(en.persona.loadFailed)
    expect(scrolls).toHaveLength(1)
    await press()

    getStatus = 200
    scrolls = []
    const release = holdReads()
    await press()
    expect(scrolls).toHaveLength(1)
    await release()
    expect(screen.getAllByRole('slider')).toHaveLength(4)
    expect(scrolls).toHaveLength(2)
    expect(scrolls[1].sliders).toBe(4)
  })

  it('recovers after a failed read: with an older value still cached', async () => {
    renderPanel()
    await press()
    await press()
    getStatus = 500
    await press()
    expect(screen.getByRole('alert')).toHaveTextContent(en.persona.loadFailed)
    await press()

    getStatus = 200
    scrolls = []
    const release = holdReads()
    await press()
    expect(screen.queryByRole('slider')).toBeNull()
    expect(scrolls).toHaveLength(1)
    await release()
    expect(scrolls).toHaveLength(2)
    expect(scrolls[1].sliders).toBe(4)
  })

  it('says when changes are not saved', async () => {
    for (const [language, copy] of [
      ['en', en],
      ['zh-TW', zhTW],
    ] as const) {
      await i18next.changeLanguage(language)
      server = { ...stored }
      putStatus = 200
      const view = renderPanel()
      // The live region is there before it has anything to say.
      const line = screen.getByRole('status')
      expect(line).toBeEmptyDOMElement()
      const flip = () => press(copy.persona.panelToggle)
      const unsaved = () => screen.queryByText(copy.persona.unsaved)
      const humor = (value: string) => change(copy.persona.humor, value)
      const submit = () => fireEvent.click(screen.getByRole('button', { name: copy.persona.save }))

      await flip()
      humor('0.6')
      expect(unsaved()).toBeVisible()
      expect(unsaved()).toBe(line)
      await flip()
      expect(unsaved()).toBeVisible()
      await flip()
      humor(String(stored.humor))
      expect(unsaved()).toBeNull()

      // The server catching up with a change leaves nothing to save.
      humor('0.6')
      await flip()
      server = { ...stored, humor: 0.6 }
      await flip()
      expect(unsaved()).toBeNull()

      putStatus = 500
      humor('0.7')
      submit()
      await settle()
      expect(screen.getByRole('alert')).toHaveTextContent(copy.persona.saveFailed)
      expect(unsaved()).toBeVisible()

      putStatus = 200
      let release!: () => void
      holdPut = new Promise((resolve) => (release = resolve))
      submit()
      await settle()
      expect(screen.getByText(copy.persona.saving)).toBeVisible()
      expect(unsaved()).toBeVisible()
      holdPut = null
      release()
      await settle()
      expect(screen.getByText(copy.persona.saved)).toBeVisible()
      expect(unsaved()).toBeNull()
      view.unmount()
    }
  })
})
