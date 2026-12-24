import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { act, render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import i18next from 'i18next'
import { PersonaPanel } from './PersonaPanel'
import en from '../../i18n/en.json'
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
